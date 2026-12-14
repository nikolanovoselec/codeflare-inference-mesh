package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func strataProfileFixture(t *testing.T, model string, settings string) ModelProfile {
	t.Helper()
	var profile ModelProfile
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"id":"strata-profile","version":3,"runtime":"strata","upstreamModel":%q,"active":true,"sourceMode":"strata-native","strata":%s}`, model, settings)), &profile); err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestREQRUN027StrataWithdrawalDoesNotChangeLegacyEmptyAssignment(t *testing.T) {
	profile := ModelProfile{ID: "legacy-profile", Runtime: "llamacpp", Active: true, UpstreamModel: "legacy-model"}
	cfg := Config{Profiles: []ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}, RuntimeModel: profile.UpstreamModel}
	next, _, restart, err := ApplyDesiredProfiles(cfg, []ModelProfile{}, filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	selected, ok := SelectedProfile(next)
	if !ok || selected.ID != profile.ID || restart {
		t.Fatalf("empty assignment removed or restarted existing non-Strata profile: selected=%q restart=%t", selected.ID, restart)
	}
}

func TestREQRUN027StrataProfileRetainsExplicitFalseZeroAndOff(t *testing.T) {
	const model = "example/qwen4-test:IQ4_XS"
	profile := strataProfileFixture(t, model, `{"modelRef":"example/qwen4-test:IQ4_XS","kvStreaming":false,"vramReserveMib":0,"drafting":"off","vision":"off"}`)
	wire, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Strata map[string]any `json:"strata"`
	}
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{"modelRef": model, "kvStreaming": false, "vramReserveMib": float64(0), "drafting": "off", "vision": "off"} {
		if got := decoded.Strata[key]; got != want {
			t.Errorf("persisted strata.%s = %v, want %v", key, got, want)
		}
	}
	if _, present := decoded.Strata["kvResident"]; present {
		t.Error("an absent optional setting must not become an explicit value on persistence")
	}
}

type strataPreparedFixture struct {
	Exe        string   `json:"exe"`
	Args       []string `json:"args"`
	Cwd        string   `json:"cwd"`
	Tokenizer  string   `json:"tokenizer"`
	ModelName  string   `json:"model_name"`
	Arch       string   `json:"arch"`
	Drafting   string   `json:"drafting"`
	DraftModel string   `json:"draft_model,omitempty"`
	DraftTap   string   `json:"draft_tap,omitempty"`
}

type strataFixtureProcess struct {
	*fakeMeshProcess
}

func (p strataFixtureProcess) PID() int { return os.Getpid() }

func strataArg(args []string, name string) string {
	// Use the last value (normally only one), as an upstream CLI parser does.
	value := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			value = args[i+1]
		}
	}
	return value
}

func writeStrataFixtureJSON(path string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o600)
}

func TestREQRUN027StrataLaunchRendersFormatSpecificSettingsAndUsesOfflineLoopback(t *testing.T) {
	for _, tc := range []struct {
		name, model, exe, settings string
		preparedArgs               []string
		want                       map[string]string
		unwanted                   []string
	}{
		{
			name: "Qwen4 native pack", model: "qwen4-35b-a3b:Balanced", exe: "component:strata-q4-lite/strata-q4-lite",
			settings:     `"contextWindow":262144,"parallel":1,"vramReserveMib":4096,"prefill":1024,"drafting":"off","vision":"off"`,
			preparedArgs: []string{"--model", "Qwen4-35B-A3B-Balanced.strata", "--ple-gguf", "ple.gguf", "--max-ctx", "8192"},
			want:         map[string]string{"--max-ctx": "262144", "--vram-reserve": "4096", "--chunk": "1024"},
			unwanted:     []string{"--vram-reserve-mib", "--prefill", "--kv-resident", "--ple-io", "--expert-cache", "--conversation-cache-mib"},
		},
		{
			name: "Qwen4 split GGUF", model: "example/qwen4-test:IQ4_XS", exe: "component:strata-q4-lite",
			settings:     `"contextWindow":327680,"parallel":1,"vramReserveMib":0,"prefill":1024,"kv":"int8","kvStreaming":true,"kvResident":32768,"pleIO":"ram","drafting":"off","vision":"off","revision":"7c0fc16c05d8a7049e91b067cba651e623181a6d","shard1":"shard1.gguf","shard2":"shard2.gguf"`,
			preparedArgs: []string{"--native", "shard1.gguf", "--native-dense-gguf", "shard1.gguf", "--ple-gguf", "shard2.gguf", "--max-context", "8192", "--vram-reserve-mib", "512"},
			want:         map[string]string{"--native": "shard1.gguf", "--ple-gguf": "shard2.gguf", "--max-context": "327680", "--vram-reserve-mib": "0", "--prefill": "1024", "--kv-resident": "32768", "--ple-io": "ram", "--kv": "int8"},
			unwanted:     []string{"--vram-reserve", "--chunk"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := strataProfileFixture(t, tc.model, fmt.Sprintf(`{"modelRef":%q,"bindPort":4419,%s}`, tc.model, tc.settings))
			launches := make(chan strataLaunch, 1)
			manager := managerWithStrataFixture(t, profile, tc.exe, tc.preparedArgs, false, launches)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := manager.Start(ctx); err != nil {
				t.Fatal(err)
			}
			launch := waitForStrataLaunch(t, ctx, launches)
			if len(launch.argv) == 0 || launch.argv[0] != "serve" || strataArg(launch.argv, "--host") != "127.0.0.1" || strataArg(launch.argv, "--port") != "4419" || !slices.Contains(launch.argv, "--offline") || strataArg(launch.argv, "--ready-file") == "" {
				t.Fatalf("not a foreground offline loopback launch with a ready record: %q", launch.argv)
			}
			configBytes, err := os.ReadFile(strataArg(launch.argv, "--profile"))
			if err != nil {
				t.Fatal(err)
			}
			var config strataPreparedFixture
			if err := json.Unmarshal(configBytes, &config); err != nil {
				t.Fatal(err)
			}
			if config.ModelName != tc.model || config.Exe != tc.exe || config.Drafting != "off" {
				t.Errorf("private profile changed requested identity, engine or drafting: %+v", config)
			}
			for opt, want := range tc.want {
				got := strataArg(config.Args, opt)
				if opt == "--native" || opt == "--ple-gguf" {
					got = filepath.Base(got)
				}
				if got != want {
					t.Errorf("prepared %s = %q, want %q (argv %q)", opt, got, want, config.Args)
				}
			}
			for _, opt := range tc.unwanted {
				if slices.Contains(config.Args, opt) {
					t.Errorf("prepared argv contains wrong-format option %s: %q", opt, config.Args)
				}
			}
		})
	}
}

type strataLaunch struct {
	argv []string
	proc strataFixtureProcess
	env  []string
}

func TestREQRUN031StrataJointPrefillLaunch(t *testing.T) {
	const model = "qwen4-35b-a3b:Compact"
	for _, enabled := range []bool{false, true} {
		profile := strataProfileFixture(t, model, fmt.Sprintf(`{"modelRef":%q,"parallel":4,"kv":"int8","experimentalJointPrefill":%t}`, model, enabled))
		launches := make(chan strataLaunch, 1)
		manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "Compact.strata"}, false, launches)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		if err := manager.Start(ctx); err != nil {
			cancel()
			t.Fatal(err)
		}
		launch := waitForStrataLaunch(t, ctx, launches)
		cancel()
		var experiment []string
		for _, entry := range launch.env {
			if strings.HasPrefix(entry, "STRATA_COALESCE_") {
				experiment = append(experiment, entry)
			}
		}
		want := []string(nil)
		if enabled {
			want = []string{"STRATA_COALESCE_PREFILL=4", "STRATA_COALESCE_TOKENS=1050000", "STRATA_COALESCE_WAIT_MS=250"}
		}
		if !slices.Equal(experiment, want) {
			t.Errorf("enabled=%t: Control received %v, want %v", enabled, experiment, want)
		}
	}
}

func managerWithStrataFixture(t *testing.T, profile ModelProfile, exe string, args []string, withPreparedDrafter bool, launches chan<- strataLaunch) *StrataManager {
	t.Helper()
	dataDir := t.TempDir()
	prepared := filepath.Join(dataDir, "prepared.json")
	cfg := strataPreparedFixture{Exe: exe, Args: slices.Clone(args), Cwd: dataDir, Tokenizer: filepath.Join(dataDir, "tokenizer"), ModelName: "catalog-default", Arch: "qwen4exp_q4_lite", Drafting: "off"}
	if err := os.Mkdir(cfg.Tokenizer, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, arg := range cfg.Args {
		if filepath.Ext(arg) == ".gguf" || filepath.Ext(arg) == ".strata" {
			cfg.Args[i] = filepath.Join(dataDir, arg)
			if err := os.WriteFile(cfg.Args[i], []byte("prepared artifact fixture"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if withPreparedDrafter {
		cfg.Drafting = "dflash2"
		cfg.DraftModel = filepath.Join(dataDir, "qwen4-35b-a3b-dflash2.q4_0.pack")
		cfg.DraftTap = "block-input"
		if err := os.WriteFile(cfg.DraftModel, []byte("prepared drafter fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeStrataFixtureJSON(prepared, cfg); err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(dataDir, "bin", "strata")
	if err := os.Mkdir(filepath.Dir(control), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(control, []byte("not executed; fake Control launcher"), 0o700); err != nil {
		t.Fatal(err)
	}
	manager := newStrataManager(profile, prepared, control, dataDir, func(ctx context.Context, binary string, argv, env []string, _ io.Writer) (meshProcess, error) {
		if binary != control {
			return nil, fmt.Errorf("started %q instead of the managed Control binary %q", binary, control)
		}
		proc := strataFixtureProcess{newFakeMeshProcess(nil)}
		proc.exitOnSignal = true
		select {
		case launches <- strataLaunch{argv: slices.Clone(argv), proc: proc, env: slices.Clone(env)}:
			return proc, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = manager.Stop(ctx)
	})
	return manager
}

func TestREQRUN027StrataDoesNotLaunchAfterStoppingDuringPreparation(t *testing.T) {
	t.Run("REQ-RUN-027: a scheduled Strata launch cannot cross the stopping transition", func(t *testing.T) {
		const model = "qwen4-35b-a3b:Balanced"
		profile := strataProfileFixture(t, model, `{"modelRef":"qwen4-35b-a3b:Balanced","bindPort":4419,"drafting":"off","vision":"off"}`)
		launches := make(chan strataLaunch, 1)
		manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "model.strata", "--ple-gguf", "ple.gguf"}, false, launches)
		prepared := manager.prepared
		manager.prepared = strataProvision{}
		preparing, resume := make(chan struct{}), make(chan struct{})
		manager.provision = func(context.Context, string, ModelProfile) (strataProvision, error) {
			close(preparing)
			// Successful preparation can race with withdrawal; don't depend on the
			// provisioner noticing cancellation before returning its result.
			<-resume
			return prepared, nil
		}

		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if err := manager.Start(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case <-preparing:
		case <-ctx.Done():
			close(resume)
			t.Fatal("Strata did not reach preparation")
		}
		manager.mu.Lock()
		done := manager.lifetime.done
		manager.mu.Unlock()

		// Reconciliation withdraws admission before it drains and calls Stop.
		// Returning to the same assignment must not revive unfinished preparation.
		manager.PauseForReconcile("stopping")
		if manager.ResumeLiveProfile(profile) {
			t.Error("restoration resumed a lifetime that never launched")
		}
		close(resume)
		select {
		case launch := <-launches:
			t.Fatalf("Strata launched Control after entering stopping: %q", launch.argv)
		case <-done:
		case <-ctx.Done():
			t.Fatal("scheduled Strata launch did not settle after preparation returned")
		}
		select {
		case launch := <-launches:
			t.Fatalf("Strata launched Control after entering stopping: %q", launch.argv)
		default:
		}
	})
}

func TestREQRUN027StrataReleaseInvalidationDiscardsLateVerifiedPreparation(t *testing.T) {
	const model = "qwen4-35b-a3b:Balanced"
	profile := strataProfileFixture(t, model, `{"modelRef":"qwen4-35b-a3b:Balanced","bindPort":4419,"drafting":"off","vision":"off"}`)
	launches := make(chan strataLaunch, 1)
	manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "model.strata", "--ple-gguf", "ple.gguf"}, false, launches)
	prepared := manager.prepared
	prepared.releaseVersion, prepared.controlVersion, prepared.engineVersion = "v0.2.29", "0.1.78", "0.1.77"
	manager.prepared = strataProvision{}
	preparing, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	signalPreparing := sync.OnceFunc(func() { close(preparing) })
	manager.provision = func(context.Context, string, ModelProfile) (strataProvision, error) {
		signalPreparing()
		<-resume // Even a successful but late result is no longer authorized.
		return prepared, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-preparing:
	case <-ctx.Done():
		t.Fatal("Strata did not reach provisioning")
	}
	manager.InvalidateRelease()
	release()
	if err := manager.Stop(ctx); err != nil {
		t.Fatalf("superseded preparation did not settle: %v", err)
	}
	if len(launches) != 0 || manager.TargetURL() != "" || manager.APIReady() {
		t.Error("superseded preparation reached foreground launch or inference")
	}
	if metrics := manager.Metrics(); metrics.StrataReleaseVersion != "" || metrics.StrataControlVersion != "" || metrics.StrataEngineVersion != "" {
		t.Errorf("superseded preparation published version evidence: %+v", metrics)
	}
	if manager.MatchesRelease("v0.2.29") || manager.ResumeLiveProfile(profile) || manager.Start(ctx) == nil {
		t.Error("superseded manager could resume after the original release was selected again")
	}
}

func waitForStrataLaunch(t *testing.T, ctx context.Context, launches <-chan strataLaunch) strataLaunch {
	t.Helper()
	select {
	case launch := <-launches:
		return launch
	case <-ctx.Done():
		t.Fatalf("no Control process launched: %v", ctx.Err())
		return strataLaunch{}
	}
}

type strataLiveFixture struct {
	model, modelState, drafting string
	engineModel, instanceState  string
	instanceID, visionDevice    string
	visionNote                  string
	engineImages                json.RawMessage
	modelContext, statusContext int
	loaded, vision, empty       bool
	inference                   *atomic.Int32
	batchStatus                 string
	batchTelemetry              string
	timingGate                   <-chan struct{}
	timingEntered                chan<- struct{}
}

func (f strataLiveFixture) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/v1/chat/completions":
		if f.inference != nil {
			f.inference.Add(1)
		}
		http.NotFound(w, r)
	case "/v1/models":
		if f.empty {
			fmt.Fprint(w, `{"object":"list","data":[]}`)
			return
		}
		modalities := `"text"`
		if f.vision {
			modalities += `,"image"`
		}
		fmt.Fprintf(w, `{"object":"list","data":[{"id":%q,"status":{"value":%q},"max_model_len":%d,"architecture":{"input_modalities":[%s]}}]}`, f.model, f.modelState, f.modelContext, modalities)
	case "/v1/status":
		if f.batchStatus != "" {
			fmt.Fprint(w, f.batchStatus)
			return
		}
		inFlight := 0
		if f.loaded {
			inFlight = 2
		}
		fmt.Fprintf(w, `{"service":"strata","model":%q,"loaded":%t,"context":{"max_positions":%d},"activity":{"in_flight":%d},"vision":{"enabled":%t,"available":%t,"error":null}}`, f.model, f.loaded, f.statusContext, inFlight, f.vision, f.vision)
	case "/v1/telemetry":
		if f.timingGate != nil {
			select {
			case f.timingEntered <- struct{}{}:
			default:
			}
			select {
			case <-f.timingGate:
			case <-r.Context().Done():
				return
			}
		}
		if f.batchTelemetry != "" {
			fmt.Fprint(w, f.batchTelemetry)
			return
		}
		state := f.instanceState
		if state == "" {
			state = "ready"
		}
		fmt.Fprintf(w, `{"instance":{"id":%q,"state":%q}}`, f.instanceID, state)
	case "/metrics":
		name := f.engineModel
		if name == "" {
			name = f.model
		}
		images := f.engineImages
		if len(images) == 0 {
			images = json.RawMessage("null")
		}
		fmt.Fprintf(w, `{"engine":{"model":%q,"drafting":%q,"max_context":%d,"images":%s,"vision_device":%q,"vision_note":%q}}`, name, f.drafting, f.modelContext, images, f.visionDevice, f.visionNote)
	default:
		http.NotFound(w, r)
	}
}

func startStrataLiveFixture(t *testing.T) (RuntimeManager, *atomic.Pointer[strataLiveFixture], <-chan strataLaunch, int, string) {
	t.Helper()
	const model = "qwen4-35b-a3b:UD-IQ4_XS"
	var live atomic.Pointer[strataLiveFixture]
	live.Store(&strataLiveFixture{model: model, modelState: "loaded", drafting: "dflash2", instanceID: "10bf71f2392a46cc95e5f87d068a0a2e", modelContext: 327680, statusContext: 327680, loaded: true})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { live.Load().serve(w, r) }))
	t.Cleanup(server.Close)
	port := server.Listener.Addr().(*net.TCPAddr).Port
	profile := strataProfileFixture(t, model, fmt.Sprintf(`{"modelRef":%q,"bindPort":%d,"contextWindow":327680,"drafting":"dflash2","vision":"off"}`, model, port))
	profile.ContextWindow = 327680
	launches := make(chan strataLaunch, 2)
	manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite", []string{"--native", "shard1.gguf", "--native-dense-gguf", "shard1.gguf", "--ple-gguf", "shard2.gguf", "--max-context", "327680"}, true, launches)
	return manager, &live, launches, port, model
}

func TestREQOBS012StrataReportsAttemptedProfileOnFailure(t *testing.T) {
	const ref = "qwen4-35b-a3b:Balanced"
	profile := strataProfileFixture(t, ref, `{"modelRef":"qwen4-35b-a3b:Balanced"}`)
	manager := NewStrataManager(profile, t.TempDir())
	manager.provision = func(_ context.Context, _ string, attempted ModelProfile) (strataProvision, error) {
		return strataProvision{}, fmt.Errorf("setup failed for version %d", attempted.Version)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(p ModelProfile) {
		t.Helper()
		awaitStrata(t, ctx, "no terminal setup failure", func() bool { return manager.State() == "failed" })
		got := manager.Metrics()
		if got.StrataFailedProfileID != p.ID || got.StrataFailedProfileVersion != p.Version || got.LoadedProfileID != "" ||
			got.LastError != fmt.Sprintf("setup failed for version %d", p.Version) {
			t.Fatalf("expected failure for the attempted profile only, got %+v", got)
		}
	}
	check(profile)
	profile.Version++
	if err := manager.RestartWithProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	check(profile)
	manager.SetFailure(errors.New("unattributed lifecycle failure"))
	if got := manager.Metrics(); got.StrataFailedProfileID != "" || got.StrataFailedProfileVersion != 0 || got.LastError == "" {
		t.Fatalf("unattributed failure must remain machine detail only, got %+v", got)
	}
}

func TestREQNODE013StrataReportsVerifiedReleaseAndComponentVersionsWhenReady(t *testing.T) {
	runtime, _, launches, port, model := startStrataLiveFixture(t)
	manager := runtime.(*StrataManager)
	prepared := manager.prepared
	prepared.releaseVersion, prepared.controlVersion, prepared.engineVersion = "v0.2.29", "0.1.78", "0.1.77"
	manager.prepared = strataProvision{}
	manager.provision = func(context.Context, string, ModelProfile) (strataProvision, error) {
		return prepared, nil
	}
	if metrics := manager.Metrics(); metrics.StrataReleaseVersion != "" {
		t.Errorf("unprovisioned manager advertised the desired release: %+v", metrics)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), port, model)
	awaitStrata(t, ctx, "verified provision never became ready", manager.APIReady)
	metrics := manager.Metrics()
	if metrics.StrataReleaseVersion != "v0.2.29" || metrics.StrataControlVersion != "0.1.78" || metrics.StrataEngineVersion != "0.1.77" {
		t.Errorf("ready runtime did not retain all three verified versions: %+v", metrics)
	}
}

func publishStrataReadyFixture(t *testing.T, launch strataLaunch, port int, model string) {
	t.Helper()
	record := map[string]any{
		"schema_version": 1, "instance_id": "10bf71f2392a46cc95e5f87d068a0a2e",
		"pid": launch.proc.PID(), "api_url": "http://127.0.0.1:" + strconv.Itoa(port),
		"bound_host": "127.0.0.1", "bound_port": port, "model_id": model,
		"model_state": "ready", "api_state": "ready", "created_at": float64(time.Now().UnixNano()) / 1e9,
	}
	if err := writeStrataFixtureJSON(strataArg(launch.argv, "--ready-file"), record); err != nil {
		t.Fatal(err)
	}
}

func awaitStrata(t *testing.T, ctx context.Context, why string, check func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !check() {
		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v", why, ctx.Err())
		case <-tick.C:
		}
	}
}

func TestREQRUN027StrataNativeBatchReadinessChecksLaunchedPackAndInstance(t *testing.T) {
	const ref, current = "qwen4-35b-a3b:Compact", "10bf71f2392a46cc95e5f87d068a0a2e"
	const pack = "Compact_Test.strata"
	for _, tc := range []struct{ name, engineModel, model, instance, state, wantError string }{
		{"expected pack", pack, ref, current, "ready", ""},
		{"wrong pack", "Balanced.strata", ref, current, "ready", "engine model"},
		{"wrong API model", pack, "qwen4-35b-a3b:Balanced", current, "ready", "served model"},
		{"wrong instance", pack, ref, "old-instance", "ready", "instance ID"},
		{"draining instance", pack, ref, current, "draining", "instance state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := strataLiveFixture{model: tc.model, engineModel: tc.engineModel, instanceID: tc.instance, instanceState: tc.state,
				modelState: "loaded", modelContext: 280576, statusContext: 280576, loaded: true}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/status" {
					fmt.Fprintf(w, `{"service":"strata","model":%q,"loaded":true,"context":{"max_positions":280576},"concurrency":{"serving":4}}`, tc.model)
					return
				}
				live.serve(w, r)
			}))
			t.Cleanup(server.Close)
			port := server.Listener.Addr().(*net.TCPAddr).Port
			profile := strataProfileFixture(t, ref, fmt.Sprintf(`{"modelRef":%q,"bindPort":%d,"parallel":4,"contextWindow":280576}`, ref, port))
			launches := make(chan strataLaunch, 1)
			manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "Compact Test.strata"}, false, launches)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if err := manager.Start(ctx); err != nil {
				t.Fatal(err)
			}
			publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), port, ref)
			if tc.wantError == "" {
				awaitStrata(t, ctx, "native batch launch did not become ready", manager.APIReady)
				if got := manager.Metrics(); got.LoadedModel != ref || got.LoadedProfileID != profile.ID || got.StrataContextWindow != 280576 {
					t.Fatalf("native batch launch reported the wrong ready model: %+v", got)
				}
			} else {
				awaitStrata(t, ctx, "did not report the mismatched readiness evidence", func() bool { return strings.Contains(manager.LastError(), tc.wantError) })
				if manager.APIReady() || manager.TargetURL() != "" {
					t.Fatal("mismatched readiness evidence opened the inference target")
				}
			}
		})
	}
}

func TestREQRUN027StrataNativeCPUImageReadiness(t *testing.T) {
	const ref, current = "qwen4-35b-a3b:Compact", "10bf71f2392a46cc95e5f87d068a0a2e"
	const pack = "Compact.strata"
	for _, tc := range []struct {
		name, requested, images, device, note string
		ready, publicVision                   bool
	}{
		{name: "native CPU reader active despite Control reporting text only", requested: "cpu", images: "1", ready: true},
		{name: "CPU reader failed to initialize", requested: "cpu", images: "0"},
		{name: "no native engine image evidence", requested: "cpu", images: "false"},
		{name: "engine reports GPU instead of CPU", requested: "cpu", images: "1", device: "gpu"},
		{name: "public vision summaries without native reader evidence", requested: "cpu", publicVision: true},
		{name: "vision note cannot mask reported GPU", requested: "cpu", images: "1", device: "gpu", note: "CPU fallback"},
		{name: "engine still reads images when vision was turned off", requested: "off", images: "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := strataLiveFixture{model: ref, engineModel: pack, drafting: "mtp", engineImages: json.RawMessage(tc.images), visionDevice: tc.device, visionNote: tc.note, vision: tc.publicVision,
				instanceID: current, modelState: "loaded", modelContext: 280576, statusContext: 280576, loaded: true}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/status" {
					fmt.Fprintf(w, `{"service":"strata","model":%q,"loaded":true,"context":{"max_positions":280576},"concurrency":{"serving":4},"vision":{"enabled":%t,"available":%t,"error":null}}`, ref, tc.publicVision, tc.publicVision)
					return
				}
				live.serve(w, r)
			}))
			t.Cleanup(server.Close)
			port := server.Listener.Addr().(*net.TCPAddr).Port
			profile := strataProfileFixture(t, ref, fmt.Sprintf(`{"modelRef":%q,"bindPort":%d,"parallel":4,"contextWindow":280576,"drafting":"mtp","vision":%q}`, ref, port, tc.requested))
			launches := make(chan strataLaunch, 1)
			manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", pack, "--vision", "Vision.strata", "--mtp", "MTP.strata"}, false, launches)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			if err := manager.Start(ctx); err != nil {
				t.Fatal(err)
			}
			publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), port, ref)
			if tc.ready {
				awaitStrata(t, ctx, "native CPU vision did not become ready", manager.APIReady)
				if got := manager.Metrics(); got.StrataVision != "cpu" || got.StrataDrafting != "mtp" || got.LoadedProfileID != profile.ID || manager.TargetURL() == "" {
					t.Fatalf("expected CPU vision on the supervised target, got %+v", got)
				}
			} else {
				awaitStrata(t, ctx, "expected a vision readiness error", func() bool { return strings.Contains(manager.LastError(), "vision") })
				if manager.APIReady() || manager.TargetURL() != "" {
					t.Fatal("mismatched vision evidence opened the inference target")
				}
			}
		})
	}
}

func TestREQRUN027StrataReadinessEnforcesContextFloor(t *testing.T) {
	const model = "qwen4-35b-a3b:UD-IQ4_XS"
	const instance = "running-instance"
	for _, tc := range []struct {
		name                  string
		fixed, models, status int
		ready                 bool
	}{
		{"Auto below floor in model list", 0, 262143, 262144, false},
		{"Auto below floor in status", 0, 262144, 262143, false},
		{"Auto at floor", 0, 262144, 262144, true},
		{"fixed at floor", 262144, 262144, 262144, true},
		{"higher fixed request not met", 327680, 327680, 262144, false},
		{"higher fixed request met", 327680, 327680, 327680, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := strataProfileFixture(t, model, fmt.Sprintf(`{"modelRef":%q,"contextWindow":%d}`, model, tc.fixed))
			live := strataLiveFixture{model: model, modelState: "loaded", instanceID: instance, modelContext: tc.models, statusContext: tc.status, loaded: true}
			server := httptest.NewServer(http.HandlerFunc(live.serve))
			defer server.Close()
			manager := NewStrataManager(profile, t.TempDir())
			result, err := manager.pollStrataLive(context.Background(), server.URL, instance, profile, "", "", &strataLiveObservations{})
			if tc.ready {
				if err != nil || !result.APIReady || result.StrataContextWindow != min(tc.models, tc.status) {
					t.Fatalf("qualifying live context did not yield ready metrics: %+v, %v", result, err)
				}
			} else if err == nil || result.APIReady {
				t.Fatalf("undersized live context yielded ready metrics: %+v, %v", result, err)
			}
		})
	}
}

func TestREQRUN026StrataProfileRejectsFixedContextBelowFloor(t *testing.T) {
	const model = "qwen4-35b-a3b:Balanced"
	profile := strataProfileFixture(t, model, fmt.Sprintf(`{"modelRef":%q,"contextWindow":262143}`, model))
	if _, err := validateStrataProfile(profile); err == nil {
		t.Fatal("accepted fixed Strata context below 262,144 tokens")
	}
}

func TestREQRUN027StrataWithdrawsReadinessWhenLiveEvidenceDisagrees(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*strataLiveFixture)
	}{
		{"different instance", func(f *strataLiveFixture) { f.instanceID = "previous-instance" }},
		{"wrong model", func(f *strataLiveFixture) { f.model = "previous-model" }},
		{"wrong GGUF engine model despite correct API model", func(f *strataLiveFixture) { f.engineModel = "Compact.strata" }},
		{"model listed but unloaded", func(f *strataLiveFixture) { f.modelState, f.loaded = "unloaded", false }},
		{"undersized context in models", func(f *strataLiveFixture) { f.modelContext = 8192 }},
		{"undersized context in status", func(f *strataLiveFixture) { f.statusContext = 8192 }},
		{"explicit drafter fell back", func(f *strataLiveFixture) { f.drafting = "mtp" }},
		{"vision active despite explicit off", func(f *strataLiveFixture) { f.vision = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, live, launches, port, model := startStrataLiveFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			if err := manager.Start(ctx); err != nil {
				t.Fatal(err)
			}
			publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), port, model)
			awaitStrata(t, ctx, "matching live runtime never became ready", func() bool {
				return manager.State() == "ready" && manager.APIReady() && slices.Equal(manager.ReadyModels(), []string{model}) && manager.TargetURL() != ""
			})
			changed := *live.Load()
			tc.change(&changed)
			live.Store(&changed) // The old ready record still claims success.
			awaitStrata(t, ctx, "stale ready record still exposes a mismatched runtime", func() bool {
				return manager.State() != "ready" && !manager.APIReady() && len(manager.ReadyModels()) == 0 && manager.TargetURL() == ""
			})
		})
	}
}

type strataProbeTransport func(*http.Request) (*http.Response, error)

func (f strataProbeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestREQRUN027LaunchedStrataCannotResumeBeforeFirstReadiness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "qwen4-35b-a3b:Balanced"
		const port = 4419
		profile := strataProfileFixture(t, model, `{"modelRef":"qwen4-35b-a3b:Balanced","bindPort":4419,"drafting":"off","vision":"off"}`)
		launches := make(chan strataLaunch, 1)
		manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "model.strata", "--ple-gguf", "ple.gguf"}, false, launches)
		live := strataLiveFixture{
			model: model, modelState: "loaded", drafting: "off", instanceID: "10bf71f2392a46cc95e5f87d068a0a2e",
			modelContext: 327680, statusContext: 327680, loaded: true,
		}
		firstProbe, allowReady := make(chan struct{}), make(chan struct{})
		probeReached := sync.OnceFunc(func() { close(firstProbe) })
		releaseReady := sync.OnceFunc(func() { close(allowReady) })
		manager.client.Transport = strataProbeTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/v1/telemetry" {
				probeReached()
				select {
				case <-allowReady:
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			}
			out := httptest.NewRecorder()
			live.serve(out, req)
			return out.Result(), nil
		})

		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := manager.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer manager.Stop(context.Background())
		defer releaseReady()
		publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), port, model)
		select {
		case <-firstProbe:
		case <-ctx.Done():
			t.Fatal("launched Strata did not reach its first live probe")
		}
		if manager.APIReady() || manager.TargetURL() != "" {
			t.Fatal("precondition: Strata advertised readiness before its first probe completed")
		}

		// Simulate withdrawal and restoration while drain has not yet authorized Stop.
		manager.PauseForReconcile("stopping")
		if manager.ResumeLiveProfile(profile) {
			t.Error("restoration resumed a launched Strata process that had never served")
		}
		releaseReady()
		// Give a mistakenly resumed process time for fresh probes too: dropping
		// only the outstanding observation must not let it begin serving later.
		time.Sleep(time.Second)
		synctest.Wait()
		if metrics := manager.Metrics(); metrics.APIReady || len(metrics.ReadyModels) != 0 || manager.TargetURL() != "" {
			t.Errorf("superseded process became routable after withdrawal/restoration: %+v", metrics)
		}
	})
}

func TestREQRUN027RestoredStrataRequiresFreshLiveProbes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "qwen4-35b-a3b:Balanced"
		const port = 4419
		const freshContext = 393216
		profile := strataProfileFixture(t, model, `{"modelRef":"qwen4-35b-a3b:Balanced","bindPort":4419,"drafting":"off","vision":"off"}`)
		launches := make(chan strataLaunch, 2)
		manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "model.strata", "--ple-gguf", "ple.gguf"}, false, launches)
		staleCaptured, allowStale := make(chan struct{}), make(chan struct{})
		freshRequested, allowFresh := make(chan struct{}), make(chan struct{})
		releaseStale := sync.OnceFunc(func() { close(allowStale) })
		releaseFresh := sync.OnceFunc(func() { close(allowFresh) })
		old := strataLiveFixture{model: model, modelState: "loaded", drafting: "off", instanceID: "10bf71f2392a46cc95e5f87d068a0a2e", modelContext: 327680, statusContext: 327680, loaded: true}
		round := 0
		// Run the manager's real probe sequence against controlled HTTP responses.
		// The second complete observation began before the assignment changed;
		// the third starts after restoration and cannot complete until released.
		manager.client.Transport = strataProbeTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/v1/models" {
				round++
				if round == 3 {
					close(freshRequested)
					select {
					case <-allowFresh:
					case <-req.Context().Done():
						return nil, req.Context().Err()
					}
				}
			}
			live := old
			if round >= 3 {
				live.modelContext, live.statusContext = freshContext, freshContext
			}
			out := httptest.NewRecorder()
			live.serve(out, req)
			if round == 2 && req.URL.Path == "/v1/telemetry" {
				close(staleCaptured)
				select {
				case <-allowStale:
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			}
			return out.Result(), nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := manager.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer manager.Stop(context.Background())
		defer releaseStale()
		defer releaseFresh()
		first := waitForStrataLaunch(t, ctx, launches)
		publishStrataReadyFixture(t, first, port, model)
		awaitStrata(t, ctx, "precondition: original process never served", func() bool {
			return manager.APIReady() && manager.TargetURL() != ""
		})
		select {
		case <-staleCaptured:
		case <-ctx.Done():
			t.Fatal("pre-restoration probe did not reach its final response")
		}
		manager.PauseForReconcile("stopping")
		if !manager.ResumeLiveProfile(profile) {
			t.Fatal("paused live process could not resume probing")
		}
		releaseStale()
		select {
		case <-freshRequested:
		case <-ctx.Done():
			t.Fatal("original process did not probe again after restoration")
		}
		if metrics := manager.Metrics(); metrics.APIReady || len(metrics.ReadyModels) != 0 || manager.TargetURL() != "" {
			t.Errorf("restoration published pre-restoration probe evidence: %+v", metrics)
		}
		releaseFresh()
		awaitStrata(t, ctx, "fresh evidence did not restore the original process", func() bool {
			metrics := manager.Metrics()
			return metrics.APIReady && metrics.StrataContextWindow == freshContext && slices.Equal(metrics.ReadyModels, []string{model}) && manager.TargetURL() != ""
		})
		select {
		case <-first.proc.exitCh:
			t.Fatal("restoring the assignment stopped the original process")
		case <-launches:
			t.Fatal("restoring the assignment launched a replacement process")
		default:
		}
		// Stop authorization revokes recovery before the process receives a
		// signal. Repeated assignment changes cannot make it resumable again.
		manager.PauseForReconcile("stopping")
		manager.SetState("stopping")
		manager.PauseForReconcile("stopping")
		if manager.ResumeLiveProfile(profile) || manager.APIReady() || manager.TargetURL() != "" {
			t.Fatal("restoration reopened a process after Stop was authorized")
		}
	})
}

func TestREQRUN027StrataManagerClearsTargetOnExitAndCanRestart(t *testing.T) {
	manager, _, launches, port, model := startStrataLiveFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	first := waitForStrataLaunch(t, ctx, launches)
	publishStrataReadyFixture(t, first, port, model)
	awaitStrata(t, ctx, "first launch not ready", func() bool { return manager.TargetURL() != "" && manager.APIReady() })
	if got := manager.Inflight(ctx); got != 2 {
		t.Errorf("runtime in-flight = %d, want the two requests reported by live status", got)
	}
	first.proc.exitNow(errors.New("unexpected Control exit"))
	awaitStrata(t, ctx, "exited runtime still serves a target", func() bool {
		return manager.State() == "failed" && !manager.APIReady() && len(manager.ReadyModels()) == 0 && manager.TargetURL() == ""
	})
	if manager.(*StrataManager).RecoveryFailed() {
		t.Fatal("an ordinary Control exit must not exhaust automatic recovery")
	}
	if manager.LastError() == "" {
		t.Error("unexpected process exit must be diagnosable")
	}
	if err := manager.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	second := waitForStrataLaunch(t, ctx, launches)
	publishStrataReadyFixture(t, second, port, model)
	awaitStrata(t, ctx, "restart never restored the target", func() bool { return manager.TargetURL() != "" && manager.APIReady() })
	if err := manager.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-second.proc.exitCh:
		if manager.TargetURL() != "" || manager.APIReady() || len(manager.ReadyModels()) != 0 {
			t.Fatal("stopped process still publishes a ready runtime")
		}
	default:
		t.Fatal("Stop returned while the runtime process was still alive")
	}
}

func TestREQRUN028StrataRecoversUnloadedEngineWithoutInference(t *testing.T) {
	for _, nextFailure := range []string{"unload", "exit", "exit-before-ready"} {
		t.Run(nextFailure, func(t *testing.T) { testStrataRecovery(t, nextFailure) })
	}
}

func testStrataRecovery(t *testing.T, nextFailure string) {
	t.Helper()
	manager, live, launches, port, model := startStrataLiveFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	initial := *live.Load()
	var inference atomic.Int32
	initial.inference = &inference
	live.Store(&initial)
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), port, model)
	awaitStrata(t, ctx, "first launch not ready", manager.APIReady)
	healthy := *live.Load()
	failed := healthy
	failed.empty, failed.loaded = true, false
	live.Store(&failed)
	awaitStrata(t, ctx, "unloaded engine still serving", func() bool {
		return !manager.APIReady() && manager.TargetURL() == ""
	})
	replacement := waitForStrataLaunch(t, ctx, launches)
	if manager.APIReady() || manager.TargetURL() != "" {
		t.Fatal("replacement routed before fresh evidence")
	}
	if nextFailure == "exit-before-ready" {
		replacement.proc.exitNow(errors.New("replacement Control exited before readiness"))
	} else {
		live.Store(&healthy)
		publishStrataReadyFixture(t, replacement, port, model)
		awaitStrata(t, ctx, "replacement not ready", manager.APIReady)
		if got := manager.(*StrataManager).Metrics().StrataRecovery; got != "recovered" {
			t.Errorf("recovery report = %q, want recovered", got)
		}
		// Either failure before stable serving exhausts this incident's retry.
		if nextFailure == "exit" {
			replacement.proc.exitNow(errors.New("replacement Control exited"))
		} else {
			live.Store(&failed)
		}
	}
	awaitStrata(t, ctx, "failed recovery does not settle out of rotation", func() bool {
		return manager.State() == "failed" && !manager.APIReady() && manager.TargetURL() == ""
	})
	if !manager.(*StrataManager).RecoveryFailed() || strings.Contains(manager.LastError(), "is reachable") {
		t.Fatalf("terminal recovery not fenced or reports current reachability: %s", manager.LastError())
	}
	if got := inference.Load(); got != 0 {
		t.Errorf("recovery sent %d inference requests", got)
	}
	select {
	case <-launches:
		t.Fatal("restarted after exhausting recovery")
	default:
	}
}

func TestREQRUN028StrataCancelsUnloadedRecoveryDuringWithdrawal(t *testing.T) {
	manager, live, launches, port, model := startStrataLiveFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), port, model)
	awaitStrata(t, ctx, "first launch not ready", manager.APIReady)
	failed := *live.Load()
	failed.empty, failed.loaded = true, false
	live.Store(&failed)
	awaitStrata(t, ctx, "engine not withdrawn", func() bool {
		return !manager.APIReady() && manager.TargetURL() == ""
	})
	manager.(*StrataManager).PauseForReconcile("draining")
	select {
	case <-launches:
		t.Fatal("withdrawing assignment unexpectedly launched a replacement")
	case <-time.After(4 * time.Second):
	}
	if err := manager.Stop(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestREQOBS015StrataExitClearsUnloadedObservation(t *testing.T) {
	manager, live, launches, port, model := startStrataLiveFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	first := waitForStrataLaunch(t, ctx, launches)
	publishStrataReadyFixture(t, first, port, model)
	awaitStrata(t, ctx, "first launch not ready", manager.APIReady)
	failed := *live.Load()
	failed.empty, failed.loaded = true, false
	live.Store(&failed)
	metrics := manager.(*StrataManager).Metrics
	awaitStrata(t, ctx, "unload not observed", func() bool { return metrics().StrataRecovery == "unloaded" })
	first.proc.exitNow(errors.New("unexpected Control exit"))
	awaitStrata(t, ctx, "Control exit not observed", func() bool { return manager.State() == "failed" })
	if got := metrics(); got.StrataRecovery != "" || got.APIReady || got.LastError == "" {
		t.Errorf("Control exit still reports live recovery evidence: %+v", got)
	}
}

func TestREQOBS016NativeStrataReportsObservedExpertPlacement(t *testing.T) {
	const ref = "qwen4-35b-a3b:Compact"
	const instance = "10bf71f2392a46cc95e5f87d068a0a2e"
	var state atomic.Pointer[strataLiveFixture]
	var duringMetrics atomic.Pointer[func()]
	var engine atomic.Value
	engine.Store(`{"engine":{"model":"Compact.strata","gen":1,"vram_experts":8000,"host_experts":2240}}`)
	state.Store(&strataLiveFixture{model: ref, engineModel: "Compact.strata", instanceID: instance,
		modelState: "loaded", modelContext: 280576, statusContext: 280576, loaded: true})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			if hook := duringMetrics.Swap(nil); hook != nil {
				(*hook)()
			}
			fmt.Fprint(w, engine.Load().(string))
			return
		}
		state.Load().serve(w, r)
	}))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	profile := strataProfileFixture(t, ref, fmt.Sprintf(`{"modelRef":%q,"bindPort":%d,"parallel":4,"contextWindow":280576,"vramReserveMib":2048}`, ref, port))
	launches := make(chan strataLaunch, 1)
	manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "Compact.strata"}, false, launches)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	launch := waitForStrataLaunch(t, ctx, launches)
	path := strataArg(launch.argv, "--profile")
	var config struct{ Log string `json:"log"` }
	content, err := os.ReadFile(path)
	if err != nil { t.Fatal(err) }
	if err := json.Unmarshal(content, &config); err != nil { t.Fatal(err) }
	if filepath.Dir(config.Log) != filepath.Dir(path) { t.Fatalf("missing private launch diagnostics file: %q", config.Log) }
	const engineLog = `[strata] 2026-12-13 14:42:29 engine started: /private/strata --serve
q4lite tier: 240 experts (2.3 %) stay in the model file (RAM budget 4096 MiB): read through a pinned ring of 1024 slots when a layer selects them
q4lite tier: every expert is in VRAM or pinned RAM, nothing is read from the drive (RAM budget 4096 MiB)
q4lite tier: 11000 of 14000 MiB of experts on the card (78.1 % of the experts), the rest in pinned RAM; floor 2480 MiB, 10.1 s
`
	if err := os.WriteFile(config.Log, []byte(strings.SplitN(engineLog, "\n", 2)[0]+"\n"), 0o600); err != nil { t.Fatal(err) }
	publishStrataReadyFixture(t, launch, port, ref)
	awaitStrata(t, ctx, "native profile not ready", manager.APIReady)
	check := func(want map[string]any) {
		t.Helper()
		data, err := json.Marshal(manager.Metrics())
		if err != nil { t.Fatal(err) }
		var metrics map[string]any
		if err := json.Unmarshal(data, &metrics); err != nil { t.Fatal(err) }
		if got, exists := metrics["strataPlacement"]; (want == nil && exists) || (want != nil && !reflect.DeepEqual(got, want)) { t.Errorf("placement = %#v, want %#v", metrics["strataPlacement"], want) }
	}
	awaitPlacement := func(want map[string]any) {
		t.Helper()
		awaitStrata(t, ctx, "expected live placement did not arrive", func() bool {
			data, _ := json.Marshal(manager.Metrics())
			var metrics map[string]any
			_ = json.Unmarshal(data, &metrics)
			return reflect.DeepEqual(metrics["strataPlacement"], want)
		})
	}
	awaitPlacement(map[string]any{"vramExperts": float64(8000), "nonVramExperts": float64(2240)})
	// Change the original capture during a probe. Hold the next sample until
	// the counts-only result from that probe has been observed.
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	pauseNext := func() { <-resume }
	appendDuringProbe := func() {
		if err := os.WriteFile(config.Log, []byte(engineLog), 0o600); err != nil {
			t.Error(err)
		}
		engine.Store(`{"engine":{"model":"Compact.strata","gen":1,"vram_experts":8001,"host_experts":2239}}`)
		duringMetrics.Store(&pauseNext)
	}
	duringMetrics.Store(&appendDuringProbe)
	awaitPlacement(map[string]any{"vramExperts": float64(8001), "nonVramExperts": float64(2239)})
	release()
	verified := map[string]any{"vramExperts": float64(8001), "nonVramExperts": float64(2239), "pinnedRamExperts": float64(1999), "ssdExperts": float64(240), "effectiveReserveMib": float64(2480)}
	awaitPlacement(verified)

	// Counts from a later generation remain usable even when the log is
	// still the same stable, single-attempt file that supplied the reserve.
	engine.Store(`{"engine":{"model":"Compact.strata","gen":3,"vram_experts":9000,"host_experts":1240}}`)
	awaitPlacement(map[string]any{"vramExperts": float64(9000), "nonVramExperts": float64(1240)})

	// Restore generation 1 in the fixture to exercise a second attempt
	// independently of the generation gate. Tag the first settled probe
	// after the append with new counts so its published result is distinct.
	engine.Store(`{"engine":{"model":"Compact.strata","gen":1,"vram_experts":8001,"host_experts":2239}}`)
	awaitPlacement(verified)
	settledSample := func() {
		engine.Store(`{"engine":{"model":"Compact.strata","gen":1,"vram_experts":8002,"host_experts":2238}}`)
	}
	appendSecondStart := func() {
		file, err := os.OpenFile(config.Log, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		_, err = file.WriteString("[strata] 2026-12-13 14:43:29 engine started: /private/strata --serve\n")
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			t.Errorf("append second start: write=%v close=%v", err, closeErr)
		}
		duringMetrics.Store(&settledSample)
	}
	duringMetrics.Store(&appendSecondStart)
	awaitPlacement(map[string]any{"vramExperts": float64(8002), "nonVramExperts": float64(2238)})

	// Restore valid evidence on the original inode so that neither the
	// attempt count nor the generation can mask the identity check.
	if err := os.WriteFile(config.Log, []byte(engineLog), 0o600); err != nil {
		t.Fatal(err)
	}
	awaitPlacement(map[string]any{"vramExperts": float64(8002), "nonVramExperts": float64(2238), "pinnedRamExperts": float64(1998), "ssdExperts": float64(240), "effectiveReserveMib": float64(2480)})

	replacement := filepath.Join(filepath.Dir(config.Log), "replacement.log")
	if err := os.WriteFile(replacement, []byte(strings.Replace(engineLog, "2480 MiB", "3000 MiB", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	replacementSample := func() {
		engine.Store(`{"engine":{"model":"Compact.strata","gen":1,"vram_experts":9001,"host_experts":1239}}`)
	}
	replaceDuringProbe := func() {
		if err := os.Rename(replacement, config.Log); err != nil {
			t.Error(err)
			return
		}
		// Use the following probe so the replacement is already in place
		// when its snapshot is taken.
		duringMetrics.Store(&replacementSample)
	}
	duringMetrics.Store(&replaceDuringProbe)
	awaitPlacement(map[string]any{"vramExperts": float64(9001), "nonVramExperts": float64(1239)})
	if err := manager.Stop(ctx); err != nil { t.Fatal(err) }
	check(nil)
}

func TestREQOBS016NativeStrataBoundsStartupLogEvidence(t *testing.T) {
	const reserveLine = "q4lite tier: 11000 of 14000 MiB of experts on the card (78.1 % of the experts), the rest in pinned RAM; floor 2480 MiB, 10.1 s\n"
	const first = "[strata] 2026-12-13 14:42:29 engine started: /private/strata --serve\n" +
		"q4lite tier: every expert is in VRAM or pinned RAM, nothing is read from the drive (RAM budget 4096 MiB)\n" + reserveLine
	const disk = "q4lite tier: 240 experts (2.3 %) stay in the model file (RAM budget 4096 MiB): read through a pinned ring of 1024 slots when a layer selects them\n"
	if _, ok := readStrataPlacementLog(nil); ok {
		t.Fatal("an unavailable log must not be cached as a completed scan")
	}
	for _, tc := range []struct {
		name, log    string
		reserve, ssd string
	}{
		{"explicit no SSD", first, "2480", "0"},
		{"multiple complete attempts", first + first, "", ""},
		{"partial next marker", first + "[strata] 2026-12-13", "", ""},
		{"start marker outside read window", first + strings.Repeat("unrelated output\n", 9000), "", ""},
		{"conflicting reserve", first + strings.Replace(reserveLine, "2480", "3000", 1) + disk, "", "240"},
		{"conflicting SSD counts", first + disk + strings.Replace(disk, "240 experts", "120 experts", 1) + disk, "2480", ""},
		{"repeated equal SSD counts", first + disk + disk, "2480", "240"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture, err := os.CreateTemp(t.TempDir(), "engine.log")
			if err != nil {
				t.Fatal(err)
			}
			defer capture.Close()
			if _, err := capture.WriteString(tc.log); err != nil {
				t.Fatal(err)
			}
			scan, ok := readStrataPlacementLog(capture)
			if !ok || !reflect.DeepEqual(scan.reserve, strataPlacementNumber(tc.reserve)) || !reflect.DeepEqual(scan.ssd, strataPlacementNumber(tc.ssd)) {
				t.Fatalf("expected reserve=%q, SSD=%q from the capture; got %+v (read=%v)", tc.reserve, tc.ssd, scan, ok)
			}
		})
	}
}

func TestREQOBS016NativeStrataServesWithoutStartupCapture(t *testing.T) {
	const model = "qwen4-35b-a3b:Compact"
	live := strataLiveFixture{model: model, engineModel: "Compact.strata", instanceID: "10bf71f2392a46cc95e5f87d068a0a2e", modelState: "loaded", modelContext: 280576, statusContext: 280576, loaded: true}
	server := httptest.NewServer(http.HandlerFunc(live.serve))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	profile := strataProfileFixture(t, model, fmt.Sprintf(`{"modelRef":%q,"bindPort":%d,"parallel":4,"contextWindow":280576}`, model, port))
	launches := make(chan strataLaunch, 1)
	manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "Compact.strata"}, false, launches)
	// Use a real path collision to make only the optional capture unavailable.
	blocked := t.TempDir()
	if err := os.Mkdir(filepath.Join(blocked, "engine.log"), 0o700); err != nil {
		t.Fatal(err)
	}
	manager.capturePlacement = func(_ string, plan []byte) ([]byte, *os.File) { return withStrataPlacementLog(blocked, plan) }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	launch := waitForStrataLaunch(t, ctx, launches)
	publishStrataReadyFixture(t, launch, port, model)
	awaitStrata(t, ctx, "native profile must serve without optional capture", manager.APIReady)
	if got := manager.Metrics(); got.StrataPlacement != nil || manager.TargetURL() != server.URL {
		t.Fatalf("expected serving without fabricated placement, got %+v", got)
	}
	const private = "/private/model/engine.log: driver detail"
	launch.proc.exitNow(errors.New(private))
	awaitStrata(t, ctx, "native Control failure not observed", func() bool { return manager.State() == "failed" })
	got := manager.Metrics()
	if got.APIReady || strings.Contains(got.LastError, private) || !strings.Contains(got.LastError, "Check the node agent service log") {
		t.Fatalf("expected safe and actionable native failure, got %+v", got)
	}
}

func TestREQOBS016NativeStrataTimeoutPointsToServiceLog(t *testing.T) {
	checkNativeStrataTimeout(t, nil)
}

func checkNativeStrataTimeout(t *testing.T, replaceCapture func(string) error) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		const model = "qwen4-35b-a3b:Compact"
		p := strataProfileFixture(t, model, `{"modelRef":"qwen4-35b-a3b:Compact","bindPort":4600}`)
		launches := make(chan strataLaunch, 1)
		manager := managerWithStrataFixture(t, p, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "Compact.strata"}, false, launches)
		var journal strings.Builder
		manager.nativeLog = &journal
		ctx, cancel := context.WithTimeout(context.Background(), 46*time.Minute)
		defer cancel()
		if err := manager.Start(ctx); err != nil {
			t.Fatal(err)
		}
		launch := waitForStrataLaunch(t, ctx, launches) // Control never publishes a ready record.
		path := filepath.Join(filepath.Dir(strataArg(launch.argv, "--profile")), "engine.log")
		const sentinel = "private native failure"
		if err := os.WriteFile(path, []byte("old detail\n"+strings.Repeat("x", 4096)+"\x1b[2J"+sentinel+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if replaceCapture != nil {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := replaceCapture(path); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(45*time.Minute + time.Second)
		synctest.Wait()
		got := manager.Metrics()
		report, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if got.APIReady || !strings.Contains(got.LastError, "readiness timed out") || !strings.Contains(got.LastError, "Check the node agent service log") || strings.Contains(string(report), sentinel) {
			t.Fatalf("expected actionable native readiness timeout without private output, got %+v", got)
		}
		excerpt := journal.String()
		if replaceCapture != nil {
			if excerpt != "" {
				t.Error("reported an excerpt from an unsuitable capture path")
			}
		} else if !strings.Contains(excerpt, `\x1b[2J`+sentinel+`\n`) || strings.Contains(excerpt, "old detail") || strings.ContainsRune(excerpt, '\x1b') || len(excerpt) > 4300 {
			t.Errorf("unexpected local timeout excerpt (length %d)", len(excerpt))
		}
	})
}

func TestREQOBS017StrataDecodeSamplesFollowReadyEngine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "qwen4-35b-a3b:Compact"
		const instance = "10bf71f2392a46cc95e5f87d068a0a2e"
		profile := strataProfileFixture(t, model, `{"modelRef":"qwen4-35b-a3b:Compact","bindPort":4600}`)
		launches := make(chan strataLaunch, 1)
		manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "Compact.strata"}, false, launches)
		var sample atomic.Value
		sample.Store(`{"engine":{"model":"Compact.strata","gen":1},"live":{"state":"reading"},"hardware":{"gpu_util":80}}`)
		var ready atomic.Bool
		ready.Store(true)
		manager.client.Transport = strataProbeTransport(func(req *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			if req.URL.Path == "/metrics" {
				fmt.Fprint(w, sample.Load().(string))
			} else {
				state := "ready"
				if !ready.Load() {
					state = "starting"
				}
				strataLiveFixture{model: model, modelState: "loaded", instanceID: instance, instanceState: state,
					loaded: true, modelContext: 327680, statusContext: 327680}.serve(w, req)
			}
			return w.Result(), nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := manager.Start(ctx); err != nil {
			t.Fatal(err)
		}
		publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), 4600, model)
		check := func(want ...map[string]any) {
			t.Helper()
			data, err := json.Marshal(manager.Metrics())
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ StrataDecodeSamples []map[string]any }
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			var previous float64
			for _, row := range got.StrataDecodeSamples {
				at, ok := row["observedAt"].(float64)
				if !ok || at <= 0 || at > float64(time.Now().UnixMilli()) || (previous > 0 && at-previous < 1000) {
					t.Fatalf("bad observation time: %v after %v", at, previous)
				}
				previous = at
				delete(row, "observedAt")
			}
			if !reflect.DeepEqual(got.StrataDecodeSamples, want) {
				t.Fatalf("decode samples: got %v, want %v", got.StrataDecodeSamples, want)
			}
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if !manager.APIReady() {
			t.Fatal("profile never became ready")
		}
		check()
		sample.Store(`{"engine":{"model":"Compact.strata","gen":1},"live":{"state":"generating"},"hardware":{"gpu_util":0,"gpu_pcie_rx_mb":123.5,"disk_read_mb":-1,"raw":"private"},"requests":[{"prompt":"private"}]}`)
		time.Sleep(800 * time.Millisecond)
		synctest.Wait()
		first := map[string]any{"gpuUtilPercent": float64(0), "gpuPcieRxMiBPerSecond": 123.5}
		check(first)
		// Idle probes do not add a sample or erase the preceding observation.
		sample.Store(`{"engine":{"model":"Compact.strata","gen":1},"live":{"state":"idle"},"hardware":{"gpu_util":12}}`)
		time.Sleep(time.Second)
		synctest.Wait()
		check(first)
		sample.Store(`{"engine":{"model":"Compact.strata","gen":2},"live":{"state":"generating"},"hardware":{"gpu_util":"unknown","disk_read_mb":0}}`)
		time.Sleep(800 * time.Millisecond)
		synctest.Wait()
		check(map[string]any{"hostDiskReadMiBPerSecond": float64(0)})
		ready.Store(false)
		time.Sleep(time.Second)
		synctest.Wait()
		if manager.APIReady() {
			t.Fatal("readiness loss did not take effect")
		}
		check()
		ready.Store(true)
		sample.Store(`{"engine":{"model":"Compact.strata","gen":2},"live":{"state":"idle"}}`)
		time.Sleep(time.Second)
		synctest.Wait()
		if !manager.APIReady() {
			t.Fatal("restored profile never became ready")
		}
		check()
		sample.Store(`{"engine":{"model":"Compact.strata","gen":2},"live":{"state":"generating"},"hardware":{"gpu_util":50}}`)
		time.Sleep(16 * time.Second)
		synctest.Wait()
		recent := make([]map[string]any, 12)
		for i := range recent {
			recent[i] = map[string]any{"gpuUtilPercent": float64(50)}
		}
		check(recent...)
		sample.Store(`{"engine":{"model":"Compact.strata","gen":2},"live":{"state":"idle"}}`)
		time.Sleep(46 * time.Second)
		synctest.Wait()
		check()
	})
}

func TestREQAPI009StrataProxyVerifiesLiveAssignmentAndIdle(t *testing.T) {
	const model = "qwen4-35b-a3b:Compact"
	const status = `{"service":"strata","model":"qwen4-35b-a3b:Compact","loaded":true,"context":{"max_positions":280576},"concurrency":{"serving":4},"activity":%s}`
	var live atomic.Pointer[strataLiveFixture]
	initial := strataLiveFixture{model: model, modelState: "loaded", drafting: "off", instanceID: "10bf71f2392a46cc95e5f87d068a0a2e", modelContext: 280576, statusContext: 280576, loaded: true, batchTelemetry: `{"instance":{"id":"10bf71f2392a46cc95e5f87d068a0a2e","state":"ready"},"activity":{"last_seq":10}}`}
	live.Store(&initial)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { live.Load().serve(w, r) }))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	profile := strataProfileFixture(t, model, fmt.Sprintf(`{"modelRef":%q,"bindPort":%d,"contextWindow":280576,"parallel":4,"kv":"int8","drafting":"off","vision":"off"}`, model, port))
	profile.ContextWindow = 280576
	launches := make(chan strataLaunch, 1)
	manager := managerWithStrataFixture(t, profile, "component:strata-q4-lite/strata-q4-lite", []string{"--model", "Compact.strata", "--max-ctx", "280576"}, false, launches)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	publishStrataReadyFixture(t, waitForStrataLaunch(t, ctx, launches), port, model)
	awaitStrata(t, ctx, "native assignment not ready", manager.APIReady)
	proxy, err := ProxyHandler(manager, "upstream", &ActiveCounter{})
	if err != nil {
		t.Fatal(err)
	}
	id := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		version  int
		activity string
		want     int
	}{
		{profile.Version + 1, `{"in_flight":0}`, http.StatusConflict},
		{profile.Version, `{"in_flight":2}`, http.StatusConflict},
		{profile.Version, `{}`, http.StatusServiceUnavailable},
		{profile.Version, `{"in_flight":0}`, http.StatusNoContent},
	} {
		snapshot := initial
		snapshot.batchStatus = fmt.Sprintf(status, tc.activity)
		live.Store(&snapshot)
		r := makeBatchRequest(ctx, http.MethodPut, "/internal/long-context", id)
		r.Header.Set("x-inference-mesh-batch-profile", profile.ID)
		r.Header.Set("x-inference-mesh-batch-version", fmt.Sprint(tc.version))
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("revision=%d live activity=%s: status=%d want=%d", tc.version, tc.activity, w.Code, tc.want)
		}
		if (w.Header().Get("x-inference-mesh-batch-verified") == id) != (tc.want == http.StatusNoContent) {
			t.Fatal("admission acknowledgement did not match the live decision")
		}
	}
	proxy.ServeHTTP(httptest.NewRecorder(), makeBatchRequest(ctx, http.MethodDelete, "/internal/long-context", id))

	t.Run("a stalled telemetry response does not block a short batch", func(t *testing.T) {
		gate, entered := make(chan struct{}), make(chan struct{}, 1)
		defer close(gate)
		snapshot := initial
		snapshot.batchStatus = fmt.Sprintf(status, `{"in_flight":0}`)
		snapshot.timingGate, snapshot.timingEntered = gate, entered
		live.Store(&snapshot)
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("readiness telemetry did not reach the gate")
		}
		const path = "/internal/long-context"
		const batch = "cccccccccccccccccccccccccccccccc"
		shortCtx, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		r := makeBatchRequest(shortCtx, http.MethodPut, path, batch)
		r.Header.Set("x-inference-mesh-batch-profile", profile.ID)
		r.Header.Set("x-inference-mesh-batch-version", fmt.Sprint(profile.Version))
		r.Header.Set("x-inference-mesh-batch-timing", "1")
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent || w.Header().Get("x-inference-mesh-batch-verified") != batch {
			t.Fatalf("optional timing interfered with admission: %d", w.Code)
		}
		w = httptest.NewRecorder()
		proxy.ServeHTTP(deadlineRecorder{w}, makeBatchRequest(shortCtx, http.MethodPost, "/v1/chat/completions", batch))
		if w.Code != http.StatusNotFound { // fixture's native inference response
			t.Fatalf("short batch did not reach inference: %d", w.Code)
		}
		release := makeBatchRequest(shortCtx, http.MethodDelete, path, batch)
		release.Header.Set("x-inference-mesh-batch-timing", "1")
		w = httptest.NewRecorder()
		proxy.ServeHTTP(w, release)
		if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("unexpected result without captured timing: %d %s", w.Code, w.Body.String())
		}
		awaitStrata(t, ctx, "short batch should drain", func() bool {
			w := httptest.NewRecorder()
			proxy.ServeHTTP(w, makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", ""))
			return w.Code == http.StatusNotFound
		})
	})

	t.Run("reports only observed Strata phases for the matching live lease", func(t *testing.T) {
		const path = "/internal/long-context"
		const batch = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		request := func(method, id string, authorized bool) *httptest.ResponseRecorder {
			r := makeBatchRequest(ctx, method, path, id)
			if !authorized {
				r.Header.Del("Authorization")
			}
			r.Header.Set("x-inference-mesh-batch-profile", profile.ID)
			r.Header.Set("x-inference-mesh-batch-version", fmt.Sprint(profile.Version))
			r.Header.Set("x-inference-mesh-batch-timing", "1")
			r.Header.Set("x-inference-mesh-batch-streams", "4")
			w := httptest.NewRecorder()
			proxy.ServeHTTP(w, r)
			return w
		}
		snapshot := initial
		snapshot.batchStatus = fmt.Sprintf(status, `{"in_flight":0}`)
		snapshot.batchTelemetry = fmt.Sprintf(`{"instance":{"id":%q,"state":"ready"},"activity":{"last_seq":10}}`, initial.instanceID)
		live.Store(&snapshot)
		admitted := request(http.MethodPut, batch, true)
		if admitted.Code != http.StatusNoContent || admitted.Header().Get("x-inference-mesh-batch-timing") != "1" {
			t.Fatalf("expected timing support for admitted lease: %d", admitted.Code)
		}
		if got := request(http.MethodGet, batch, false); got.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated timing lookup: %d", got.Code)
		}
		if got := request(http.MethodGet, id, true); got.Code != http.StatusNotFound {
			t.Fatalf("wrong lease timing lookup: %d", got.Code)
		}
		chat := makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", batch)
		proxy.ServeHTTP(deadlineRecorder{httptest.NewRecorder()}, chat)
		at := float64(time.Now().UnixNano()) / 1e9
		sample := snapshot
		sample.batchTelemetry = fmt.Sprintf(`{"instance":{"id":%q,"state":"ready"},"activity":{"last_seq":13,"events":[{"seq":10,"request_id":"abcdef012345","event":"queued","at":%.6f},{"seq":11,"request_id":"1234abcd5678","event":"queued","at":%.6f},{"seq":12,"request_id":"1234abcd5678","event":"reading","at":%.6f},{"seq":13,"request_id":"1234abcd5678","event":"first_token","at":%.6f}]},"work":{"requests":[{"id":"1234abcd5678","slot":0,"prompt":"not exposed"}]}}`, initial.instanceID, at, at, at, at)
		live.Store(&sample)
		var response *httptest.ResponseRecorder
		awaitStrata(t, ctx, "native phases not captured", func() bool {
			response = request(http.MethodGet, batch, true)
			return response.Code == http.StatusOK
		})
		var payload map[string][]map[string]int
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &payload) != nil || len(payload["requests"]) != 1 {
			t.Fatalf("unexpected timing result: %d %s", response.Code, response.Body.String())
		}
		row := payload["requests"][0]
		if slot, ok := row["slot"]; !ok || slot != 0 || row["order"] != 1 || len(row) != 5 || strings.Contains(response.Body.String(), "1234abcd5678") || strings.Contains(response.Body.String(), "not exposed") {
			t.Fatalf("expected only projected phases and observed slot: %s", response.Body.String())
		}
		conflict := sample
		conflict.batchTelemetry = strings.Replace(conflict.batchTelemetry, `"slot":0,"prompt":"not exposed"}`, `"slot":0},{"id":"1234abcd5678","slot":"bad"},{"id":"1234abcd5678","slot":1}`, 1)
		live.Store(&conflict)
		awaitStrata(t, ctx, "conflicting slot should be omitted", func() bool {
			response = request(http.MethodGet, batch, true)
			var data map[string][]map[string]int
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &data) != nil || len(data["requests"]) != 1 {
				return false
			}
			row := data["requests"][0]
			_, hasSlot := row["slot"]
			_, hasFirstToken := row["firstTokenMs"]
			return !hasSlot && hasFirstToken && row["order"] == 1
		})

		proxy.ServeHTTP(deadlineRecorder{httptest.NewRecorder()}, makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", batch))
		later := float64(time.Now().UnixNano()) / 1e9
		mixed := sample
		mixed.batchTelemetry = fmt.Sprintf(`{"instance":{"id":%q,"state":"ready"},"activity":{"last_seq":17,"events":[{"seq":14,"request_id":"1234abcd5678","event":"first_token","at":%.9f},{"seq":15,"request_id":"fedcba654321","event":"queued","at":%.9f},{"seq":16,"request_id":"fedcba654321","event":"reading","at":"bad"},{"seq":17,"request_id":"fedcba654321","event":"first_token","at":%.9f}]},"work":{"requests":[{"id":"1234abcd5678","slot":"bad"},{"id":"fedcba654321","slot":2}]}}`, initial.instanceID, later, later, later)
		live.Store(&mixed)
		awaitStrata(t, ctx, "independent phase evidence should survive", func() bool {
			response = request(http.MethodGet, batch, true)
			var data map[string][]map[string]int
			return response.Code == http.StatusOK && json.Unmarshal(response.Body.Bytes(), &data) == nil && len(data["requests"]) == 2
		})

		// Finish the remaining handlers, then prove ordinary traffic is admitted
		// before taking the completed projection through release.
		for range 2 {
			proxy.ServeHTTP(deadlineRecorder{httptest.NewRecorder()}, makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", batch))
		}
		awaitStrata(t, ctx, "lease should drain normally", func() bool {
			w := httptest.NewRecorder()
			proxy.ServeHTTP(w, makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", ""))
			return w.Code == http.StatusNotFound // fixture's native inference response
		})
		if got := request(http.MethodDelete, batch, true); got.Code != http.StatusOK || got.Body.String() != response.Body.String() {
			t.Fatalf("release after ordinary drain lost timing: %d %s", got.Code, got.Body.String())
		}
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		rows := payload["requests"]
		_, hasReading := rows[0]["readingMs"]
		_, hasConflict := rows[0]["firstTokenMs"]
		_, hasSecondToken := rows[1]["firstTokenMs"]
		_, hasBadSlot := rows[0]["slot"]
		_, hasBadReading := rows[1]["readingMs"]
		if !hasReading || hasConflict || !hasSecondToken || hasBadSlot || hasBadReading || rows[1]["slot"] != 2 || rows[1]["order"] != 2 {
			t.Fatalf("independent release evidence was lost or misstated: %s", response.Body.String())
		}

		for i, malformed := range []struct{ watermark, events string }{
			{`$next`, `{"seq":null,"request_id":"aabbccddeeff","event":"queued","at":"bad"}`},
			{`"bad"`, ``},
			{`$next`, `{"seq":$next,"request_id":"aabbccddeeff","event":"queued","at":"bad"}`},
			{`$next`, `{"seq":$above,"request_id":"aabbccddeeff","event":"finished"}`},
			{`$next`, `{"seq":$next,"request_id":"aabbccddeeff","event":"finished"},{"seq":$next,"request_id":"fedcba654321","event":"finished"}`},
			{`$next`, `{"seq":$next,"request_id":"aabbccddeeff","event":null}`},
			{`$last`, `{"seq":$next,"request_id":"aabbccddeeff","event":"finished"},{"seq":$last,"request_id":"aabbccddeeff","event":"finished"}`},
			{`$next`, `{"seq":$next,"request_id":"aabbccddeeff","event":" \t"}`},
			{}, // A later lease can publish timing even if optional activity disappears.
		} {
			lease := fmt.Sprintf("%032x", i+1)
			admitted := request(http.MethodPut, lease, true)
			if admitted.Code != http.StatusNoContent || admitted.Header().Get("x-inference-mesh-batch-timing") != "1" {
				t.Fatalf("expected timing admission: %d", admitted.Code)
			}
			chat := makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", lease)
			w := httptest.NewRecorder()
			proxy.ServeHTTP(deadlineRecorder{w}, chat)
			if w.Code != http.StatusNotFound { // fixture's native inference response
				t.Fatalf("inference did not reach the runtime: %d", w.Code)
			}
			seq := 18 + i
			good := snapshot
			good.batchTelemetry = fmt.Sprintf(`{"instance":{"id":%q,"state":"ready"},"activity":{"last_seq":%d,"events":[{"seq":%d,"request_id":"aabbccddeeff","event":"queued","at":%.9f}]}}`, initial.instanceID, seq, seq, float64(time.Now().UnixNano())/1e9)
			live.Store(&good)
			awaitStrata(t, ctx, "expected initial valid timing", func() bool {
				response = request(http.MethodGet, lease, true)
				return response.Code == http.StatusOK
			})

			want := http.StatusOK
			if malformed.watermark != "" {
				sequences := strings.NewReplacer("$next", fmt.Sprint(seq+1), "$above", fmt.Sprint(seq+2), "$last", fmt.Sprint(seq+3))
				bad := snapshot
				bad.batchTelemetry = fmt.Sprintf(`{"instance":{"id":%q,"state":"ready"},"activity":{"last_seq":%s,"events":[%s]}}`, initial.instanceID, sequences.Replace(malformed.watermark), sequences.Replace(malformed.events))
				// Use the published context to synchronize readiness polls without
				// reading timing and latching invalidation in the proxy.
				bad.modelContext++
				bad.batchStatus = strings.Replace(bad.batchStatus, "280576", "280577", 1)
				live.Store(&bad)
				awaitStrata(t, ctx, "expected malformed poll to leave inference ready", func() bool {
					return manager.Metrics().StrataContextWindow == 280577 && manager.APIReady()
				})
				live.Store(&good)
				awaitStrata(t, ctx, "expected recovered poll before release", func() bool {
					return manager.Metrics().StrataContextWindow == 280576 && manager.APIReady()
				})
				want = http.StatusNoContent
			} else {
				unavailable := snapshot
				unavailable.batchTelemetry = fmt.Sprintf(`{"instance":{"id":%q,"state":"ready"}}`, initial.instanceID)
				unavailable.modelContext++
				unavailable.batchStatus = strings.Replace(unavailable.batchStatus, "280576", "280577", 1)
				live.Store(&unavailable)
				awaitStrata(t, ctx, "expected ready poll without activity before release", func() bool {
					return manager.Metrics().StrataContextWindow == 280577 && manager.APIReady()
				})
			}
			wantBody := ""
			if want == http.StatusOK {
				wantBody = response.Body.String()
			}
			if got := request(http.MethodDelete, lease, true); got.Code != want || got.Body.String() != wantBody {
				t.Fatalf("release after sample replacement: got %d %s, want %d %s", got.Code, got.Body.String(), want, wantBody)
			}
			awaitStrata(t, ctx, "ordinary traffic should resume", func() bool {
				w := httptest.NewRecorder()
				proxy.ServeHTTP(w, makeBatchRequest(ctx, http.MethodPost, "/v1/chat/completions", ""))
				return w.Code == http.StatusNotFound && manager.APIReady()
			})
		}
	})
}
