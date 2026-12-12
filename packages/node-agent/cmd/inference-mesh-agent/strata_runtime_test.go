package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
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
			router := newRouterFixture(t, agent.HeartbeatResponse{DesiredProfiles: tc.profiles})
			counter := &agent.ActiveCounter{}
			manager := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), target: upstream.URL, counter: counter, drained: make(chan int, 1)}
			cfg := agent.Config{RouterURL: router.server.URL, RuntimeModel: profile.UpstreamModel, Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}, PublicModels: profile.PublicAliases}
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
			loop.tick(ctx)
			if router.requestCount() < 2 {
				t.Fatal("withdrawing Strata interrupted the heartbeat exchange")
			}
			last := router.request(router.requestCount() - 1)
			if slices.Contains(last.ActiveProfileIDs, profile.ID) || last.Metrics.LoadedProfileID == profile.ID || last.Metrics.APIReady || slices.Contains(last.Metrics.ReadyModels, profile.UpstreamModel) {
				t.Errorf("withdrawn profile still advertised as active or loaded: %+v", last)
			}
			if got := request(); got != http.StatusServiceUnavailable {
				t.Errorf("withdrawn runtime proxy became available again: %d", got)
			}
		})
	}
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
