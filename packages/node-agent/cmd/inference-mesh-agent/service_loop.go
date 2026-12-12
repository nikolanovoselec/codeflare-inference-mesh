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
 strataDeactivated atomic.Bool
	configPath string
	stateMu    *sync.RWMutex
	cfg        *agent.Config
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

	restartMu      sync.Mutex
	restartPending bool
	updateMu       sync.Mutex
	updateError    string

	// A failing heartbeat is the node's lifeline going dark: it is recorded for the
	// local dashboard and logged to errLog on every change, never swallowed. errLog
	// defaults to os.Stderr; tests inject a buffer.
	heartbeatErrMu     sync.Mutex
	lastHeartbeatError string
	errLog             io.Writer

	lastReloadNonce string
	lastMetrics     agent.NodeMetrics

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
	s.activeRequests.Reset()
	s.managerMu.Lock()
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
	if _, ok := m.(*agent.StrataManager); !ok {
		return m.Restart(ctx)
	}
	if !c.loop.strataControlAllowed(m) {
		return nil
	}
	if err := m.Stop(ctx); err != nil {
		return err
	}
	return c.loop.startCurrentRuntime(ctx, m)
}

func (s *serviceLoop) startCurrentRuntime(ctx context.Context, m agent.RuntimeManager) error {
	if m == nil {
		return nil
	}
	if direct, ok := m.(*agent.StrataManager); ok {
		// Check replacement ownership before taking the state lock: an outgoing
		// manager stays published until the new owner's Start has returned.
		s.restartMu.Lock()
		defer s.restartMu.Unlock()
		if s.restartPending {
			return nil
		}
		s.stateMu.RLock()
		defer s.stateMu.RUnlock()
		profile, selected := agent.SelectedProfile(*s.cfg)
		if s.strataDeactivated.Load() || s.currentManager() != m || !selected || !direct.MatchesProfile(profile) {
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

func (s *serviceLoop) strataControlAllowed(manager agent.RuntimeManager) bool {
 direct, ok:=manager.(*agent.StrataManager)
 if !ok {return true}
 profile,selected:=agent.SelectedProfile(s.currentConfig())
 return !s.strataDeactivated.Load() && selected && direct.MatchesProfile(profile)
}
