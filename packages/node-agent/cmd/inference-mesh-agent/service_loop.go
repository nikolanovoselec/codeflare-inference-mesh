// The service loop itself: what it holds, how the manager is swapped under it, and one tick.
//
// Part of the agent command; see main.go for the entry point.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nikolanovoselec/codeflare-inference-mesh/packages/node-agent/internal/agent"
)

type runtimeTargetFunc func() string

func (f runtimeTargetFunc) TargetURL() string { return f() }

type splitReadinessPoller interface {
	PollSplitReadiness(ctx context.Context, modelRef string) (agent.MeshLLMSplitReadiness, bool)
}

type meshRuntimeBudgetReporter interface {
	MaxVramGb() float64
}

// runtimeThroughputPoller is the per-tick throughput surface direct runtimes
// expose; the heartbeat collect asserts for it on non-mesh managers.
type runtimeThroughputPoller interface {
	PollThroughput(ctx context.Context)
	Metrics() agent.NodeMetrics
}

// agentUpdater is the self-update seam; the real implementation is
// agent.SelfUpdater.
type agentUpdater interface {
	Maybe(desired string, now time.Time) (bool, error)
}

// serviceLoop owns the per-tick heartbeat pipeline: one console/API poll,
// metrics assembly, the heartbeat exchange, desired-profile and mesh
// bootstrap reconciliation, and the router-driven self-update.
type serviceLoop struct {
	serviceCtx          context.Context
	strataDeactivated   atomic.Bool
	configPath          string
	stateMu             *sync.RWMutex
	cfg                 *agent.Config
	assignmentEpoch     uint64 // guarded by stateMu; invalidates pending Strata restarts
	restoredStrataEpoch uint64 // guarded by stateMu; protects an in-place recovery from stale cleanup
	// manager is the CURRENT runtime manager. Runtime-mode switches replace it, so
	// every consumer (dashboard, proxy, controls, shutdown) must go through
	// currentManager()/setManager — a startup-captured copy goes stale and reports
	// runtimeState=stopped while the live runtime serves traffic. REQ-OBS-008.
	manager   agent.RuntimeManager
	managerMu sync.RWMutex
	loadState *runtimeLoadState
	telemetry      *runtimeTelemetry
	activeRequests *agent.ActiveCounter
	updater        agentUpdater
	exit           func()
	agentVersion   string
	installError   string
	drainTimeout    time.Duration
	restartTimeout  time.Duration
	gpuProbeTimeout time.Duration
	cmdRunner      agent.CommandRunner
	goos           string
	warpIface      string
	deactivated    bool
	// cudaProbe overrides the nvidia-smi lookup that feeds the observed
	// cudaAvailable capability field; nil means the real probe. REQ-NODE-016.
	cudaProbe func() bool

	restartMu              sync.Mutex
	restartPending         bool
	pendingRuntimeVersions runtimeVersionChanges // guarded by restartMu

	updateMu    sync.Mutex
	updateError string

	// A failing heartbeat is the node's lifeline going dark: it is recorded for the
	// local dashboard and logged to errLog on every change, never swallowed. errLog
	// defaults to os.Stderr; tests inject a buffer.
	heartbeatErrMu     sync.Mutex
	lastHeartbeatError string
	errLog             io.Writer

	// Heartbeat-owned Force Reload survives a busy slot until an eligible
	// restart accepts it.
	pendingReloadNonce string
	lastReloadNonce    string
	lastMetrics        agent.NodeMetrics

	meshWaitSelfHealKey   string
	meshWaitSelfHealTicks int
	meshWaitSelfHealDone  bool
}

func heartbeatLoop(ctx context.Context, loop *serviceLoop) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			loop.tick(ctx)
		}
	}
}

func (s *serviceLoop) currentConfig() agent.Config {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return *s.cfg
}

func (s *serviceLoop) currentManager() agent.RuntimeManager {
	s.managerMu.RLock()
	defer s.managerMu.RUnlock()
	return s.manager
}

// managerSnapshot reads the manager and its install error under one lock
// acquisition, so a concurrent setManager can never pair a new manager with a
// stale install error inside a single status read.
func (s *serviceLoop) managerSnapshot() (agent.RuntimeManager, string) {
	s.managerMu.RLock()
	defer s.managerMu.RUnlock()
	return s.manager, s.installError
}

// setManager swaps in a replacement runtime manager (and the install error from its
// launch) so dashboard, proxy, controls, and shutdown all follow the switch.
func (s *serviceLoop) setManager(manager agent.RuntimeManager, installError string) {
	// Start request accounting for the replacement runtime. Any old handler keeps
	// its prior generation, so a late completion cannot alter this count
	// (REQ-NODE-015).
	s.managerMu.Lock()
	s.activeRequests.Reset()
	s.manager = manager
	s.installError = installError
	s.managerMu.Unlock()
}

// dashboardStatus assembles the local dashboard snapshot from the CURRENT manager
// and config, never a startup capture. REQ-NODE-004 / REQ-OBS-008.
func (s *serviceLoop) dashboardStatus(version string) agent.DashboardStatus {
	current := s.currentConfig()
	manager, installError := s.managerSnapshot()
	metrics := runtimeMetrics(manager, s.loadState, current, s.activeRequests.Value(), installError)
 if metrics.RuntimeKind != "strata" { metrics=s.telemetry.Snapshot(metrics) }
	return agent.DashboardStatus{Config: current, Metrics: metrics, RuntimeState: metrics.RuntimeState, Version: version, LastHeartbeatError: s.currentHeartbeatError()}
}

// currentRuntimeController dispatches dashboard runtime controls to the manager that
// is live NOW, so Start/Stop/Restart keep working after a runtime-mode switch.
type currentRuntimeController struct{ loop *serviceLoop }

func (c *currentRuntimeController) Start(ctx context.Context) error {
	return c.loop.startCurrentRuntime(ctx, c.loop.currentManager())
}

func (c *currentRuntimeController) Stop(ctx context.Context) error {
	if m := c.loop.currentManager(); m != nil {
		return m.Stop(ctx)
	}
	return nil
}

func (c *currentRuntimeController) Restart(ctx context.Context) error {
	m := c.loop.currentManager()
	if m == nil {
		return nil
	}
	direct, ok := m.(*agent.StrataManager)
	if !ok {
		return m.Restart(ctx)
	}
	return c.loop.restartStrataFromDashboard(ctx, direct)
}

func (s *serviceLoop) restartStrataFromDashboard(requestCtx context.Context, m *agent.StrataManager) error {
	// Claim the same ownership as heartbeat replacement before touching the
	// outgoing lifetime. A profile match alone is not enough during a reload.
	s.stateMu.RLock()
	if err := requestCtx.Err(); err != nil {
		s.stateMu.RUnlock()
		return err
	}
	if err := s.serviceCtx.Err(); err != nil {
		s.stateMu.RUnlock()
		return err
	}
	if !s.strataControlAllowedLocked(m) || !beginRestart(&s.restartMu, &s.restartPending) {
		s.stateMu.RUnlock()
		return nil
	}
	epoch := s.assignmentEpoch
	m.SetState("stopping")
	s.stateMu.RUnlock()
	defer finishRestart(&s.restartMu, &s.restartPending)

	// Once accepted, the restart belongs to the service, not the HTTP
	// request. Heartbeats may still supersede it while drain and Stop run.
	ctx, cancel := s.restartCtx(s.serviceCtx)
	defer cancel()
	if err := waitForDrain(ctx, s.activeRequests, m, s.drainTimeout); err != nil && ctx.Err() != nil {
		return err
	}
	s.stateMu.RLock()
	releaseOwned := m.MatchesRelease(s.cfg.RuntimeVersions.Strata)
	s.stateMu.RUnlock()
	if !releaseOwned {
		return nil // The fleet reconciliation now owns teardown of this release.
	}
	stopCtx, stopCancel := context.WithTimeout(ctx, 10*time.Second)
	err := m.Stop(stopCtx)
	stopCancel()
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	if epoch != s.assignmentEpoch {
		s.clearStaleStrataTargetLocked(m)
		return err
	}
	if err != nil {
		return err
	}
	if !s.strataControlAllowedLocked(m) {
		return nil
	}
	return m.Start(ctx)
}

func (s *serviceLoop) startCurrentRuntime(ctx context.Context, m agent.RuntimeManager) error {
	if m == nil {
		return nil
	}
	if direct, ok := m.(*agent.StrataManager); ok {
		// When both locks are needed, acquire stateMu before restartMu.
		s.stateMu.RLock()
		defer s.stateMu.RUnlock()
		s.restartMu.Lock()
		defer s.restartMu.Unlock()
		if s.restartPending || !s.strataControlAllowedLocked(direct) {
			return nil
		}
	}
	return m.Start(ctx)
}

func (s *serviceLoop) tick(ctx context.Context) {
	current := s.currentConfig()
	metrics, identity := s.collect(ctx, current)
	client := agent.Client{RouterURL: current.RouterURL, HTTPClient: &http.Client{Timeout: 15 * time.Second}}
	response, err := client.Heartbeat(ctx, current.NodeToken, agent.HeartbeatFromConfig(current, metrics, s.activeRequests.Value(), identity))
	if err != nil {
		s.recordHeartbeatError(err.Error())
		return
	}
	s.recordHeartbeatError("")
	s.handleResponse(ctx, response)
}

// recordHeartbeatError keeps the latest heartbeat failure for the local dashboard and
// logs each state CHANGE (fail, different failure, recovery) once — a rejected node
// must be diagnosable from its own host without guessing. Steady states stay quiet.
func (s *serviceLoop) recordHeartbeatError(message string) {
	s.heartbeatErrMu.Lock()
	previous := s.lastHeartbeatError
	s.lastHeartbeatError = message
	log := s.errLog
	s.heartbeatErrMu.Unlock()
	if log == nil {
		log = os.Stderr
	}
	if message == previous {
		return
	}
	if message != "" {
		fmt.Fprintf(log, "heartbeat failed: %s\n", message)
	} else if previous != "" {
		fmt.Fprintln(log, "heartbeat recovered")
	}
}

func (s *serviceLoop) currentHeartbeatError() string {
	s.heartbeatErrMu.Lock()
	defer s.heartbeatErrMu.Unlock()
	return s.lastHeartbeatError
}

// execCommandRunner is the production agent.CommandRunner: it shells out to the
// host GPU tool. Tests inject a fake runner instead.
func execCommandRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

func (s *serviceLoop) runtimeTarget() string {
 manager := s.currentManager()
 if manager == nil { return "" }
 if !s.strataControlAllowed(manager) {return ""}
 return manager.TargetURL()
}

func (s *serviceLoop) TargetURL() string { return s.runtimeTarget() }

func (s *serviceLoop) LongContextTarget(profileID string, version int) (agent.LongContextTarget, bool) {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	manager, ok := s.currentManager().(*agent.StrataManager)
	if !ok || !s.strataControlAllowedLocked(manager) {
		return agent.LongContextTarget{}, false
	}
	return manager.LongContextTarget(profileID, version)
}

func (s *serviceLoop) strataControlAllowed(manager agent.RuntimeManager) bool {
	direct, ok := manager.(*agent.StrataManager)
	if !ok {
		return true
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	return s.strataControlAllowedLocked(direct)
}

func (s *serviceLoop) strataControlAllowedLocked(manager *agent.StrataManager) bool {
	profile, selected := agent.SelectedProfile(*s.cfg)
	return !s.strataDeactivated.Load() && s.currentManager() == manager && selected && manager.MatchesRelease(s.cfg.RuntimeVersions.Strata) && manager.MatchesProfile(profile)
}
