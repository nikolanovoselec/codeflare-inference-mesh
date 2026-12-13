package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nikolanovoselec/codeflare-inference-mesh/packages/node-agent/internal/agent"
)

const (
	strataBaselineFixture = "v0.2.29"
	strataPreviousFixture = "v0.2.28"
)

func strataVersionSelection(t *testing.T, cfg agent.Config) string {
	t.Helper()
	wire, err := json.Marshal(cfg.RuntimeVersions)
	if err != nil {
		t.Fatal(err)
	}
	var versions map[string]string
	if err := json.Unmarshal(wire, &versions); err != nil {
		t.Fatal(err)
	}
	return versions["strata"]
}

func strataReleaseHeartbeat(t *testing.T, tag string) agent.HeartbeatResponse {
	t.Helper()
	return decodeSwitchHeartbeat(t, `{"ok":true,"desiredRuntimeVersions":{"strata":"`+tag+`"}}`)
}

func strataVersionProfile() agent.ModelProfile {
	return agent.ModelProfile{ID: "strata-profile", Version: 3, UpstreamModel: "qwen4-35b-a3b:Balanced", Runtime: "strata", Active: true}
}

// Keep the real heartbeat, restart coordinator, and ingress. The fixture takes
// the place of the external Strata install/serve adapter, without network or CUDA.
func useStrataVersionStarter(t *testing.T, start func(context.Context, agent.Config, agent.ModelProfile, *agent.MeshBootstrap) (agent.RuntimeManager, string, error)) {
	t.Helper()
	original := runtimeSpecs["strata"]
	fixture := original
	fixture.start = start
	runtimeSpecs["strata"] = fixture
	t.Cleanup(func() { runtimeSpecs["strata"] = original })
}

func TestREQNODE013StrataVersionOnlyHeartbeatDrainsAndRollsSelectedRuntime(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer upstream.Close()
	counter := &agent.ActiveCounter{}
	old := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), target: upstream.URL, counter: counter, drained: make(chan int, 2)}
	profile := strataVersionProfile()
	cfg := agent.Config{Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}}
	loop := newLoopForTest(t, cfg, counter, old, nil, nil)
	loop.loadState.Set(profile)
	loop.cmdRunner = func(context.Context, string, ...string) ([]byte, error) { return nil, nil }
	loop.cudaProbe = func() bool { return false }
	proxy, err := agent.ProxyHandler(runtimeTargetFunc(func() string { return loop.currentManager().TargetURL() }), "node-token", counter)
	if err != nil {
		t.Fatal(err)
	}
	request := func() int { return strataProxyRequest(proxy, "/v1/chat/completions", "node-token", nil).Code }
	if got := request(); got != http.StatusNoContent {
		t.Fatalf("precondition: baseline Strata inference returned %d", got)
	}

	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		var started []agent.Config
		replacement := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), target: upstream.URL, counter: counter, drained: make(chan int, 2)}
		useStrataVersionStarter(t, func(_ context.Context, cfg agent.Config, _ agent.ModelProfile, _ *agent.MeshBootstrap) (agent.RuntimeManager, string, error) {
			started = append(started, cfg)
			return replacement, "", nil
		})
		// Persisting the explicit built-in tag must not disturb a manager
		// launched from a legacy config with no release selection.
		loop.handleResponse(ctx, strataReleaseHeartbeat(t, strataBaselineFixture))
		synctest.Wait()
		if len(started) != 0 || old.TargetURL() == "" {
			t.Fatal("explicit built-in release restarted the equivalent legacy baseline")
		}

		finish := sync.OnceFunc(counter.Begin())
		defer finish()
		response := strataReleaseHeartbeat(t, strataPreviousFixture)
		loop.handleResponse(ctx, response)
		synctest.Wait()

		// Check admission without making an HTTP request into a different sync bubble.
		if old.TargetURL() != "" {
			t.Error("old Strata release still accepts new inference while draining")
		}
		status := loop.dashboardStatus("test")
		metrics, _ := loop.collect(ctx, loop.currentConfig())
		if status.Metrics.LoadedProfileID != "" || status.Metrics.APIReady || metrics.LoadedProfileID != "" || metrics.APIReady {
			t.Errorf("invalidated Strata still reported ready: dashboard=%+v heartbeat=%+v", status.Metrics, metrics)
		}
		if len(old.drained) != 0 || len(started) != 0 {
			t.Error("Strata was replaced before the in-flight request drained")
		}
		finish()
		time.Sleep(time.Second) // advances the bubble's drain poll clock
		synctest.Wait()
		select {
		case inFlight := <-old.drained:
			if inFlight != 0 {
				t.Errorf("Strata stopped with %d active requests", inFlight)
			}
		default:
			t.Error("version-only heartbeat never drained and stopped Strata")
		}
		if len(started) != 1 || loop.currentManager() != replacement {
			t.Fatalf("version-only heartbeat did not publish one replacement: launches=%d manager=%T", len(started), loop.currentManager())
		}
		if got := strataVersionSelection(t, started[0]); got != strataPreviousFixture {
			t.Errorf("replacement received release %q, want %q", got, strataPreviousFixture)
		}
		selected, ok := agent.SelectedProfile(loop.currentConfig())
		if !ok || selected.ID != profile.ID || selected.Version != profile.Version {
			t.Errorf("version rollout changed the selected profile: %+v", selected)
		}

		// Repeated/omitted Strata directives and other runtimes' version changes
		// neither roll this Strata manager nor erase its persisted selection.
		loop.handleResponse(ctx, response)
		loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredRuntimeVersions: agent.RuntimeBinaryVersions{MeshLLM: "v0.73.0", LlamaCpp: "b9928", Vllm: "0.19.0"}})
		synctest.Wait()
		if len(started) != 1 || loop.currentManager() != replacement || len(replacement.drained) != 0 {
			t.Fatal("an unchanged Strata release or unrelated version change replaced Strata again")
		}
		loaded, err := agent.LoadConfig(loop.configPath)
		if err != nil {
			t.Fatal(err)
		}
		if got := strataVersionSelection(t, loaded); got != strataPreviousFixture {
			t.Errorf("reloaded Strata selection after omitted directive = %q, want %q", got, strataPreviousFixture)
		}
	})
	if got := request(); got != http.StatusNoContent {
		t.Errorf("rolled Strata did not resume inference: HTTP %d", got)
	}
}

func TestREQRUN027DashboardStopStopsInvalidatedStrataDuringPendingRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		loop, outgoing, handler := strataDashboardFixture(t)
		finish := sync.OnceFunc(loop.activeRequests.Begin())
		defer finish()

		restart := make(chan *httptest.ResponseRecorder, 1)
		go func() { restart <- strataDashboardRestart(ctx, handler) }()
		synctest.Wait()
		select {
		case out := <-restart:
			t.Fatalf("precondition: dashboard Restart returned HTTP %d before the active request drained", out.Code)
		default:
		}

		loop.handleResponse(ctx, strataReleaseHeartbeat(t, strataPreviousFixture))
		if got := strataVersionSelection(t, loop.currentConfig()); got != strataPreviousFixture {
			t.Fatalf("precondition: heartbeat selected Strata release %q, want %q", got, strataPreviousFixture)
		}
		if got := outgoing.State(); got != "stopping" {
			t.Fatalf("precondition: outgoing Strata state = %q, want stopping", got)
		}

		// Explicit Stop must act on the outgoing manager while Restart is still draining.
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17777/api/runtime/stop", nil)
		req.Header.Set("x-inference-mesh-dashboard-token", "test-dashboard-token")
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if got := outgoing.State(); out.Code != http.StatusOK || got != "stopped" {
			t.Fatalf("dashboard Stop returned HTTP %d with outgoing Strata state %q before drain, want HTTP 200 and stopped", out.Code, got)
		}

		finish()
		if out := <-restart; out.Code != http.StatusOK || outgoing.State() != "stopped" {
			t.Errorf("superseded dashboard Restart returned HTTP %d with outgoing Strata state %q, want HTTP 200 and stopped", out.Code, outgoing.State())
		}
	})
}

func TestREQNODE013StrataHeartbeatPersistsSelectionWithoutRollingOtherRuntimes(t *testing.T) {
	for _, kind := range []string{"meshllm", "llamacpp", "vllm"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				profile := agent.ModelProfile{ID: "selected-profile", Runtime: kind, Active: true, Version: 1}
				cfg := agent.Config{Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}}
				counter := &agent.ActiveCounter{}
				manager := &strataVersionUnrelatedRuntime{fakeMeshRuntime: newFakeMeshRuntime(counter), kind: kind}
				loop := newLoopForTest(t, cfg, counter, manager, nil, nil)
				loop.loadState.Set(profile)
				loop.handleResponse(context.Background(), strataReleaseHeartbeat(t, strataPreviousFixture))
				synctest.Wait()
				if loop.currentManager() != manager || manager.State() != "ready" || len(manager.eventLog()) != 0 {
					t.Errorf("Strata selection disturbed the ready %s process: state=%q process events=%v", kind, manager.State(), manager.eventLog())
				}
				loaded, err := agent.LoadConfig(loop.configPath)
				if err != nil {
					t.Fatalf("Strata fleet selection was not persisted on the %s node: %v", kind, err)
				}
				if got := strataVersionSelection(t, loaded); got != strataPreviousFixture {
					t.Errorf("persisted Strata selection = %q, want %q", got, strataPreviousFixture)
				}
			})
		})
	}
}

type strataVersionUnrelatedRuntime struct {
	*fakeMeshRuntime
	kind string
}

func (r *strataVersionUnrelatedRuntime) Runtime() string { return r.kind }

func TestREQRUN027StrataVersionChangeRevokesPreparingLifetimeAndQueuedReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		counter := &agent.ActiveCounter{}
		profile := strataVersionProfile()
		baseline := strataReleaseHeartbeat(t, strataBaselineFixture)
		previous := strataReleaseHeartbeat(t, strataPreviousFixture)
		cfg := agent.Config{Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}, RuntimeVersions: baseline.DesiredRuntimeVersions}
		old := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), target: "http://127.0.0.1:4419", counter: counter, drained: make(chan int, 2)}
		old.SetState("downloading")
		loop := newLoopForTest(t, cfg, counter, old, nil, nil)
		loop.loadState.SetStarting(profile)

		// Simulate preparation completing successfully after the version has
		// been invalidated, even if the cancellation signal was not observed.
		// The manager-package launch tests exercise the concrete Control gate.
		prepared := make(chan struct{})
		completePreparation := sync.OnceFunc(func() { close(prepared) })
		defer completePreparation()
		launchedOld := make(chan struct{}, 1)
		go func() {
			<-prepared
			if old.State() == "downloading" {
				old.SetState("ready")
				launchedOld <- struct{}{}
			}
		}()

		resume := make(chan struct{})
		resumeRestart := sync.OnceFunc(func() { close(resume) })
		defer resumeRestart()
		var started []agent.Config
		replacement := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), counter: counter, drained: make(chan int, 1)}
		useStrataVersionStarter(t, func(_ context.Context, cfg agent.Config, _ agent.ModelProfile, _ *agent.MeshBootstrap) (agent.RuntimeManager, string, error) {
			started = append(started, cfg)
			return replacement, "", nil
		})

		// Hold the restart which captures the intermediate version. Returning
		// to the same desired version as the original manager is not permission
		// for that manager (or the intermediate restart) to launch.
		loop.handleResponse(&strataRestartPause{Context: ctx, resume: resume}, previous)
		synctest.Wait()
		loop.handleResponse(ctx, baseline)
		completePreparation()
		synctest.Wait()
		if len(launchedOld) != 0 || old.TargetURL() != "" || len(started) != 0 {
			t.Errorf("invalidated work reached launch or served after release reinstatement: old launches=%d, target=%q, replacements=%d", len(launchedOld), old.TargetURL(), len(started))
		}
		resumeRestart()
		synctest.Wait()
		for _, cfg := range started {
			if got := strataVersionSelection(t, cfg); got != strataBaselineFixture {
				t.Errorf("superseded restart started release %q after latest heartbeat selected %q", got, strataBaselineFixture)
			}
		}
		// Reconciliation must recover even if the next heartbeat omits a
		// version directive: the persisted selection is already the latest.
		loop.handleResponse(ctx, agent.HeartbeatResponse{OK: true})
		synctest.Wait()
		if len(started) != 1 || loop.currentManager() != replacement {
			t.Fatalf("latest Strata release did not reconcile exactly once: launches=%d, manager=%T", len(started), loop.currentManager())
		}
		if got := strataVersionSelection(t, started[0]); got != strataBaselineFixture {
			t.Errorf("reconciled release = %q, want %q", got, strataBaselineFixture)
		}
	})
}
