package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nikolanovoselec/codeflare-inference-mesh/packages/node-agent/internal/agent"
)

// The collaborators are the externally served runtime and the router; the
// real heartbeat loop, config handling, drain, and proxy are exercised below.
type strataWithdrawalRuntime struct {
	agent.RuntimeManager
	counter *agent.ActiveCounter
	target  string
	drained chan int
}

func (r *strataWithdrawalRuntime) Runtime() string { return "strata" }

func (r *strataWithdrawalRuntime) TargetURL() string {
	if r.State() == "ready" {
		return r.target
	}
	return ""
}

func (r *strataWithdrawalRuntime) Stop(context.Context) error {
	pending := r.counter.Value()
	r.SetState("stopped")
	select {
	case r.drained <- pending:
	default:
	}
	return nil
}

func strataProxyRequest(proxy http.Handler, path, token string, headers http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if path == "/v1/chat/completions" {
		req = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"qwen4-35b-a3b:Balanced","stream":true}`))
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for name, values := range headers {
		req.Header[name] = values
	}
	out := httptest.NewRecorder()
	proxy.ServeHTTP(out, req)
	return out
}

func TestREQRUN027HeartbeatWithdrawalDrainsAndStopsStrataWithoutReplacement(t *testing.T) {
	profile := agent.ModelProfile{ID: "strata-profile", Version: 3, UpstreamModel: "qwen4-35b-a3b:Balanced", Runtime: "strata", Active: true, PublicAliases: []string{"test-mesh"}}
	disabled := profile
	disabled.Active = false
	for _, tc := range []struct {
		name     string
		profiles []agent.ModelProfile
	}{
		{"profile reassigned out of mesh", []agent.ModelProfile{}},
		{"profile disabled in mesh", []agent.ModelProfile{disabled}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
			defer upstream.Close()
			replacement := profile
			replacement.ID = "replacement-strata-profile"
			afterWithdrawal := make(chan agent.HeartbeatRequest, 1)
			router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request agent.HeartbeatRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					http.Error(w, "invalid heartbeat", http.StatusBadRequest)
					return
				}
				// Match the Worker's array requirement: missing fields and JSON null
				// both decode to nil; JSON [] decodes to a non-nil empty slice.
				if request.PublicModels == nil || request.ActiveProfileIDs == nil {
					http.Error(w, "publicModels and activeProfileIds must be arrays", http.StatusBadRequest)
					return
				}
				profiles := tc.profiles
				if len(request.ActiveProfileIDs) == 0 && len(request.PublicModels) == 0 {
					afterWithdrawal <- request
					profiles = []agent.ModelProfile{replacement}
				}
				_ = json.NewEncoder(w).Encode(agent.HeartbeatResponse{OK: true, DesiredProfiles: profiles})
			}))
			defer router.Close()
			counter := &agent.ActiveCounter{}
			manager := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), target: upstream.URL, counter: counter, drained: make(chan int, 1)}
			cfg := agent.Config{RouterURL: router.URL, RuntimeModel: profile.UpstreamModel, Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}, PublicModels: profile.PublicAliases}
			loop := newLoopForTest(t, cfg, counter, manager, nil, nil)
			loop.goos = "linux"
			loop.cudaProbe = func() bool { return true }
			loop.cmdRunner = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
			loop.loadState.Set(profile)
			proxy, err := agent.ProxyHandler(runtimeTargetFunc(func() string {
				if current := loop.currentManager(); current != nil {
					return current.TargetURL()
				}
				return ""
			}), "test-node-token", counter)
			if err != nil {
				t.Fatal(err)
			}
			request := func() int { return strataProxyRequest(proxy, "/v1/chat/completions", "test-node-token", nil).Code }
			if got := request(); got != http.StatusNoContent {
				t.Fatalf("precondition: working runtime proxy returned %d", got)
			}
			finish := counter.Begin()
			defer finish()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			handled := make(chan struct{})
			go func() {
				defer close(handled)
				loop.tick(ctx)
			}()

			// The withdrawn route must fail closed even while the old request drains.
			ticker := time.NewTicker(10 * time.Millisecond)
			defer ticker.Stop()
			for request() != http.StatusServiceUnavailable {
				select {
				case <-ctx.Done():
					t.Fatal("withdrawn profile still accepts new inference")
				case <-ticker.C:
				}
			}
			finish()
			select {
			case pending := <-manager.drained:
				if pending != 0 {
					t.Errorf("Strata stopped with %d requests still in flight", pending)
				}
			case <-ctx.Done():
				t.Fatal("Strata did not stop after the last in-flight request drained")
			}
			select {
			case <-handled:
			case <-ctx.Done():
				t.Fatal("withdrawal heartbeat did not complete")
			}
			if got := request(); got != http.StatusServiceUnavailable {
				t.Errorf("withdrawn runtime proxy became available again: %d", got)
			}
			loop.tick(ctx)
			if err := loop.currentHeartbeatError(); err != "" {
				t.Fatalf("first heartbeat after Strata withdrawal was rejected: %s", err)
			}
			select {
			case last := <-afterWithdrawal:
				if last.Metrics.LoadedProfileID == profile.ID || last.Metrics.APIReady || slices.Contains(last.Metrics.ReadyModels, profile.UpstreamModel) {
					t.Errorf("withdrawn profile still advertised as loaded: %+v", last)
				}
			default:
				t.Fatal("heartbeat did not advertise both withdrawn lists as empty arrays")
			}
			if selected, ok := agent.SelectedProfile(loop.currentConfig()); !ok || selected.ID != replacement.ID {
				t.Fatalf("did not apply the replacement assignment received after withdrawal: %+v", selected)
			}
		})
	}
}

// Pause reconciliation at its first state read, before it can drain or stop.
// This models a provisioner returning while the manager still owns the launch gate.
type strataPreparingRuntime struct {
	*strataWithdrawalRuntime
	reconciling chan struct{}
	resume      chan struct{}
	paused      atomic.Bool
}

func (r *strataPreparingRuntime) State() string {
	if r.paused.CompareAndSwap(false, true) {
		close(r.reconciling)
		<-r.resume
	}
	return r.RuntimeManager.State()
}

func TestREQRUN027HeartbeatRevokesStrataLaunchBeforePublishingAssignment(t *testing.T) {
	profile := agent.ModelProfile{ID: "strata-profile", Version: 3, UpstreamModel: "qwen4-35b-a3b:Balanced", Runtime: "strata", Active: true}
	replacement := profile
	replacement.ID = "replacement-profile"
	changed := profile
	changed.ContextWindow = 8192
	for _, tc := range []struct {
		name     string
		profiles []agent.ModelProfile
	}{
		{"withdrawal", []agent.ModelProfile{}},
		{"replacement", []agent.ModelProfile{replacement}},
		{"same-version launch settings", []agent.ModelProfile{changed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cfg := agent.Config{Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}}
				counter := &agent.ActiveCounter{}
				manager := &strataPreparingRuntime{
					strataWithdrawalRuntime: &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), counter: counter, drained: make(chan int, 1)},
					reconciling:            make(chan struct{}),
					resume:                 make(chan struct{}),
				}
				manager.SetState("downloading")
				loop := newLoopForTest(t, cfg, counter, manager, nil, nil)
				loop.loadState.SetStarting(profile)
				finish := counter.Begin()
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				prepared, launched := make(chan struct{}), make(chan bool, 1)
				go func() {
					<-prepared
					launched <- manager.RuntimeManager.State() == "downloading"
				}()
				done := make(chan struct{})
				go func() {
					defer close(done)
					loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: tc.profiles})
				}()

				select {
				case <-manager.reconciling:
				case <-ctx.Done():
					t.Error("heartbeat did not reach reconciliation")
					close(prepared)
					close(manager.resume)
					finish()
					return
				}
				current, selected := agent.SelectedProfile(loop.currentConfig())
				if selected != (len(tc.profiles) > 0) || (selected && profileKey(current) != profileKey(tc.profiles[0])) {
					t.Errorf("precondition: heartbeat did not publish the desired assignment: %+v", current)
				}
				// Release the simulated preparation after observing publication.
				// The manager-package test exercises the concrete gate with a fake provisioner and Control launcher.
				close(prepared)
				if <-launched {
					t.Error("outgoing Strata preparation launched Control after publication")
				}
				close(manager.resume)
				synctest.Wait()
				select {
				case <-manager.drained:
					t.Error("outgoing Strata stopped before the active request drained")
				default:
				}
				finish()
				select {
				case pending := <-manager.drained:
					if pending != 0 {
						t.Errorf("Strata stopped with %d active requests", pending)
					}
				case <-ctx.Done():
					t.Error("outgoing Strata did not stop after drain")
				}
				<-done
			})
		})
	}
}

func TestREQRUN027DashboardRestartPreservesStrataDrainDuringSameProfileReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop, outgoing, handler := strataDashboardFixture(t)
		finish := loop.activeRequests.Begin()
		defer finish()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		loop.handleResponse(ctx, agent.HeartbeatResponse{ReloadNonce: "reload-same-profile"})
		synctest.Wait()

		out := strataDashboardRestart(ctx, handler)
		if out.Code != http.StatusOK {
			t.Errorf("dashboard Restart = HTTP %d: %s", out.Code, out.Body.String())
		}
		if outgoing.State() == "stopped" {
			t.Error("dashboard Restart stopped outgoing Strata while the reload's request was in flight")
		}
		finish()
		// Wait for the reload to drain and publish, rather than cancelling it.
		for loop.currentManager() == outgoing && ctx.Err() == nil {
			time.Sleep(100 * time.Millisecond)
		}
		if loop.currentManager() == outgoing || outgoing.State() != "stopped" {
			t.Error("heartbeat reload did not stop and replace outgoing Strata after drain")
		}
	})
}

func TestREQRUN027HeartbeatWithdrawalWinsDuringDashboardStrataRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop, outgoing, handler := strataDashboardFixture(t)
		finish := loop.activeRequests.Begin()
		defer finish()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		dashboard := make(chan *httptest.ResponseRecorder, 1)
		go func() { dashboard <- strataDashboardRestart(ctx, handler) }()
		synctest.Wait()
		select {
		case <-dashboard:
			t.Fatal("dashboard Restart completed before the active request could drain")
		default:
		}
		loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{}})
		if _, selected := agent.SelectedProfile(loop.currentConfig()); selected {
			t.Error("heartbeat did not withdraw Strata while dashboard Restart waited for drain")
		}
		finish()
		select {
		case out := <-dashboard:
			if out.Code != http.StatusOK {
				t.Errorf("dashboard Restart = HTTP %d: %s", out.Code, out.Body.String())
			}
		case <-ctx.Done():
			t.Fatal("dashboard Restart did not settle after drain")
		}
		if got := outgoing.State(); got != "stopped" {
			t.Errorf("dashboard Restart relaunched withdrawn Strata: state = %q", got)
		}
	})
}

func TestREQRUN027DashboardStrataRestartSurvivesRequestCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop, outgoing, handler := strataDashboardFixture(t)
		finish := loop.activeRequests.Begin()
		defer finish()
		requestCtx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			strataDashboardRestart(requestCtx, handler)
		}()
		synctest.Wait()
		if got := outgoing.State(); got != "stopping" {
			t.Fatalf("accepted restart did not begin draining: state = %q", got)
		}

		cancel()
		synctest.Wait()
		if got := outgoing.State(); got != "stopping" {
			t.Errorf("request cancellation interrupted drain: state = %q", got)
		}
		finish()
		<-done
		synctest.Wait()
		// The fixture deliberately lacks settings; reaching provisioning proves
		// Start ran without requiring the native runtime or hardware.
		if got := outgoing.State(); got != "failed" {
			t.Errorf("accepted restart did not reach provisioning after drain: state = %q", got)
		}
	})
}

func TestREQRUN027DashboardStrataRestartRejectsReinstatedAssignment(t *testing.T) {
	for _, reason := range []string{"withdrawal", "replacement", "deactivation"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				loop, outgoing, handler := strataDashboardFixture(t)
				ctx := context.Background()
				finish := loop.activeRequests.Begin()
				defer finish()
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- strataDashboardRestart(ctx, handler) }()
				synctest.Wait()
				if got := outgoing.State(); got != "stopping" {
					t.Fatalf("restart was not draining: state = %q", got)
				}

				reinstateStrataAssignment(t, loop, reason)
				finish()
				if out := <-done; out.Code != http.StatusOK {
					t.Errorf("superseded restart returned HTTP %d: %s", out.Code, out.Body.String())
				}
				synctest.Wait()
				if got := outgoing.State(); got != "stopped" {
					t.Errorf("old restart relaunched Strata on a reinstated assignment: state = %q", got)
				}
				assertFreshStrataReconcile(t, loop, outgoing)
			})
		})
	}
}

func TestREQRUN027HeartbeatStrataRestartRejectsReinstatedAssignment(t *testing.T) {
	for _, tc := range []struct{ outgoingKind, reason string }{
		{"strata", "replacement"},
		{"legacy", "withdrawal"},
		{"no manager", "deactivation"},
	} {
		t.Run(tc.outgoingKind+"/"+tc.reason, func(t *testing.T) {
			router := newRouterFixture(t, agent.HeartbeatResponse{})
			router.server.Config.SetKeepAlivesEnabled(false)
			synctest.Test(t, func(t *testing.T) {
				loop, strata, _ := strataDashboardFixture(t)
				profile, _ := agent.SelectedProfile(loop.currentConfig())
				var outgoing agent.RuntimeManager = strata
				switch tc.outgoingKind {
				case "legacy":
					outgoing = newFakeMeshRuntime(loop.activeRequests)
					loop = newLoopForTest(t, agent.Config{}, loop.activeRequests, outgoing, nil, nil)
				case "no manager":
					outgoing = nil
					loop = newLoopForTest(t, agent.Config{}, loop.activeRequests, nil, nil, nil)
				}
				// Pause entry to the restart attempt, before it can drain or
				// publish a successor (including when there is nothing to stop).
				paused := &strataRestartPause{Context: context.Background(), resume: make(chan struct{})}
				loop.handleResponse(paused, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{profile}, ReloadNonce: "first-restart"})
				synctest.Wait()
				reinstateStrataAssignment(t, loop, tc.reason)
				close(paused.resume)
				synctest.Wait()
				if loop.currentManager() != outgoing {
					t.Error("old heartbeat restart published a manager on a reinstated assignment")
				}
				loop.cfg.RouterURL = router.server.URL
				loop.cudaProbe = func() bool { return false }
				loop.cmdRunner = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
				loop.tick(context.Background())
				if router.requestCount() != 1 || router.request(0).ReloadNonce != "first-restart" {
					t.Error("next wire heartbeat did not echo the accepted, superseded Strata reload")
				}
				synctest.Wait()
				if manager := loop.currentManager(); manager == outgoing || manager == nil || manager.Runtime() != "strata" {
					t.Error("fresh heartbeat did not reconcile the reinstated Strata assignment")
				}
			})
		})
	}
}

func TestREQRUN027HeartbeatPreservesRestoredLegacyBeforeStrataSwitchStops(t *testing.T) {
	for _, stage := range []string{"before-drain", "during-drain"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				loop, outgoing, legacy, strata := legacyStrataSwitchFixture(t)
				ctx := context.Background()
				if stage == "before-drain" {
					paused := &strataRestartPause{Context: ctx, resume: make(chan struct{})}
					loop.handleResponse(paused, strata)
					synctest.Wait()
					loop.handleResponse(ctx, legacy)
					close(paused.resume)
				} else {
					finish := loop.activeRequests.Begin()
					loop.handleResponse(ctx, strata)
					synctest.Wait()
					loop.handleResponse(ctx, legacy)
					finish()
					time.Sleep(500 * time.Millisecond) // Resume the in-progress drain.
				}
				synctest.Wait()
				events := outgoing.eventLog()
				if stage == "before-drain" && slices.Contains(events, "drain poll") {
					t.Error("an already superseded switch polled the legacy runtime for drain")
				}
				if loop.currentManager() != outgoing || slices.Contains(events, "stop") || outgoing.restartCount() != 0 {
					t.Fatalf("superseded switch disrupted the legacy runtime: %v", events)
				}
				status := loop.dashboardStatus("test")
				if status.RuntimeState != "ready" || status.Metrics.LoadedProfileID != legacy.DesiredProfiles[0].ID {
					t.Errorf("restored legacy runtime is not reported ready without another heartbeat: %+v", status.Metrics)
				}
				loop.handleResponse(ctx, legacy)
				synctest.Wait()
				if loop.currentManager() != outgoing || outgoing.restartCount() != 0 || slices.Contains(outgoing.eventLog(), "stop") {
					t.Error("unchanged heartbeat tore down the preserved legacy runtime")
				}
			})
		})
	}
}

func TestREQNODE012REQNODE013HeartbeatDefersRestoredLegacyRestartDuringStrataDrain(t *testing.T) {
	for _, tc := range []struct {
		name              string
		reload            bool
		version           bool
		versionWithSwitch bool
		profileChange     bool
		reactivate        bool
	}{
		{name: "force reload", reload: true},
		{name: "persisted runtime version", version: true},
		{name: "version arrives with Strata switch", version: true, versionWithSwitch: true},
		{name: "reload and version coalesce", reload: true, version: true},
		{name: "profile restart accepts both", reload: true, version: true, profileChange: true},
		{name: "reactivation accepts both", reload: true, version: true, reactivate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := newRouterFixture(t, agent.HeartbeatResponse{})
			router.server.Config.SetKeepAlivesEnabled(false)
			synctest.Test(t, func(t *testing.T) {
				loop, outgoing, legacy, strata := legacyStrataSwitchFixture(t)
				loop.cfg.RouterURL = router.server.URL
				outgoing.status = agent.MeshLLMStatus{Version: "0.72.2"}
				loop.cudaProbe = func() bool { return false }
				loop.cmdRunner = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
				ctx := context.Background()
				if tc.reload {
					legacy.ReloadNonce = "restore-reload"
				}
				const version = "v0.73.0"
				if tc.versionWithSwitch {
					strata.DesiredRuntimeVersions.MeshLLM = version
				} else if tc.version {
					legacy.DesiredRuntimeVersions.MeshLLM = version
				}
				heartbeat := func() agent.HeartbeatRequest {
					index := router.requestCount()
					loop.tick(ctx)
					if router.requestCount() != index+1 {
						t.Fatalf("heartbeat did not reach router: %s", loop.currentHeartbeatError())
					}
					return router.request(index)
				}

				finish := loop.activeRequests.Begin()
				defer finish()
				loop.handleResponse(ctx, strata)
				synctest.Wait()
				loop.handleResponse(ctx, legacy)
				held := heartbeat()
				if got := held.ReloadNonce; got != "" {
					t.Errorf("heartbeat echoed %q before a restart could accept it", got)
				}
				if tc.version {
					if got := held.Metrics.MeshLLMVersion; got != "0.72.2" {
						t.Errorf("wire heartbeat during Strata drain: installed MeshLLM = %q, want observed 0.72.2", got)
					}
					persisted, err := agent.LoadConfig(loop.configPath)
					if err != nil || persisted.RuntimeVersions.MeshLLM != version {
						t.Fatalf("runtime version not persisted while the restart was blocked: %q, %v", persisted.RuntimeVersions.MeshLLM, err)
					}
				}
				finish()
				time.Sleep(500 * time.Millisecond) // Resume the in-progress drain.
				synctest.Wait()
				if loop.currentManager() != outgoing || outgoing.restartCount() != 0 || slices.Contains(outgoing.eventLog(), "stop") {
					t.Fatalf("superseded switch disrupted legacy before a fresh heartbeat: %v", outgoing.eventLog())
				}

				if tc.profileChange {
					profile := legacy.DesiredProfiles[0]
					profile.MeshLLM.MaxVramGb = 16
					legacy.DesiredProfiles = []agent.ModelProfile{profile}
				}
				if tc.reactivate {
					loop.handleResponse(ctx, agent.HeartbeatResponse{Deactivated: true})
				}
				finishRestartDrain := loop.activeRequests.Begin()
				defer finishRestartDrain()
				retry := legacy
				if tc.profileChange || tc.reactivate {
					retry.ReloadNonce = "" // A restart for another reason can accept the pending nonce.
				}
				loop.handleResponse(ctx, retry)
				synctest.Wait()
				accepted := heartbeat()
				if got := accepted.ReloadNonce; got != legacy.ReloadNonce || outgoing.restartCount() != 0 {
					t.Errorf("accepted restart still draining: echo = %q, want %q; events = %v", got, legacy.ReloadNonce, outgoing.eventLog())
				}
				if tc.version && accepted.Metrics.MeshLLMVersion != "0.72.2" {
					t.Errorf("wire heartbeat during accepted legacy drain: installed MeshLLM = %q, want observed 0.72.2", accepted.Metrics.MeshLLMVersion)
				}
				finishRestartDrain()
				time.Sleep(500 * time.Millisecond)
				synctest.Wait()
				if loop.currentManager() != outgoing || outgoing.restartCount() != 1 {
					t.Fatalf("restored legacy did not restart exactly once after drain: %v", outgoing.eventLog())
				}
				if len(outgoing.restartInputs) != 1 {
					t.Fatalf("restart did not render the current assignment: %v", outgoing.eventLog())
				}
				input := outgoing.restartInputs[0]
				if tc.version && input.MeshLLMVersion != version {
					t.Errorf("restart version = %q, want %q", input.MeshLLMVersion, version)
				}
				if tc.profileChange && input.MaxVramGb != 16 {
					t.Errorf("restart VRAM = %v, want 16", input.MaxVramGb)
				}
				loop.handleResponse(ctx, legacy)
				synctest.Wait()
				if outgoing.restartCount() != 1 {
					t.Errorf("same heartbeat restarted legacy again: %v", outgoing.eventLog())
				}
			})
		})
	}
}

func TestREQNODE013HeartbeatOmitsUnknownLegacyVersionUntilLaunch(t *testing.T) {
	for _, tc := range []struct {
		kind     string
		versions agent.RuntimeBinaryVersions
	}{
		{"meshllm", agent.RuntimeBinaryVersions{MeshLLM: "v0.73.0"}},
		{"llamacpp", agent.RuntimeBinaryVersions{LlamaCpp: "b9928"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			router := newRouterFixture(t, agent.HeartbeatResponse{})
			router.server.Config.SetKeepAlivesEnabled(false)
			synctest.Test(t, func(t *testing.T) {
				loop, outgoing, legacy, strata := legacyStrataSwitchFixture(t)
				profile := legacy.DesiredProfiles[0]
				profile.Runtime = tc.kind
				legacy.DesiredProfiles[0] = profile
				loop.cfg.Profiles = legacy.DesiredProfiles
				loop.loadState.Set(profile)
				// No runtime version source: exercise the heartbeat's base fallback.
				loop.setManager(legacyWithoutVersion{RuntimeManager: outgoing, kind: tc.kind}, "")
				loop.cfg.RouterURL = router.server.URL
				loop.cudaProbe = func() bool { return false }
				loop.cmdRunner = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				assertWire := func(stage, nonce string) {
					index := router.requestCount()
					loop.tick(ctx)
					if router.requestCount() != index+1 {
						t.Fatalf("%s: heartbeat did not reach router: %s", stage, loop.currentHeartbeatError())
					}
					got := router.request(index)
					if got.Metrics.MeshLLMVersion != "" || got.Metrics.LlamaCppVersion != "" || got.ReloadNonce != nonce {
						t.Errorf("%s: heartbeat reported MeshLLM %q, llama.cpp %q, nonce %q; want unknown versions and nonce %q", stage, got.Metrics.MeshLLMVersion, got.Metrics.LlamaCppVersion, got.ReloadNonce, nonce)
					}
				}
				switchPause := &strataRestartPause{Context: ctx, resume: make(chan struct{})}
				resumeSwitch := sync.OnceFunc(func() { close(switchPause.resume) })
				defer resumeSwitch()
				loop.handleResponse(switchPause, strata)
				synctest.Wait()
				legacy.DesiredRuntimeVersions = tc.versions
				legacy.ReloadNonce = "restore-reload"
				loop.handleResponse(ctx, legacy)
				assertWire("held by Strata restart", "")
				resumeSwitch()
				synctest.Wait()

				launchPause := &strataRestartPause{Context: ctx, resume: make(chan struct{})}
				defer func() {
					cancel()
					close(launchPause.resume)
				}()
				loop.handleResponse(launchPause, legacy)
				synctest.Wait()
				assertWire("accepted before installer or launch", "restore-reload")
			})
		})
	}
}

// Deliberately exposes no coordinator status or direct-runtime metrics.
type legacyWithoutVersion struct {
	agent.RuntimeManager
	kind string
}

func (r legacyWithoutVersion) Runtime() string { return r.kind }

func TestREQRUN027HeartbeatRecoversLegacyAssignmentAfterSupersededStrataSwitch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop, outgoing, legacy, strata := legacyStrataSwitchFixture(t)
		outgoing.stopped, outgoing.resume = make(chan struct{}), make(chan struct{})
		ctx := context.Background()
		loop.handleResponse(ctx, strata)
		synctest.Wait()
		select {
		case <-outgoing.stopped:
		default:
			close(outgoing.resume)
			t.Fatal("switch did not begin Stop while it owned the assignment")
		}
		loop.handleResponse(ctx, legacy)
		close(outgoing.resume)
		synctest.Wait()
		if loop.currentManager() != outgoing || outgoing.State() != "stopped" || outgoing.restartCount() != 0 {
			t.Fatal("superseded switch launched a runtime despite the restored legacy assignment")
		}
		loop.handleResponse(ctx, legacy)
		synctest.Wait()
		if loop.currentManager() != outgoing || outgoing.restartCount() != 1 {
			t.Fatal("fresh heartbeat did not restore the legacy runtime after a superseded Strata switch")
		}
	})
}

func TestREQRUN027HeartbeatStopsStillWithdrawnStrataAfterSupersededRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop, outgoing, _ := strataDashboardFixture(t)
		ctx := context.Background()
		paused := &strataRestartPause{Context: ctx, resume: make(chan struct{})}
		loop.handleResponse(paused, agent.HeartbeatResponse{ReloadNonce: "first-restart"})
		synctest.Wait()
		loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{}})
		close(paused.resume)
		synctest.Wait()
		if loop.currentManager() != outgoing || outgoing.State() != "stopping" {
			t.Fatal("superseded restart stopped or replaced the withdrawn manager")
		}
		loop.handleResponse(ctx, agent.HeartbeatResponse{})
		synctest.Wait()
		if loop.currentManager() != outgoing || outgoing.State() != "stopped" {
			t.Fatal("normal reconciliation did not stop the still-withdrawn runtime")
		}
	})
}

func legacyStrataSwitchFixture(t *testing.T) (*serviceLoop, *legacyStrataSwitchRuntime, agent.HeartbeatResponse, agent.HeartbeatResponse) {
	t.Helper()
	legacy := agent.ModelProfile{ID: "legacy-profile", Version: 1, Runtime: "meshllm", Active: true}
	strata := agent.ModelProfile{ID: "strata-profile", Version: 1, Runtime: "strata", Active: true}
	counter := &agent.ActiveCounter{}
	outgoing := &legacyStrataSwitchRuntime{fakeMeshRuntime: newFakeMeshRuntime(counter)}
	cfg := agent.Config{Profiles: []agent.ModelProfile{legacy}, ActiveProfileIDs: []string{legacy.ID}}
	loop := newLoopForTest(t, cfg, counter, outgoing, nil, nil)
	loop.loadState.Set(legacy)
	return loop, outgoing, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{legacy}}, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{strata}}
}

type legacyStrataSwitchRuntime struct {
	*fakeMeshRuntime
	stopped, resume chan struct{}
}

func (r *legacyStrataSwitchRuntime) Inflight(ctx context.Context) int {
	r.record("drain poll")
	return r.fakeMeshRuntime.Inflight(ctx)
}

func (r *legacyStrataSwitchRuntime) Stop(ctx context.Context) error {
	r.SetState("stopped")
	if err := r.fakeMeshRuntime.Stop(ctx); err != nil {
		return err
	}
	if r.stopped != nil {
		close(r.stopped)
		select {
		case <-r.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// A restart's bounded context consults its parent deadline before attempting I/O.
type strataRestartPause struct {
	context.Context
	resume chan struct{}
}

func (ctx *strataRestartPause) Deadline() (time.Time, bool) {
	<-ctx.resume
	return ctx.Context.Deadline()
}

func reinstateStrataAssignment(t *testing.T, loop *serviceLoop, reason string) {
	t.Helper()
	profile, _ := agent.SelectedProfile(loop.currentConfig())
	ctx := context.Background()
	switch reason {
	case "withdrawal":
		loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{}})
	case "replacement":
		replacement := profile
		replacement.ID = "replacement-profile"
		loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{replacement}})
	case "deactivation":
		// Skip waiting on the same in-flight request a second time for
		// deactivation; its Stop is still performed.
		deactivateCtx, cancel := context.WithCancel(ctx)
		cancel()
		loop.handleResponse(deactivateCtx, agent.HeartbeatResponse{Deactivated: true})
	}
	loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{profile}})
}

func assertFreshStrataReconcile(t *testing.T, loop *serviceLoop, outgoing agent.RuntimeManager) {
	t.Helper()
	loop.handleResponse(context.Background(), agent.HeartbeatResponse{})
	synctest.Wait()
	if manager := loop.currentManager(); manager == outgoing || manager == nil || manager.Runtime() != "strata" {
		t.Error("fresh heartbeat did not reconcile the reinstated Strata assignment")
	}
}

func TestREQRUN027UnchangedHeartbeatPreservesDashboardStrataStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop, outgoing, handler := strataDashboardFixture(t)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17777/api/runtime/stop", nil)
		req.Header.Set("x-inference-mesh-dashboard-token", "test-dashboard-token")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != http.StatusOK || outgoing.State() != "stopped" {
			t.Fatalf("dashboard Stop failed: HTTP %d, state = %q", out.Code, outgoing.State())
		}
		profile, _ := agent.SelectedProfile(loop.currentConfig())
		loop.handleResponse(context.Background(), agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{profile}})
		synctest.Wait()
		if loop.currentManager() != outgoing || outgoing.State() != "stopped" {
			t.Error("unchanged heartbeat resurrected Strata after dashboard Stop")
		}
	})
}

type exhaustedStrataRuntime struct{ *agent.StrataManager }

func (exhaustedStrataRuntime) RecoveryFailed() bool { return true }

func TestREQRUN028UnchangedHeartbeatPreservesFailedStrataRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop, outgoing, _ := strataDashboardFixture(t)
		outgoing.SetFailure(io.ErrUnexpectedEOF)
		failed := &exhaustedStrataRuntime{StrataManager: outgoing}
		loop.manager = failed
		profile, _ := agent.SelectedProfile(loop.currentConfig())
		for range 2 {
			loop.handleResponse(context.Background(), agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{profile}})
			synctest.Wait()
			if loop.currentManager() != failed || failed.State() != "failed" || failed.TargetURL() != "" {
				t.Fatal("unchanged heartbeat restarted a runtime that exhausted automatic recovery")
			}
		}
		loop.handleResponse(context.Background(), agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{profile}, ReloadNonce: "manual-recovery"})
		synctest.Wait()
		if loop.currentManager() == failed || loop.currentManager() == nil {
			t.Fatal("explicit reload did not replace the failed runtime")
		}
	})
}

func strataDashboardFixture(t *testing.T) (*serviceLoop, *agent.StrataManager, http.Handler) {
	t.Helper()
	// Missing Strata settings fail provisioning before hardware or network I/O,
	// so a stray Start is observable without a native runtime installation.
	profile := agent.ModelProfile{ID: "strata-profile", Version: 3, UpstreamModel: "qwen4-35b-a3b:Balanced", Runtime: "strata", Active: true}
	const address, token = "127.0.0.1:17777", "test-dashboard-token"
	cfg := agent.Config{Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}, DashboardAddress: address, DashboardToken: token}
	outgoing := agent.NewStrataManager(profile, t.TempDir())
	outgoing.SetState("ready")
	loop := newLoopForTest(t, cfg, &agent.ActiveCounter{}, outgoing, nil, nil)
	loop.loadState.Set(profile)
	return loop, outgoing, agent.DashboardHandler(func() agent.DashboardStatus { return loop.dashboardStatus("test") }, &currentRuntimeController{loop: loop})
}

func strataDashboardRestart(ctx context.Context, handler http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17777/api/runtime/restart", nil).WithContext(ctx)
	req.Header.Set("x-inference-mesh-dashboard-token", "test-dashboard-token")
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, req)
	return out
}

type strataPausedStopRuntime struct {
	*strataWithdrawalRuntime
	first   atomic.Bool
	stopped chan struct{}
	resume  chan struct{}
}

func (r *strataPausedStopRuntime) Stop(ctx context.Context) error {
	if err := r.strataWithdrawalRuntime.Stop(ctx); err != nil {
		return err
	}
	if r.first.CompareAndSwap(false, true) {
		close(r.stopped)
		select {
		case <-r.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestREQRUN027StrataRestartDoesNotLaunchAfterDeactivation(t *testing.T) {
	profile := agent.ModelProfile{ID: "strata-profile", Version: 3, UpstreamModel: "qwen4-35b-a3b:Balanced", Runtime: "strata", Active: true}
	cfg := agent.Config{Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}}
	counter := &agent.ActiveCounter{}
	manager := &strataPausedStopRuntime{
		strataWithdrawalRuntime: &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), counter: counter},
		stopped: make(chan struct{}),
		resume:  make(chan struct{}),
	}
	loop := newLoopForTest(t, cfg, counter, manager, nil, nil)
	loop.loadState.Set(profile)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	defer func() {
		select {
		case <-manager.resume:
		default:
			close(manager.resume)
		}
	}()

	var launched atomic.Bool
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		loop.finishStrataRestart(ctx, cfg, profile, manager, 0, func(context.Context, agent.Config, agent.ModelProfile, *agent.MeshBootstrap) (agent.RuntimeManager, string, error) {
			launched.Store(true)
			return manager, "", nil
		})
	}()
	select {
	case <-manager.stopped:
	case <-ctx.Done():
		t.Fatal("pending Strata restart did not stop the old runtime")
	}

	// Hold the restart at Stop's return boundary: no process remains running,
	// and the deactivation heartbeat must take effect before Start is decided.
	deactivated := make(chan struct{})
	go func() {
		defer close(deactivated)
		loop.handleResponse(ctx, agent.HeartbeatResponse{Deactivated: true})
	}()
	select {
	case <-deactivated:
	case <-ctx.Done():
		t.Fatal("deactivation could not complete while the restart was paused")
	}
	if got := manager.State(); got != "deactivated" {
		t.Fatalf("tainted heartbeat left runtime state %q", got)
	}
	close(manager.resume)
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("pending Strata restart did not finish after deactivation")
	}
	if launched.Load() || manager.State() != "deactivated" {
		t.Fatalf("Strata restart did not stay deactivated: launched=%t state=%q", launched.Load(), manager.State())
	}
}

type strataPausedDrainRuntime struct {
	*strataWithdrawalRuntime
	first          atomic.Bool
	polled, resume chan struct{}
}

func (r *strataPausedDrainRuntime) Inflight(ctx context.Context) int {
	if r.first.CompareAndSwap(false, true) {
		close(r.polled)
		select {
		case <-r.resume:
		case <-ctx.Done():
		}
	}
	return 0
}

func decodeSwitchHeartbeat(t *testing.T, body string) agent.HeartbeatResponse {
	t.Helper()
	var response agent.HeartbeatResponse
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func TestREQRUN027OutgoingStrataSwitchLosesOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, pause, directive string
	}{
		{"reassignment-during-drain", "drain", "reassign"},
		{"deactivation-during-stop", "stop", "deactivate"},
		{"deactivation-during-start", "start", "deactivate"},
		{"empty-during-drain", "drain", "empty"},
		{"empty-during-stop", "stop", "empty"},
		{"empty-during-start", "start", "empty"},
		{"omitted-during-start", "start", "omitted"},
		{"uncontested", "none", "omitted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pause := tc.pause
			synctest.Test(t, func(t *testing.T) {
				strata := agent.ModelProfile{ID: "strata-profile", Version: 1, Runtime: "strata", Active: true}
				legacy := agent.ModelProfile{ID: "legacy-profile", Version: 1, Runtime: "meshllm", Active: true}
				cfg := agent.Config{Profiles: []agent.ModelProfile{legacy}, ActiveProfileIDs: []string{legacy.ID}}
				counter := &agent.ActiveCounter{}
				drained := make(chan int, 2)
				base := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), counter: counter, drained: drained}
				var outgoing agent.RuntimeManager = base
				paused, resume := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(resume) })
				defer release()
				switch pause {
				case "drain":
					outgoing = &strataPausedDrainRuntime{strataWithdrawalRuntime: base, polled: paused, resume: resume}
				case "stop":
					outgoing = &strataPausedStopRuntime{strataWithdrawalRuntime: base, stopped: paused, resume: resume}
				}
				loop := newLoopForTest(t, cfg, counter, outgoing, nil, nil)
				loop.loadState.SetStarting(legacy)
				loop.restartPending = true
				private := newFakeMeshRuntime(counter)
				var launched atomic.Bool
				ctx := context.Background()
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					loop.finishProfileRestartWithStarter(ctx, cfg, 0, "starting", 0, func(context.Context, agent.Config, agent.ModelProfile, *agent.MeshBootstrap) (agent.RuntimeManager, string, error) {
						// This fake replacement has already launched when paused. A
						// later invalidation must still stop it before returning.
						launched.Store(true)
						if pause == "start" {
							close(paused)
							<-resume
						}
						return private, "unpublished install error", nil
					})
				}()
				synctest.Wait()
				if pause != "none" {
					select {
					case <-paused:
					default:
						t.Fatalf("switch did not reach %s", pause)
					}
					switch tc.directive {
					case "reassign":
						loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{strata}})
						loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{legacy}})
					case "deactivate":
						loop.handleResponse(ctx, agent.HeartbeatResponse{Deactivated: true})
					case "empty":
						loop.handleResponse(ctx, decodeSwitchHeartbeat(t, `{"ok":true,"desiredProfiles":[]}`))
					case "omitted":
						loop.handleResponse(ctx, decodeSwitchHeartbeat(t, `{"ok":true}`))
					}
				}
				release()
				synctest.Wait()
				select {
				case <-finished:
				default:
					t.Fatal("superseded switch did not finish")
				}
				if tc.directive == "omitted" {
					if manager, problem := loop.managerSnapshot(); manager != private || problem != "unpublished install error" || !launched.Load() || len(drained) != 1 {
						t.Fatalf("owned switch did not stop Strata and publish the legacy replacement: %T, %q", manager, problem)
					}
					return
				}
				if manager, problem := loop.managerSnapshot(); manager != outgoing || problem != "" {
					t.Errorf("superseded switch published a replacement: %T, %q", manager, problem)
				}
				if tc.directive == "empty" {
					if selected, ok := agent.SelectedProfile(loop.currentConfig()); ok {
						t.Errorf("empty mesh assignment retained a selected profile: %q", selected.ID)
					}
				}
				if pause == "start" {
					if !slices.Contains(private.eventLog(), "stop") {
						t.Fatal("unpublished replacement was left running")
					}
				} else if launched.Load() {
					t.Fatal("superseded switch launched a legacy replacement")
				}
				if pause == "drain" && len(drained) != 0 {
					t.Fatal("superseded switch stopped Strata after the assignment changed")
				}
			})
		})
	}
}

func TestREQRUN027EmptyHeartbeatPreservesLegacyOnlyAssignment(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loop, manager, legacy, _ := legacyStrataSwitchFixture(t)
		loop.handleResponse(context.Background(), decodeSwitchHeartbeat(t, `{"ok":true,"desiredProfiles":[]}`))
		synctest.Wait()
		status := loop.dashboardStatus("test")
		if selected, ok := agent.SelectedProfile(loop.currentConfig()); !ok || selected.ID != legacy.DesiredProfiles[0].ID ||
			loop.currentManager() != manager || status.RuntimeState != "ready" || status.Metrics.LoadedProfileID != selected.ID ||
			slices.Contains(manager.eventLog(), "stop") || manager.restartCount() != 0 {
			t.Fatalf("empty heartbeat disrupted a legacy-only assignment: selected=%q metrics=%+v events=%v", selected.ID, status.Metrics, manager.eventLog())
		}
	})
}

// Stand-in for the supervised process: resuming admission allows future
// probes, but does not restore cached readiness. The real manager's probe
// behavior is exercised in TestREQRUN027RestoredStrataRequiresFreshLiveProbes.
type restorableStrataRuntime struct {
	*strataPausedDrainRuntime
	profile      agent.ModelProfile
	probeAllowed bool
}

func (r *restorableStrataRuntime) MatchesProfile(p agent.ModelProfile) bool {
	return profileKey(r.profile) == profileKey(p)
}

func (r *restorableStrataRuntime) PauseForReconcile(state string) {
	r.probeAllowed = false
	r.SetState(state)
}

func (r *restorableStrataRuntime) ResumeLiveProfile(p agent.ModelProfile) bool {
	if !r.MatchesProfile(p) || r.State() == "stopped" {
		return false
	}
	r.probeAllowed = true
	r.SetState("starting")
	return true
}

func (r *restorableStrataRuntime) freshReadyProbe() {
	if r.probeAllowed && r.State() == "starting" {
		r.SetState("ready")
	}
}

func TestREQRUN027HeartbeatPreservesRestoredLiveStrataBeforeStop(t *testing.T) {
	strata := agent.ModelProfile{ID: "strata-profile", Version: 1, Runtime: "strata", Active: true, UpstreamModel: "qwen4-35b-a3b:Balanced"}
	legacy := agent.ModelProfile{ID: "legacy-profile", Version: 1, Runtime: "llamacpp", Active: true}
	for _, tc := range []struct {
		name     string
		profiles []agent.ModelProfile
	}{
		{"outgoing-switch", []agent.ModelProfile{legacy}},
		{"direct-withdrawal", []agent.ModelProfile{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				counter := &agent.ActiveCounter{}
				base := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), target: "http://127.0.0.1:4419", counter: counter, drained: make(chan int, 1)}
				paused := &strataPausedDrainRuntime{strataWithdrawalRuntime: base, polled: make(chan struct{}), resume: make(chan struct{})}
				outgoing := &restorableStrataRuntime{strataPausedDrainRuntime: paused, profile: strata}
				release := sync.OnceFunc(func() { close(paused.resume) })
				defer release()
				cfg := agent.Config{
					Profiles:           []agent.ModelProfile{strata},
					ActiveProfileIDs:   []string{strata.ID},
					RuntimeModel:       strata.UpstreamModel,
					LlamaCppBinaryPath: filepath.Join(t.TempDir(), "not-installed"),
				}
				loop := newLoopForTest(t, cfg, counter, outgoing, nil, nil)
				loop.loadState.Set(strata)
				ctx := context.Background()
				loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: tc.profiles})
				synctest.Wait()
				select {
				case <-paused.polled:
				default:
					t.Fatal("switch did not reach drain")
				}
				if outgoing.TargetURL() != "" {
					t.Fatal("outgoing Strata still accepts new inference while draining")
				}
				restored := agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{strata}}
				loop.handleResponse(ctx, restored)
				release()
				synctest.Wait()
				if outgoing.TargetURL() != "" {
					t.Error("restoration exposed Strata before a fresh probe")
				}
				outgoing.freshReadyProbe()
				assertServing := func() {
					t.Helper()
					status := loop.dashboardStatus("test")
					if loop.currentManager() != outgoing || len(base.drained) != 0 || outgoing.TargetURL() != base.target ||
						status.RuntimeState != "ready" || status.Metrics.LoadedProfileID != strata.ID {
						t.Fatalf("restored Strata did not keep serving on its original process: target=%q stopped=%t metrics=%+v", outgoing.TargetURL(), len(base.drained) != 0, status.Metrics)
					}
				}
				assertServing()
				loop.handleResponse(ctx, restored)
				synctest.Wait()
				assertServing()
			})
		})
	}
}

func TestREQRUN027SupersededHardMeshLLMStartDoesNotCrashAndReconciles(t *testing.T) {
	// Select a local executable, then fail writing its model config before it
	// can launch. This exercises the real adapter without a download or process.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "mesh-llm"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	dataFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(dataFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		strata := agent.ModelProfile{ID: "strata-profile", Version: 1, Runtime: "strata", Active: true}
		mesh := agent.ModelProfile{ID: "mesh-profile", Version: 1, Runtime: "meshllm", Active: true, ContextWindow: 8192, MeshLLM: agent.MeshLLMSettings{ModelRef: "test-model"}}
		cfg := agent.Config{Profiles: []agent.ModelProfile{mesh}, ActiveProfileIDs: []string{mesh.ID}, DataDir: dataFile, MeshLLMAllowUnpinned: true, MeshLLMFlavor: "cpu"}
		counter := &agent.ActiveCounter{}
		outgoing := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), counter: counter, drained: make(chan int, 1)}
		loop := newLoopForTest(t, cfg, counter, outgoing, nil, nil)
		loop.loadState.SetStarting(mesh)
		loop.restartPending = true
		ctx := context.Background()
		func() {
			defer func() {
				if panicValue := recover(); panicValue != nil {
					t.Errorf("superseded hard start crashed during replacement cleanup: %v", panicValue)
				}
			}()
			loop.finishProfileRestartWithStarter(ctx, cfg, 0, "starting", 0, func(ctx context.Context, cfg agent.Config, p agent.ModelProfile, b *agent.MeshBootstrap) (agent.RuntimeManager, string, error) {
				started, _, err := startRuntimeForProfile(ctx, cfg, p, b)
				if err == nil || !strings.Contains(err.Error(), "write mesh-llm config:") {
					t.Fatalf("fixture did not produce the hard MeshLLM config-write failure: %v", err)
				}
				if started != nil {
					t.Errorf("hard start returned a non-nil runtime (%T) despite not starting a process", started)
				}
				select {
				case <-outgoing.drained:
				default:
					t.Error("outgoing Strata teardown had not completed before the starter returned")
				}
				// Change assignment before the failed result is offered for publication.
				loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{strata}})
				// The real hard failure above has no install diagnostic. Supply one
				// on the stale result so accidental publication is distinguishable.
				return started, "stale MeshLLM install diagnostic", err
			})
		}()
		if current, installError := loop.managerSnapshot(); current != outgoing || installError != "" {
			t.Errorf("superseded result published manager %T or install error %q", current, installError)
		}
		if runtimeError := outgoing.LastError(); runtimeError != "" {
			t.Errorf("superseded start failure escaped into the outgoing manager: %q", runtimeError)
		}
		assertFreshStrataReconcile(t, loop, outgoing)
	})
}

func TestREQRUN027DashboardStartLeavesOutgoingStrataStoppedDuringSameProfileReload(t *testing.T) {
	t.Run("REQ-RUN-027: dashboard Start leaves the outgoing runtime stopped during a same-profile reload", func(t *testing.T) {
		// No native settings are needed: a stray Start will change the state but
		// provisioning will fail validation before touching hardware or the network.
		profile := agent.ModelProfile{ID: "strata-profile", Version: 3, UpstreamModel: "qwen4-35b-a3b:Balanced", Runtime: "strata", Active: true}
		cfg := agent.Config{
			Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID},
			DashboardAddress: "127.0.0.1:17777", DashboardToken: "test-dashboard-token",
		}
		outgoing := agent.NewStrataManager(profile, t.TempDir())
		outgoing.SetState("starting")
		loop := newLoopForTest(t, cfg, &agent.ActiveCounter{}, outgoing, nil, nil)
		loop.loadState.SetStarting(profile)
		if !beginRestart(&loop.restartMu, &loop.restartPending) {
			t.Fatal("could not claim the same-profile reload")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		stopped, resume, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
		replacement := agent.NewStrataManager(profile, t.TempDir())
		go func() {
			defer close(finished)
			defer finishRestart(&loop.restartMu, &loop.restartPending)
			loop.finishStrataRestart(ctx, cfg, profile, outgoing, 0, func(context.Context, agent.Config, agent.ModelProfile, *agent.MeshBootstrap) (agent.RuntimeManager, string, error) {
				close(stopped)
				<-resume
				return replacement, "", nil
			})
		}()
		defer func() {
			close(resume)
			select {
			case <-finished:
			case <-ctx.Done():
				t.Error("same-profile reload did not finish")
			}
		}()
		select {
		case <-stopped:
		case <-ctx.Done():
			t.Fatal("reload did not stop the outgoing manager")
		}
		if got := outgoing.State(); got != "stopped" {
			t.Fatalf("before dashboard Start, outgoing Strata state = %q, want stopped", got)
		}

		handler := agent.DashboardHandler(func() agent.DashboardStatus { return loop.dashboardStatus("test") }, &currentRuntimeController{loop: loop})
		req := httptest.NewRequest(http.MethodPost, "http://"+cfg.DashboardAddress+"/api/runtime/start", nil).WithContext(ctx)
		req.Header.Set("x-inference-mesh-dashboard-token", cfg.DashboardToken)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != http.StatusOK {
			t.Fatalf("dashboard Start = HTTP %d: %s", out.Code, out.Body.String())
		}
		if got := outgoing.State(); got != "stopped" {
			t.Fatalf("dashboard Start revived outgoing Strata during reload: state = %q", got)
		}
	})
}

func TestREQRUN027StrataProxyAdmitsOnlyAuthenticatedInferenceWithoutCallerCredentials(t *testing.T) {
	const events = "data: {\"choices\":[]}\n\ndata: [DONE]\n\n"
	seen := make(chan http.Header, 4)
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, events)
	}))
	defer runtime.Close()
	manager := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(&agent.ActiveCounter{}), target: runtime.URL}
	proxy, err := agent.ProxyHandler(manager, "test-node-token")
	if err != nil {
		t.Fatal(err)
	}
	if got := strataProxyRequest(proxy, "/v1/chat/completions", "test-wrong-token", nil); got.Code != http.StatusUnauthorized {
		t.Errorf("invalid bearer got HTTP %d", got.Code)
	}
	for _, path := range []string{"/v1/models", "/v1/status", "/metrics", "/v1/telemetry"} {
		if got := strataProxyRequest(proxy, path, "test-node-token", nil); got.Code != http.StatusNotFound {
			t.Errorf("private Strata path %s got HTTP %d", path, got.Code)
		}
	}
	select {
	case headers := <-seen:
		t.Fatalf("unauthenticated or private request reached runtime (content type %q)", headers.Get("Content-Type"))
	default:
	}
	got := strataProxyRequest(proxy, "/v1/chat/completions", "test-node-token", http.Header{
		"X-Api-Key":              {"test-caller-key"}, // The pinned Strata server recognizes this credential header.
		"Cf-Access-Client-Secret": {"test-access-secret"},
		"X-Api-Token":            {"test-api-token"},
	})
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "text/event-stream" || got.Body.String() != events {
		t.Fatalf("authenticated streaming inference = HTTP %d %q", got.Code, got.Body.String())
	}
	select {
	case headers := <-seen:
		for _, name := range []string{"Authorization", "X-Api-Key", "Cf-Access-Client-Secret", "X-Api-Token"} {
			if len(headers.Values(name)) != 0 {
				t.Errorf("caller credential header %s was forwarded to Strata", name)
			}
		}
	default:
		t.Fatal("authenticated inference never reached Strata")
	}
}
