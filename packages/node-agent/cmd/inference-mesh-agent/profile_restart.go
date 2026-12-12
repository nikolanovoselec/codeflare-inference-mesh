// Restarting the runtime for a profile, and staging an agent self-update, without racing.
//
// Part of the agent command; see main.go for the entry point.
package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nikolanovoselec/codeflare-inference-mesh/packages/node-agent/internal/agent"
)

// defaultRestartTimeout bounds a single runtime restart attempt. It must exceed a
// legitimate drain (drainTimeout) plus mesh-llm's stop grace so a healthy slow restart
// is never cut short, while still guaranteeing that a Stop hung on a mesh-llm ignoring
// SIGTERM releases the restart-pending latch, so a later heartbeat retries instead of
// the node wedging in a transient state until it is relaunched by hand. REQ-RUN-010.
const defaultRestartTimeout = 3 * time.Minute

// defaultGpuProbeTimeout bounds the host GPU telemetry probe inside a heartbeat tick.
// macOS system_profiler can stall for minutes under Metal churn during a model switch,
// and an unbounded probe freezes the whole heartbeat loop with it. REQ-NODE-002.
const defaultGpuProbeTimeout = 10 * time.Second

// restartCtx derives the bounded context for one restart attempt, falling back to the
// default when unset so a zero value never yields an already-expired context.
func (s *serviceLoop) restartCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := s.restartTimeout
	if timeout <= 0 {
		timeout = defaultRestartTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func (s *serviceLoop) beginProfileRestart(cfg agent.Config) bool {
	_, ok := beginRuntimeProfileRestart(cfg, s.currentManager(), s.loadState, &s.restartMu, &s.restartPending)
	return ok
}

type runtimeVersionChanges uint8

const (
	meshVersionChange runtimeVersionChanges = 1 << iota
	llamaVersionChange
	vllmVersionChange
	strataVersionChange
)

func changedRuntimeVersions(before, after agent.RuntimeBinaryVersions) runtimeVersionChanges {
	var changes runtimeVersionChanges
	if before.MeshLLM != after.MeshLLM || before.MeshLLMRepository != after.MeshLLMRepository {
		changes |= meshVersionChange
	}
	if before.LlamaCpp != after.LlamaCpp {
		changes |= llamaVersionChange
	}
	if before.Vllm != after.Vllm {
		changes |= vllmVersionChange
	}
	if agent.EffectiveStrataRelease(before.Strata) != agent.EffectiveStrataRelease(after.Strata) {
		changes |= strataVersionChange
	}
	return changes
}

func runtimeVersionTarget(kind string) runtimeVersionChanges {
	switch effectiveRuntimeKind(kind) {
	case "meshllm":
		return meshVersionChange
	case "llamacpp":
		return llamaVersionChange
	case "vllm":
		return vllmVersionChange
	case "strata":
		return strataVersionChange
	default:
		return 0
	}
}

// startHeartbeatRestart takes an already-claimed restart slot and a selected
// profile. Acceptance acknowledges the nonce and claims only the target's
// pending binary selection. Stop contention can requeue that version work.
func (s *serviceLoop) startHeartbeatRestart(ctx context.Context, cfg agent.Config, profile agent.ModelProfile, epoch uint64, restartState string) {
	if s.pendingReloadNonce != "" {
		s.lastReloadNonce = s.pendingReloadNonce
		s.pendingReloadNonce = ""
	}
	s.restartMu.Lock()
	acceptedVersions := s.pendingRuntimeVersions & runtimeVersionTarget(profile.Runtime)
	s.pendingRuntimeVersions &^= acceptedVersions
	s.restartMu.Unlock()
	go s.finishProfileRestart(ctx, cfg, epoch, restartState, acceptedVersions)
}

func (s *serviceLoop) finishProfileRestart(ctx context.Context, cfg agent.Config, epoch uint64, restartState string, acceptedVersions runtimeVersionChanges) {
	s.finishProfileRestartWithStarter(ctx, cfg, epoch, restartState, acceptedVersions, startRuntimeForProfile)
}

func (s *serviceLoop) finishProfileRestartWithStarter(ctx context.Context, cfg agent.Config, epoch uint64, restartState string, acceptedVersions runtimeVersionChanges,
	start func(context.Context, agent.Config, agent.ModelProfile, *agent.MeshBootstrap) (agent.RuntimeManager, string, error)) {
	var stopContended bool
	defer func() {
		s.restartMu.Lock()
		defer s.restartMu.Unlock()
		if stopContended {
			// Requeue the kind, not the captured config. A newer selection for
			// this kind stays pending and the next restart takes the latest config.
			s.pendingRuntimeVersions |= acceptedVersions
		}
		s.restartPending = false
	}()
	// Bound the restart so a Stop hung on a mesh-llm ignoring SIGTERM cannot block this
	// goroutine and strand the restart-pending latch, which would suppress every future
	// restart on this node until it is relaunched by hand. REQ-RUN-010.
	ctx, cancel := s.restartCtx(ctx)
	defer cancel()
	profile, hasProfile := agent.SelectedProfile(cfg)
	if hasProfile {
		// The bind-port moves with the selected model, so re-provision the UDP mesh-peer
		// rule on every profile switch, not just at startup. REQ-NODE-010.
		provisionMeshPeerFirewall(ctx, s.cmdRunner, s.goos, s.warpIface, profile)
	}
	manager := s.currentManager()
	if hasProfile && profile.Runtime == "strata" {
		s.finishStrataRestart(ctx, cfg, profile, manager, epoch, start)
		return
	}
	if hasProfile && manager != nil && effectiveRuntimeKind(manager.Runtime()) != effectiveRuntimeKind(profile.Runtime) {
		outgoingStrata := manager.Runtime() == "strata"
		if outgoingStrata && !s.checkStrataRestartBeforeStop(ctx, &profile, manager, epoch, false) {
			return
		}
		if err := waitForDrain(ctx, s.activeRequests, manager, s.drainTimeout); err != nil && ctx.Err() != nil {
			if !outgoingStrata {
				manager.SetFailure(err)
			}
			return
		}
		if outgoingStrata && !s.checkStrataRestartBeforeStop(ctx, &profile, manager, epoch, true) {
			return
		}
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		stopErr := manager.Stop(stopCtx)
		stopCancel()
		stopContended = errors.Is(stopErr, agent.ErrStopInProgress)
		if outgoingStrata && !s.checkStrataRestartBeforeStop(ctx, &profile, manager, epoch, false) {
			return
		}
		if stopContended || (stopErr != nil && outgoingStrata) {
			// Do not start a replacement over a process another Stop is still
			// terminating (same bind port and GPU); fail the switch and let a
			// later heartbeat retry once the shutdown completes.
			manager.SetFailure(stopErr)
			return
		}
		startCtx := ctx
		if outgoingStrata {
			// Provision without stateMu. Commit to launch only after preparation;
			// an invalidation after that commitment is handled by result cleanup.
			startCtx = agent.WithRuntimeLaunchGuard(ctx, func() error {
				s.stateMu.RLock()
				defer s.stateMu.RUnlock()
				if err := ctx.Err(); err != nil {
					return err
				}
				if !s.ownsLegacyAssignmentLocked(profile, epoch) || s.currentManager() != manager {
					return errors.New("legacy launch superseded during Strata switch")
				}
				return nil
			})
		}
		started, installError, err := start(startCtx, cfg, profile, nil)
		if outgoingStrata {
			if !s.publishLegacyAfterStrata(ctx, profile, manager, epoch, started, installError, err) && started != nil {
				stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = started.Stop(stopCtx)
				cancel()
			}
			return
		}
		if err != nil {
			s.setManager(manager, installError)
			manager.SetFailure(err)
			return
		}
		// Publish the replacement manager so dashboard status, runtime controls, the
		// proxy target, and shutdown all follow the switch. REQ-OBS-008.
		s.setManager(started, installError)
		if started.State() == "ready" {
			s.loadState.Set(profile)
		}
		return
	}
	installError, err := restartRuntimeForSelectedProfile(ctx, cfg, manager, s.activeRequests, s.drainTimeout, restartState)
	s.setManager(manager, installError)
	if err != nil {
		stopContended = errors.Is(err, agent.ErrStopInProgress)
		manager.SetFailure(err)
		return
	}
	if hasProfile && manager.State() == "ready" {
		s.loadState.Set(profile)
	}
}

// maybeSelfUpdate runs one router-driven update pass. After a staged binary
// is applied the loop drains in-flight requests, stops the managed runtime,
// and exits so the service manager restarts the new binary; failures are
// reported as the node's last error while the current version keeps running.
func (s *serviceLoop) maybeSelfUpdate(ctx context.Context, desired string) {
	if s.updater == nil {
		return
	}
	applied, err := s.updater.Maybe(desired, time.Time{})
	if err != nil {
		s.setUpdateError(err.Error())
		return
	}
	if !applied {
		return
	}
	manager := s.currentManager()
	_ = waitForDrain(ctx, s.activeRequests, manager, s.drainTimeout)
	if manager != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = manager.Stop(stopCtx)
		cancel()
	}
	fmt.Printf("agent updated to version %s; exiting for service restart\n", desired)
	s.exit()
}

func (s *serviceLoop) setUpdateError(message string) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	s.updateError = message
}

func (s *serviceLoop) foldUpdateError(current string) string {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	if current == "" && s.updateError != "" {
		return s.updateError
	}
	return current
}

func beginRuntimeProfileRestart(cfg agent.Config, manager agent.RuntimeManager, loadState *runtimeLoadState, restartMu *sync.Mutex, restartPending *bool) (agent.Config, bool) {
	profile, selected := agent.SelectedProfile(cfg)
	if !selected {
		return agent.Config{}, false
	}
	nextProfile := profileKey(profile)
	runtimeState := manager.State()
	// upForTarget blocks a restart while the runtime is already up for the profile we still
	// want, whether it is still loading it (starting/downloading/stopping) or already serving
	// it (ready/running). Start() launches mesh-llm asynchronously and returns before the model
	// is ready, so the runtime reaches "ready" before loadState is marked loaded; without the
	// ready/running case here the reconciler would SIGTERM a healthy runtime on every heartbeat.
	// A switch to a different profile (nextProfile != TargetKey) still preempts the stale start,
	// and a failed runtime still restarts, since neither is up for the target.
	upForTarget := (runtimeState == "starting" || runtimeState == "downloading" || runtimeState == "stopping" || runtimeState == "ready" || runtimeState == "running") && loadState.TargetKey() == nextProfile
	if nextProfile == loadState.Key() || upForTarget || !beginRestart(restartMu, restartPending) {
		return agent.Config{}, false
	}
	// Keep reporting the legacy runtime until the switch owns Stop.
	if profile.Runtime != "strata" || manager.Runtime() == "strata" {
		manager.SetState("starting")
		loadState.SetStarting(profile)
	}
	return cfg, true
}

func beginRestart(mu *sync.Mutex, pending *bool) bool {
	mu.Lock()
	defer mu.Unlock()
	if *pending {
		return false
	}
	*pending = true
	return true
}

func finishRestart(mu *sync.Mutex, pending *bool) {
	mu.Lock()
	defer mu.Unlock()
	*pending = false
}

func restartRuntimeForSelectedProfile(ctx context.Context, cfg agent.Config, manager agent.RuntimeManager, activeRequests *agent.ActiveCounter, drainTimeout time.Duration, restartState string) (string, error) {
	profile, ok := agent.SelectedProfile(cfg)
	if !ok {
		return "", nil
	}
	if restartState == "" {
		restartState = "starting"
	}
	manager.SetState(restartState)
	if err := waitForDrain(ctx, activeRequests, manager, drainTimeout); err != nil && ctx.Err() != nil {
		return "", err
	}
	// A timed-out drain may represent a request that died with the old runtime.
	// Start a new accounting generation before relaunch; old handler completions
	// remain bound to the previous generation.
	activeRequests.Reset()
	return specForRuntime(profile.Runtime).restart(ctx, cfg, profile, manager)
}

// restartLlamaCppRuntime re-renders the llama.cpp input against the current
// config and restarts in place. A live manager that is not the concrete
// llama.cpp manager (mid-switch, test fakes) falls through to the mesh restart
// tail: its seam asserts still apply, and a manager matching neither restart
// seam fails closed there.
func restartLlamaCppRuntime(ctx context.Context, cfg agent.Config, profile agent.ModelProfile, manager agent.RuntimeManager) (string, error) {
	if direct, ok := manager.(*agent.LlamaCppManager); ok {
		input, installError := llamaCppInput(profile, cfg)
		if err := direct.RestartWithLlamaInput(ctx, input); err != nil && !errors.Is(err, agent.ErrRuntimeDependencyMissing) {
			return installError, err
		}
		return installError, nil
	}
	return restartMeshRuntime(ctx, cfg, profile, manager)
}

// restartVllmRuntime re-renders the vLLM input against the current config
// (re-resolving the pinned venv binary) and restarts in place. A live manager
// that is not the concrete vLLM manager falls through to the mesh restart
// tail, whose fail-closed ending covers managers matching no restart seam.
func restartVllmRuntime(ctx context.Context, cfg agent.Config, profile agent.ModelProfile, manager agent.RuntimeManager) (string, error) {
	if direct, ok := manager.(*agent.VllmManager); ok {
		binaryPath, installError := vllmBinaryPath(ctx, cfg)
		if err := direct.RestartWithVllmInput(ctx, vllmInput(profile, binaryPath, cfg.DataDir)); err != nil && !errors.Is(err, agent.ErrRuntimeDependencyMissing) {
			return installError, err
		}
		return installError, nil
	}
	return restartMeshRuntime(ctx, cfg, profile, manager)
}

// meshInputRestarter is the render-input restart seam for managers that are not
// the concrete MeshLLM manager (test fakes); the concrete manager instead
// re-resolves its pinned binary before restarting.
type meshInputRestarter interface {
	RestartWithInput(ctx context.Context, in agent.MeshLLMRenderInput, contextWindow int) error
}

func restartMeshRuntime(ctx context.Context, cfg agent.Config, profile agent.ModelProfile, manager agent.RuntimeManager) (string, error) {
	if mesh, ok := manager.(*agent.MeshLLMManager); ok {
		input, binaryPath, installError := provisionMeshRuntime(profile, cfg)
		if err := mesh.RestartWithBinaryInput(ctx, input, profile.ContextWindow, binaryPath); err != nil && !errors.Is(err, agent.ErrRuntimeDependencyMissing) {
			return installError, err
		}
		return installError, nil
	}
	if restarter, ok := manager.(meshInputRestarter); ok {
		if err := restarter.RestartWithInput(ctx, meshRenderInput(profile, cfg), profile.ContextWindow); err != nil && !errors.Is(err, agent.ErrRuntimeDependencyMissing) {
			return "", err
		}
		return "", nil
	}
	// Fail closed: a manager satisfying neither restart seam must surface as a
	// failed restart, never as a silent success the reconciler marks ready.
	return "", fmt.Errorf("no restart path for runtime kind %q", manager.Runtime())
}

type strataReconcileRuntime interface {
	PauseForReconcile(state string)
	ResumeLiveProfile(agent.ModelProfile) bool
}

var _ strataReconcileRuntime = (*agent.StrataManager)(nil)

func pauseStrataForReconcile(manager agent.RuntimeManager, state string) {
	if live, ok := manager.(strataReconcileRuntime); ok {
		live.PauseForReconcile(state)
	} else {
		manager.SetState(state)
	}
}

// reconcileStrata covers desired-state convergence for the native runtime
// without changing legacy empty-list, retry or bootstrap behavior.
func (s *serviceLoop) reconcileStrata(ctx context.Context, cfg agent.Config, epoch uint64, reactivated bool) bool {
	manager := s.currentManager()
	profile, selected := agent.SelectedProfile(cfg)
	if manager == nil && (!selected || profile.Runtime != "strata") {
		return false
	}
	if manager != nil && manager.Runtime() != "strata" {
		return false // The runtime-switch dispatcher owns legacy managers.
	}
	if !selected {
		if manager.State() == "stopped" {
			return true
		}
		s.stateMu.RLock()
		if epoch != s.assignmentEpoch || s.strataDeactivated.Load() || s.currentManager() != manager {
			s.stateMu.RUnlock()
			return true
		}
		// Close ingress even when another restart owns the drain slot.
		pauseStrataForReconcile(manager, "stopping")
		s.loadState.Clear()
		pending := beginRestart(&s.restartMu, &s.restartPending)
		s.stateMu.RUnlock()
		if !pending {
			return true
		}
		go func() {
			defer finishRestart(&s.restartMu, &s.restartPending)
			_ = waitForDrain(ctx, s.activeRequests, manager, s.drainTimeout)
			if !s.checkStrataRestartBeforeStop(ctx, nil, manager, epoch, true) {
				return
			}
			stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := manager.Stop(stopCtx); err != nil {
				manager.SetFailure(err)
			}
		}()
		return true
	}
	s.restartMu.Lock()
	versionRestart := profile.Runtime == "strata" && s.pendingRuntimeVersions&strataVersionChange != 0
	s.restartMu.Unlock()
	needsRestart := manager == nil || reactivated || s.pendingReloadNonce != "" || versionRestart
	var state string
	if manager != nil {
		state = manager.State()
		desired := profileKey(profile)
		failed := state == "failed"
		if recovery, ok := manager.(interface{ RecoveryFailed() bool }); ok && recovery.RecoveryFailed() {
			failed = false
		}
		needsRestart = needsRestart || profile.Runtime != "strata" || desired != s.loadState.TargetKey() || failed || state == "dependency-missing" || state == "stopping" || state == "deactivated"
		if direct, ok := manager.(*agent.StrataManager); ok && (!direct.MatchesProfile(profile) || !direct.MatchesRelease(cfg.RuntimeVersions.Strata)) {
			needsRestart = true
		}
	}
	if needsRestart {
		s.stateMu.RLock()
		defer s.stateMu.RUnlock()
		if epoch == s.assignmentEpoch && !s.strataDeactivated.Load() && s.currentManager() == manager && beginRestart(&s.restartMu, &s.restartPending) {
			if manager != nil && state != "stopping" {
				pauseStrataForReconcile(manager, "starting")
			}
			s.loadState.SetStarting(profile)
			s.startHeartbeatRestart(ctx, cfg, profile, epoch, "starting")
		}
	}
	return true
}

// ownsLegacyAssignmentLocked checks the assignment at launch commitment and
// publication. The caller must hold stateMu.
func (s *serviceLoop) ownsLegacyAssignmentLocked(profile agent.ModelProfile, epoch uint64) bool {
	current, selected := agent.SelectedProfile(*s.cfg)
	return epoch == s.assignmentEpoch && !s.strataDeactivated.Load() && selected && profileKey(profile) == profileKey(current)
}

// Legacy Start may block. Do not expose its result if the Strata switch lost
// ownership while unlocked; the caller stops an unpublished replacement.
func (s *serviceLoop) publishLegacyAfterStrata(ctx context.Context, profile agent.ModelProfile, outgoing agent.RuntimeManager, epoch uint64,
	started agent.RuntimeManager, installError string, startErr error) bool {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	if !s.ownsLegacyAssignmentLocked(profile, epoch) {
		s.clearStaleStrataTargetLocked(outgoing)
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	s.managerMu.Lock()
	defer s.managerMu.Unlock()
	if s.manager != outgoing {
		return false
	}
	s.activeRequests.Reset()
	s.installError = installError
	if startErr != nil {
		outgoing.SetFailure(startErr)
		return true
	}
	s.manager = started
	if started.State() == "ready" {
		s.loadState.Set(profile)
	}
	return true
}

// Clear the old target after a superseded restart so a later heartbeat can
// reconcile even if the same profile is now assigned, unless that epoch has
// already restored the still-live runtime in place.
func (s *serviceLoop) clearStaleStrataTargetLocked(manager agent.RuntimeManager) {
	if manager == nil || manager.Runtime() != "strata" || (s.restoredStrataEpoch != 0 && s.restoredStrataEpoch == s.assignmentEpoch) {
		return
	}
	s.managerMu.RLock()
	defer s.managerMu.RUnlock()
	if s.manager == manager {
		s.loadState.Clear()
	}
}

// Check ownership before drain and again at the point that commits to Stop.
// A nil target represents direct withdrawal. A heartbeat after the commitment
// may prevent launch but cannot undo Stop.
func (s *serviceLoop) checkStrataRestartBeforeStop(ctx context.Context, target *agent.ModelProfile, manager agent.RuntimeManager, epoch uint64, authorizeStop bool) bool {
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	if s.currentManager() != manager {
		return false
	}
	current, selected := agent.SelectedProfile(*s.cfg)
	deactivated := s.strataDeactivated.Load()
	legacy := manager.Runtime() != "strata"
	matchesAssignment := !legacy && !selected
	if target != nil {
		matchesAssignment = selected && profileKey(*target) == profileKey(current)
	}
	if epoch != s.assignmentEpoch || deactivated || !matchesAssignment {
		s.clearStaleStrataTargetLocked(manager)
		if legacy && target != nil && (deactivated || manager.State() == "deactivated" ||
			(selected && current.Runtime != "strata" && profileKey(current) != s.loadState.TargetKey())) {
			// Preserve reconciliation when the heartbeat still needs a different
			// legacy profile or deactivation stopped this one independently.
			s.loadState.SetStarting(*target)
		}
		return false
	}
	// Direct withdrawal still stops the unassigned runtime if drain was cancelled.
	if target != nil && ctx.Err() != nil {
		return false
	}
	if authorizeStop {
		if legacy && target != nil {
			// If this Stop runs but the switch loses launch ownership, the Strata
			// target tells a subsequent heartbeat to recover the legacy runtime.
			manager.SetState("starting")
			s.loadState.SetStarting(*target)
		} else if !legacy {
			// Commit before dropping stateMu so concurrent restoration cannot
			// reopen this lifetime between authorization and the Stop call.
			manager.SetState("stopping")
		}
	}
	return true
}

// finishStrataRestart drains and stops without holding desired-state locks.
// Strata Start then only schedules background work; start and publication can
// share the lock that serializes assignment updates and deactivation.
func (s *serviceLoop) finishStrataRestart(ctx context.Context, cfg agent.Config, profile agent.ModelProfile, manager agent.RuntimeManager, epoch uint64,
	start func(context.Context, agent.Config, agent.ModelProfile, *agent.MeshBootstrap) (agent.RuntimeManager, string, error)) {
	var stopErr error
	if manager != nil {
		if !s.checkStrataRestartBeforeStop(ctx, &profile, manager, epoch, false) {
			return
		}
		// A drain timeout still permits Stop; ownership and the outer restart
		// deadline are checked when authorizing it.
		_ = waitForDrain(ctx, s.activeRequests, manager, s.drainTimeout)
		if !s.checkStrataRestartBeforeStop(ctx, &profile, manager, epoch, true) {
			return
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		stopErr = manager.Stop(stopCtx)
		cancel()
	}
	s.stateMu.RLock()
	defer s.stateMu.RUnlock()
	if epoch != s.assignmentEpoch {
		s.clearStaleStrataTargetLocked(manager)
		return
	}
	if s.currentManager() != manager {
		return
	}
	if stopErr != nil {
		if !s.strataDeactivated.Load() && !errors.Is(stopErr, agent.ErrStopInProgress) {
			manager.SetFailure(stopErr)
		}
		return
	}
	current, ok := agent.SelectedProfile(*s.cfg)
	if ctx.Err() != nil || s.strataDeactivated.Load() || !ok || profileKey(profile) != profileKey(current) ||
		agent.EffectiveStrataRelease(cfg.RuntimeVersions.Strata) != agent.EffectiveStrataRelease(s.cfg.RuntimeVersions.Strata) {
		return
	}
	s.activeRequests.Reset()
	started, installError, err := start(ctx, cfg, profile, nil)
	if err != nil {
		if manager != nil {
			manager.SetFailure(err)
		}
		return
	}
	s.setManager(started, installError)
}
