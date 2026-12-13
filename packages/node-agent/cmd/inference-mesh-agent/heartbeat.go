// What the agent reports to the router each tick, and what it does with the reply.
//
// Part of the agent command; see main.go for the entry point.
package main

import (
	"context"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/nikolanovoselec/codeflare-inference-mesh/packages/node-agent/internal/agent"
)

// defaultCudaProbe caches the nvidia-smi lookup for the process lifetime: CUDA
// presence does not change between ticks, and a per-tick PATH walk is waste.
var defaultCudaProbe = sync.OnceValue(func() bool {
	_, err := exec.LookPath("nvidia-smi")
	return err == nil
})

// collect runs the once-per-tick MeshLLM poll and assembles the heartbeat
// metrics and identity: mesh id and invite token are resent every tick.
func (s *serviceLoop) collect(ctx context.Context, current agent.Config) (agent.NodeMetrics, agent.HeartbeatIdentity) {
	identity := agent.HeartbeatIdentity{AgentVersion: s.agentVersion, ReloadNonce: s.lastReloadNonce}
	// One consistent manager per tick: a runtime switch mid-tick must not mix two
	// managers' state into one metrics object. REQ-OBS-008.
	manager, installError := s.managerSnapshot()
	metrics := runtimeMetrics(manager, s.loadState, current, s.activeRequests.Value(), installError)
	// Observed host capabilities ride every tick: the scheduler's vLLM gate
	// fails closed on absent fields, so only actually-probed values are
	// reported — including an explicit false. REQ-NODE-016 / REQ-OBS-014.
	capabilityGoos := s.goos
	if capabilityGoos == "" {
		capabilityGoos = runtime.GOOS
	}
	probe := s.cudaProbe
	if probe == nil {
		probe = defaultCudaProbe
	}
	cudaAvailable := probe()
	metrics.Platform = capabilityGoos
	if metrics.CudaAvailable == nil { metrics.CudaAvailable = &cudaAvailable }
	if manager != nil {
		if coordinator, ok := manager.(agent.MeshCoordinator); ok {
			status, consoleReady := coordinator.PollStatus(ctx)
			profile, _ := agent.SelectedProfile(current)
			metrics = applyMeshStatusMetrics(metrics, profile, status, consoleReady, manager.APIReady(), manager.ReadyModels())
			if budget, ok := manager.(meshRuntimeBudgetReporter); ok {
				metrics.MeshMaxVramGb = budget.MaxVramGb()
			}
			if profile.MeshLLM.Split {
				modelRef := profile.MeshLLM.ModelRef
				if modelRef == "" {
					modelRef = profile.UpstreamModel
				}
				if poller, ok := manager.(splitReadinessPoller); ok {
					if report, ok := poller.PollSplitReadiness(ctx, modelRef); ok {
						metrics.SplitReadiness = &report
					}
				}
			}
			identity.MeshID = coordinator.CurrentMeshID()
			identity.MeshToken = coordinator.CurrentToken()
		} else if direct, ok := manager.(runtimeThroughputPoller); ok {
			// Live throughput rides the same tick: counter deltas since the
			// previous heartbeat become this heartbeat's tok/s. REQ-OBS-009.
			direct.PollThroughput(ctx)
			metrics = agent.MergeRuntimeMetrics(metrics, direct.Metrics())
		}
		if detail := manager.RuntimeErrorDetail(); detail != "" {
			metrics.RuntimeDetail = detail
		}
	}
	// The MeshLLM console does not always report complete GPU memory. Fall back to
	// the host GPU tool for any missing part: total VRAM when absent, and used VRAM
	// when MeshLLM reports only card capacity. This keeps /api/v1/nodes and the UI
	// on trusted GPU telemetry, never split-readiness planner capacity.
	if metrics.GPUMemoryTotalMiB == 0 || metrics.GPUMemoryUsedMiB == 0 {
		runner := s.cmdRunner
		if runner == nil {
			runner = execCommandRunner
		}
		goosName := s.goos
		if goosName == "" {
			goosName = runtime.GOOS
		}
		probeTimeout := s.gpuProbeTimeout
		if probeTimeout <= 0 {
			probeTimeout = defaultGpuProbeTimeout
		}
		gpuCtx, gpuCancel := context.WithTimeout(ctx, probeTimeout)
		gpu := agent.GPUFallbackMetrics(gpuCtx, goosName, runner)
		gpuCancel()
		if gpu.GPUMemoryTotalMiB > 0 || gpu.GPUMemoryUsedMiB > 0 {
			if metrics.GPUName == "" {
				metrics.GPUName = gpu.GPUName
			}
			if metrics.GPUMemoryUsedMiB == 0 {
				metrics.GPUMemoryUsedMiB = gpu.GPUMemoryUsedMiB
			}
			if metrics.GPUMemoryTotalMiB == 0 {
				metrics.GPUMemoryTotalMiB = gpu.GPUMemoryTotalMiB
			}
		}
	}
	s.telemetry.Store(metrics)
	metrics.LastError = s.foldUpdateError(metrics.LastError)
	s.lastMetrics = metrics
	return metrics, identity
}

func (s *serviceLoop) handleResponse(ctx context.Context, response agent.HeartbeatResponse) {
	// A deactivated node is tainted: it keeps heartbeating and self-updating but runs no model.
	// Tear down a running runtime (idempotent) and hold it down until the taint clears. REQ-NODE-011.
	if response.Deactivated {
		s.stateMu.Lock()
		manager := s.currentManager()
		if !s.deactivated {
			s.assignmentEpoch++
			if manager != nil && manager.Runtime() == "strata" {
				manager.SetState("stopping")
				s.loadState.Clear()
			}
		}
		s.strataDeactivated.Store(true)
		if tag := response.DesiredRuntimeVersions.Strata; tag != "" {
			// Store the fleet selection even while tainted without applying legacy
			// directives or scheduling a runtime until the node is reactivated.
			desired := s.cfg.RuntimeVersions
			desired.Strata = tag
			if next, _, err := agent.ApplyDesiredRuntimeVersions(*s.cfg, desired, s.configPath); err == nil {
				*s.cfg = next
			}
		}
		s.stateMu.Unlock()
		if !s.deactivated && manager != nil {
			_ = waitForDrain(ctx, s.activeRequests, manager, s.drainTimeout)
			stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = manager.Stop(stopCtx)
			cancel()
			manager.SetState("deactivated")
		}
		s.deactivated = true
		s.maybeSelfUpdate(ctx, response.DesiredAgentVersion)
		return
	}
	reactivated := s.deactivated
	s.deactivated = false
	// Keep the router's latest one-shot Force Reload pending until an eligible
	// restart claims the slot; only then can collect echo it back. REQ-NODE-012.
	if response.ReloadNonce != "" && response.ReloadNonce != s.lastReloadNonce {
		s.pendingReloadNonce = response.ReloadNonce
	}
	s.stateMu.Lock()
	s.strataDeactivated.Store(false)
	previousVersions := s.cfg.RuntimeVersions
	previousProfile, previouslySelected := agent.SelectedProfile(*s.cfg)
	manager := s.currentManager()
	var currentRuntime string
	if manager != nil {
		currentRuntime = manager.Runtime()
	}
	next, versionsChanged, versionErr := agent.ApplyDesiredRuntimeVersions(*s.cfg, response.DesiredRuntimeVersions, s.configPath)
	var releaseInvalidated bool
	if versionErr == nil {
		if versionsChanged {
			// The persisted change may arrive while another restart owns the slot.
			changes := changedRuntimeVersions(previousVersions, next.RuntimeVersions)
			if changes&strataVersionChange != 0 && previouslySelected && previousProfile.Runtime == "strata" {
				s.invalidateStrataReleaseLocked(manager)
				releaseInvalidated = true
			}
			s.restartMu.Lock()
			s.pendingRuntimeVersions |= changes
			s.restartMu.Unlock()
		}
		*s.cfg = next
	}
	next, _, profilesRestart, err := agent.ApplyDesiredProfilesForRuntime(*s.cfg, response.DesiredProfiles, s.configPath, currentRuntime)
	if err == nil {
		if profilesRestart {
			s.assignmentEpoch++
			if currentRuntime == "strata" && selectedProfileKey(*s.cfg) != selectedProfileKey(next) && !releaseInvalidated {
				profile, selected := agent.SelectedProfile(next)
				if direct, ok := manager.(*agent.StrataManager); ok && selected && profile.Runtime == "strata" && !direct.MatchesRelease(next.RuntimeVersions.Strata) {
					// A release can be persisted while another runtime is selected.
					// Never restore a still-draining older Strata on reassignment.
					direct.InvalidateRelease()
					s.loadState.Clear()
				} else if live, ok := manager.(strataReconcileRuntime); ok && selected && !reactivated && live.ResumeLiveProfile(profile) {
					s.loadState.SetStarting(profile)
					s.restoredStrataEpoch = s.assignmentEpoch
				} else {
					pauseStrataForReconcile(manager, "stopping")
				}
			}
		}
		*s.cfg = next
	}
	epoch := s.assignmentEpoch
	s.stateMu.Unlock()
	if err == nil && versionErr == nil && s.reconcileStrata(ctx, next, epoch, reactivated) {
		s.maybeSelfUpdate(ctx, response.DesiredAgentVersion)
		return
	}
	if manager := s.currentManager(); manager != nil {
		coordinator, isMesh := manager.(agent.MeshCoordinator)
		if isMesh {
			coordinator.ApplyBootstrap(response.MeshBootstrap)
		}
		profile, selected := agent.SelectedProfile(next)
		configOK := versionErr == nil && err == nil
		s.restartMu.Lock()
		versionRestart := selected && s.pendingRuntimeVersions&runtimeVersionTarget(profile.Runtime) != 0
		s.restartMu.Unlock()
		target, _ := s.loadState.Snapshot()
		var restartState string
		switch {
		case reactivated:
			// Taint cleared: relaunch the selected profile even though the desired profiles are
			// unchanged (ApplyDesiredProfiles reports no restart for an unchanged set). REQ-NODE-011.
			if selected && beginRestart(&s.restartMu, &s.restartPending) {
				if profile.Runtime != "strata" || manager.Runtime() == "strata" {
					s.loadState.SetStarting(profile)
				}
				restartState = "starting"
			}
		case configOK && profilesRestart && s.beginProfileRestart(next):
			restartState = "starting"
		case configOK && selected && (versionRestart || s.pendingReloadNonce != "") && beginRestart(&s.restartMu, &s.restartPending):
			// Both directives can use one restart from the current selected
			// profile and persisted runtime versions, not the manager's old input.
			restartState = "starting"
			if versionRestart {
				restartState = "downloading"
				s.loadState.SetStarting(profile)
			}
		case configOK && selected && runtimeKindMismatch(manager, profile) && beginRestart(&s.restartMu, &s.restartPending):
			// A transiently failed runtime switch must not wedge the node: ApplyDesiredProfiles
			// reports no restart for an unchanged set, so a switch that died mid-flight would
			// leave actual and desired runtime kinds disagreeing forever. Reconcile them on
			// every heartbeat and relaunch through the switch path until they agree. REQ-RUN-010.
			if profile.Runtime != "strata" {
				s.loadState.SetStarting(profile)
			}
			restartState = "starting"
		case configOK && target.Runtime == "strata" && s.beginProfileRestart(next):
			// Resume a legacy assignment that still needs a restart after a
			// superseded switch to Strata releases ownership.
			restartState = "starting"
		case s.meshWaitSelfHeal(next, response.MeshBootstrap) && beginRestart(&s.restartMu, &s.restartPending):
			// MeshLLM can occasionally stay tokenless/peerless until a manual Force Reload. After the
			// node reports the stuck waiting state on consecutive heartbeats, relaunch once for this
			// bootstrap/profile key using the same path as Force Reload. REQ-RUN-005.
			restartState = "starting"
		case isMesh && coordinator.NeedsRestart(response.MeshBootstrap) && beginRestart(&s.restartMu, &s.restartPending):
			// Mesh bootstrap changes and readiness self-heal also relaunch from the current selected
			// profile config, so a restart cannot preserve stale render inputs.
			restartState = "starting"
		}
		if restartState != "" {
			if configOK && selected {
				s.startHeartbeatRestart(ctx, next, profile, epoch, restartState)
			} else {
				go s.finishProfileRestart(ctx, next, epoch, restartState, 0)
			}
		}
	}
	s.maybeSelfUpdate(ctx, response.DesiredAgentVersion)
}

// A release change only revokes the applicable assignment. Do not disturb an
// outgoing legacy manager; the epoch already fences its pending Strata switch.
func (s *serviceLoop) invalidateStrataReleaseLocked(manager agent.RuntimeManager) {
	s.assignmentEpoch++
	if manager == nil || manager.Runtime() != "strata" {
		return
	}
	if direct, ok := manager.(*agent.StrataManager); ok {
		direct.InvalidateRelease()
	} else {
		manager.SetState("stopping")
	}
	s.loadState.Clear()
}

// runtimeKindMismatch reports whether the running manager's kind disagrees with the
// selected profile's runtime. Only managed kinds (runtimeSpecs members) participate;
// an unknown legacy runtime must not flap.
func runtimeKindMismatch(manager agent.RuntimeManager, profile agent.ModelProfile) bool {
	if _, ok := runtimeSpecs[profile.Runtime]; !ok {
		return false
	}
	kind := manager.Runtime()
	if _, ok := runtimeSpecs[kind]; !ok {
		return false
	}
	return kind != profile.Runtime
}
