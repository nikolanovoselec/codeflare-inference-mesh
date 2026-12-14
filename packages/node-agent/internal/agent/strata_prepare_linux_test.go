package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestREQNODE018StrataUsesModelStorageOutsideSystemState(t *testing.T) {
	state := "/var/lib/inference-mesh/strata"
	root := strataProvisionRoot(state, strataServiceStorage)
	if parent := filepath.Dir(root); parent != "/srv/inference-mesh-strata" || filepath.Base(root) == "." {
		t.Fatalf("system service model root must be private storage beneath /srv/inference-mesh-strata, got %q", root)
	}
	if other := strataProvisionRoot("/var/lib/other-agent/strata", strataServiceStorage); other == root {
		t.Fatal("different agents share a model storage root")
	}
	for _, state := range []string{"/mnt/models/strata", "/var/library/strata", "/run/media/user/drive/strata"} {
		if got := strataProvisionRoot(state, strataServiceStorage); got != state {
			t.Errorf("compatible model root %q was relocated to %q", state, got)
		}
	}
}

func TestREQNODE018StrataRejectsUnsafeServiceStorage(t *testing.T) {
	parent := t.TempDir()
	private := filepath.Join(parent, "private")
	if err := ensurePrivateStrataDirectory(private); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateStrataDirectory(private); err != nil {
		t.Fatalf("cannot reuse private storage: %v", err)
	}
	alias := filepath.Join(parent, "alias")
	if err := os.Symlink(private, alias); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateStrataDirectory(alias); err == nil {
		t.Fatal("accepted a symlink as the service storage directory")
	}
	if err := os.Chmod(private, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateStrataDirectory(private); err == nil {
		t.Fatal("accepted service storage writable by other users")
	}
}

func TestREQNODE018StrataReusesVerifiedServiceArchivesAfterRelocation(t *testing.T) {
	ctx := context.Background()
	const trusted = "abc"
	pin := strataPackage{name: "control.tar.gz", size: int64(len(trusted)), sha256: fmt.Sprintf("%x", sha256.Sum256([]byte(trusted)))}
	for _, tc := range []struct{ name, legacy string }{{"offline reuse", trusted}, {"corrupt cache fallback", "bad"}} {
		t.Run(tc.name, func(t *testing.T) {
			state, root := t.TempDir(), t.TempDir()
			relative := filepath.Join("downloads", pin.sha256, pin.name)
			old, private := filepath.Join(state, relative), filepath.Join(root, relative)
			if err := os.MkdirAll(filepath.Dir(old), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(old, []byte(tc.legacy), 0o600); err != nil {
				t.Fatal(err)
			}
			download := func(context.Context, string) (io.ReadCloser, error) {
				if tc.legacy == trusted {
					return nil, fmt.Errorf("publisher unavailable")
				}
				return io.NopCloser(strings.NewReader(trusted)), nil
			}
			got, err := pin.archive(ctx, root, state, download)
			if err != nil || got != private {
				t.Fatalf("expected verified private archive: path=%q err=%v", got, err)
			}
			if got, err := os.ReadFile(old); err != nil || string(got) != tc.legacy {
				t.Fatalf("legacy archive was modified: %q, err=%v", got, err)
			}
			if err := os.WriteFile(old, []byte("new"), 0o600); err != nil {
				t.Fatal(err)
			}
			if content, err := os.ReadFile(got); err != nil || string(content) != trusted {
				t.Fatalf("consumed archive changed with legacy cache: %q, err=%v", content, err)
			}
		})
	}
}

func TestREQNODE018StrataProvisioningUsesRelocatedSetupAndLaunchPaths(t *testing.T) {
	isolated := t.TempDir()
	// Use a canonical system path as input to provisioning, but only create
	// files in the isolated service storage directory.
	state := filepath.Join("/var/lib", "inference-mesh-ci-"+filepath.Base(isolated), "strata")
	service := filepath.Join(isolated, "service")
	const modelRef = "qwen4-35b-a3b:UD-IQ4_XS"
	profile := strataProfileFixture(t, modelRef, `{"modelRef":"qwen4-35b-a3b:UD-IQ4_XS","contextWindow":327680,"drafting":"off"}`)
	model, err := validateStrataProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	const engine = "engine"
	manifest := fmt.Sprintf(`{"files":[{"path":"strata","bytes":%d,"sha256":"%x"},{"path":"strata-q4-lite","bytes":%d,"sha256":"%x"}]}`,
		len(engine), sha256.Sum256([]byte(engine)), len(engine), sha256.Sum256([]byte(engine)))
	installer := `#!/bin/sh
set -eu
[ "$1" = components ] && [ "$2" = install-file ] || exit 2
engine_dir="$STRATA_COMPONENTS_DIR/shapes/q4_lite/engine/0.0.1-linux-x86_64-cuda-cuda13"
mkdir -p "$engine_dir"
for name in strata strata-q4-lite; do
  printf '%s' engine > "$engine_dir/$name"
  chmod 700 "$engine_dir/$name"
done
printf '%s' '` + manifest + `' > "$engine_dir/engine-component.json"
`
	const setup = `#!/bin/sh
set -eu
setup_dir="${1%/*}"
shift
while [ "$#" -gt 1 ]; do
  if [ "$1" = --data-dir ]; then data="$2"; fi
  if [ "$1" = --effort ] && [ "$2" = high ]; then
    printf '%s\n' '{"event":"error","message":"The model cache is full"}'
    exit 7
  fi
  shift
done
# Never write outside the isolated execution tree, even if --data-dir regresses.
root="${setup_dir%/*}"
case "$data" in "$root"/models/*) ;; *) exit 3;; esac
# If setup runs again, fail: the prepared launch files should be reusable.
[ ! -e "$data/weights.gguf" ] || exit 4
printf '%s' fixture > "$data/weights.gguf"
printf '{}' > "$data/tokenizer.json"
config="$STRATA_INSTALL_DIR/fixture.json"
printf '{"exe":"component:strata-q4-lite","cwd":"%s","tokenizer":"%s/tokenizer.json","args":["--model","%s/weights.gguf"]}\n' "$setup_dir" "$data" "$data" > "$config"
printf '{"event":"done","exit_code":0,"run_config":"%s"}\n' "$config"
`
	archive := buildFakeMeshLLMTarGz(t, []fakeArchiveEntry{
		{name: "bin/strata", body: []byte(installer), mode: 0o700},
		{name: "python/bin/python3.12", body: []byte(setup), mode: 0o700},
		{name: "setup.py", body: []byte("fixture"), mode: 0o600},
		{name: "strata.py", body: []byte("fixture"), mode: 0o600},
	})
	controlPin := strataPackage{version: "0.0.1", name: "control.tar.gz", size: int64(len(archive)), unpacked: 1 << 20,
		sha256: fmt.Sprintf("%x", sha256.Sum256(archive))}
	enginePin := strataPackage{version: "0.0.1", name: "engine.tar.gz", size: int64(len(engine)),
		sha256: fmt.Sprintf("%x", sha256.Sum256([]byte(engine))), manifest: fmt.Sprintf("%x", sha256.Sum256([]byte(manifest)))}
	download := func(_ context.Context, url string) (io.ReadCloser, error) {
		switch filepath.Base(url) {
		case controlPin.name:
			return io.NopCloser(bytes.NewReader(archive)), nil
		case enginePin.name:
			return io.NopCloser(strings.NewReader(engine)), nil
		default:
			return nil, fmt.Errorf("unexpected package request: %s", url)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prepared, err := provisionStrataAt(ctx, state, service, uint32(os.Geteuid()), profile, model, strataBaselineRelease, controlPin, enginePin, download)
	if err != nil {
		t.Fatal(err)
	}
	controlDir := filepath.Dir(filepath.Dir(prepared.control))
	if filepath.Dir(prepared.root) != service || filepath.Dir(controlDir) != prepared.root {
		t.Fatalf("expected relocated execution root and Control, got %q and %q", prepared.root, prepared.control)
	}
	rendered, err := renderStrataProfile(profile, prepared.prepared, prepared.root)
	if err != nil {
		t.Fatal(err)
	}
	type launchPaths struct {
		Cwd, Tokenizer string
		Args           []string
	}
	var launch launchPaths
	if err := json.Unmarshal(rendered, &launch); err != nil {
		t.Fatal(err)
	}
	data := filepath.Dir(launch.Tokenizer)
	if filepath.Dir(data) != filepath.Join(prepared.root, "models") || launch.Cwd != controlDir ||
		strataFlagValue(launch.Args, "--model") != filepath.Join(data, "weights.gguf") || !strings.HasPrefix(prepared.prepared, filepath.Join(data, "setup")+"/") {
		t.Fatalf("setup and launch did not use consistent relocated paths: %s", rendered)
	}
	reused, err := provisionStrataAt(ctx, state, service, uint32(os.Geteuid()), profile, model, strataBaselineRelease, controlPin, enginePin, download)
	if err != nil {
		t.Fatalf("relocated preparation was not reusable: %v", err)
	}
	cached, err := renderStrataProfile(profile, reused.prepared, reused.root)
	if err != nil {
		t.Fatalf("reused preparation did not render a launch config: %v", err)
	}
	var cachedLaunch launchPaths
	if err := json.Unmarshal(cached, &cachedLaunch); err != nil {
		t.Fatal(err)
	}
	if reused.root != prepared.root || reused.prepared != prepared.prepared || cachedLaunch.Cwd != launch.Cwd ||
		cachedLaunch.Tokenizer != launch.Tokenizer || strataFlagValue(cachedLaunch.Args, "--model") != strataFlagValue(launch.Args, "--model") {
		t.Fatalf("reused preparation changed relocated launch paths: first=%s cached=%s", rendered, cached)
	}

	profile.Strata.Effort = "high"
	failed, err := provisionStrataAt(ctx, state, service, uint32(os.Geteuid()), profile, model, strataBaselineRelease, controlPin, enginePin, download)
	if failed.prepared != "" || err == nil || !strings.Contains(err.Error(), "Strata model setup:") || !strings.Contains(err.Error(), "The model cache is full") {
		t.Fatalf("expected provisioning failure with stage and cause, got prepared=%q err=%v", failed.prepared, err)
	}
}

func strataPreparedMTPFixture(t *testing.T) (ModelProfile, string, string, string) {
	t.Helper()
	const model = "qwen4-35b-a3b:UD-Q4_K_XL"
	profile := strataProfileFixture(t, model, `{"modelRef":"qwen4-35b-a3b:UD-Q4_K_XL","drafting":"mtp","vision":"off"}`)
	root := t.TempDir()
	cwd := filepath.Join(root, "run")
	tokenizer := filepath.Join(cwd, "tokenizer")
	mtp := filepath.Join(cwd, "mtp-rt")
	shard := filepath.Join(cwd, "shard1.gguf")
	dense := filepath.Join(mtp, "dense.bin")
	for _, dir := range []string{tokenizer, mtp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(tokenizer, "tokenizer.json"): `{}`,
		shard:                                    "GOOD",
		filepath.Join(cwd, "shard2.gguf"):         "weights",
		dense:                                    "GOOD",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prepared := filepath.Join(root, "setup-run.json")
	if err := writeStrataFixtureJSON(prepared, map[string]any{
		"exe":       "component:strata-q4-lite",
		"arch":      "qwen4exp_q4_lite",
		"cwd":       cwd,
		"tokenizer": tokenizer,
		"qwen4_mtp": mtp,
		"args":      []string{"--native", "shard1.gguf", "--native-dense-gguf", "shard1.gguf", "--ple-gguf", "shard2.gguf"},
	}); err != nil {
		t.Fatal(err)
	}
	return profile, prepared, dense, shard
}

func TestREQNODE018StrataPreparedCacheRejectsMissingAndSameSizeChangedArtifacts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		shard  bool
		remove bool
	}{
		{name: "rejects a missing generated MTP runtime file", remove: true},
		{name: "rejects same-size changed MTP runtime bytes"},
		{name: "rejects same-size changed relative shard bytes", shard: true},
	} {
		t.Run("REQ-NODE-018: "+tc.name, func(t *testing.T) {
			profile, prepared, dense, shard := strataPreparedMTPFixture(t)
			root := filepath.Dir(prepared)
			ctx := context.Background()
			rendered, err := renderStrataProfile(profile, prepared, root)
			if err != nil {
				t.Fatal(err)
			}
			verification, err := snapshotStrataPreparation(ctx, rendered, root)
			if err != nil {
				t.Fatal(err)
			}
			stamp, err := json.Marshal(verification)
			if err != nil {
				t.Fatal(err)
			}
			if err := writeStrataPrivateFile(prepared+".verified", stamp); err != nil {
				t.Fatal(err)
			}
			if usable, err := reuseStrataPreparation(ctx, profile, prepared, root, root); err != nil || !usable {
				t.Fatalf("unchanged preparation is not reusable: %v", err)
			}
			changed := dense
			if tc.shard {
				changed = shard
			}
			if tc.remove {
				err = os.Remove(changed)
			} else {
				err = os.WriteFile(changed, []byte("EVIL"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if stale, err := staleStrataPreparedFiles(ctx, root, verification.Files); err != nil || !slices.Equal(stale, []string{changed}) {
				t.Fatalf("invalidated paths = %q, err=%v; want %q", stale, err, changed)
			}
			if usable, err := reuseStrataPreparation(ctx, profile, prepared, root, root); err != nil || usable {
				t.Fatalf("damaged preparation counted as usable: usable=%t err=%v", usable, err)
			}
			if _, err := os.Stat(changed); !os.IsNotExist(err) {
				t.Fatalf("damaged input not cleared for preparation: %v", err)
			}
			if err := os.WriteFile(changed, []byte("GOOD"), 0o600); err != nil {
				t.Fatal(err)
			}
			if usable, err := reuseStrataPreparation(ctx, profile, prepared, root, root); err != nil || !usable {
				t.Fatalf("regenerated preparation is not reusable: %v", err)
			}
		})
	}
}

func TestREQNODE018StrataPreparedCacheRejectsChangedInputBindings(t *testing.T) {
	for _, tc := range []struct {
		name     string
		retarget bool
	}{
		{name: "rejects a retargeted relative engine input with identical bytes", retarget: true},
		{name: "rejects a vanished directory member even when its target survives"},
	} {
		t.Run("REQ-NODE-018: "+tc.name, func(t *testing.T) {
			profile, prepared, dense, shard := strataPreparedMTPFixture(t)
			root := filepath.Dir(prepared)
			cwd := filepath.Dir(shard)
			original := filepath.Join(cwd, "original-artifact")
			const data = "unchanged artifact bytes"
			if err := os.WriteFile(original, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			artifacts := []string{original}
			replacement := filepath.Join(cwd, "replacement-artifact")
			link := filepath.Join(filepath.Dir(dense), "manifest.json")
			if tc.retarget {
				if err := os.WriteFile(replacement, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
				artifacts = append(artifacts, replacement)
				// The config already refers to shard1.gguf relative to the engine cwd.
				link = shard
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			}
			target, err := filepath.Rel(filepath.Dir(link), original)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}

			ctx := context.Background()
			rendered, err := renderStrataProfile(profile, prepared, root)
			if err != nil {
				t.Fatal(err)
			}
			stamp, err := snapshotStrataPreparation(ctx, rendered, root)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(stamp)
			if err != nil {
				t.Fatal(err)
			}
			if err := writeStrataPrivateFile(prepared+".verified", encoded); err != nil {
				t.Fatal(err)
			}
			if usable, err := reuseStrataPreparation(ctx, profile, prepared, root, root); err != nil || !usable {
				t.Fatalf("unchanged preparation is not reusable: usable=%t err=%v", usable, err)
			}

			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if tc.retarget {
				if err := os.Symlink(filepath.Base(replacement), link); err != nil {
					t.Fatal(err)
				}
			}
			if usable, err := reuseStrataPreparation(ctx, profile, prepared, root, root); err != nil || usable {
				t.Fatalf("changed binding must cause a cache miss: usable=%t err=%v", usable, err)
			}
			for _, artifact := range artifacts {
				if got, err := os.ReadFile(artifact); err != nil || string(got) != data {
					t.Errorf("cache miss damaged intact artifact %s: contents=%q err=%v", artifact, got, err)
				}
			}
		})
	}
}

func TestREQNODE018StrataSetupFailureReportsActionableDetail(t *testing.T) {
	const ref = "qwen4-35b-a3b:UD-IQ4_XS"
	profile := strataProfileFixture(t, ref, `{"modelRef":"qwen4-35b-a3b:UD-IQ4_XS"}`)
	model, err := validateStrataProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	python := filepath.Join(root, "python", "bin", "python3.12")
	if err := os.MkdirAll(filepath.Dir(python), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, output, cause, guidance string }{
		{"structured setup failure", `printf '%s\n' '{"event":"error","message":"The model cache is full"}'`, "exit status 7", "The model cache is full"},
		{"no structured error", `printf '%s\n' 'local-only setup output' >&2`, "exit status 7", "Check the node agent service log"},
		{"zero exit with structured error", `printf '%s\n' '{"event":"error","message":"The model cache is full"}'; exit 0`, "did not return a completion record", "The model cache is full"},
		{"zero exit without completion", `printf '%s\n' 'local-only setup output' >&2; exit 0`, "did not return a completion record", "Check the node agent service log"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(python, []byte("#!/bin/sh\n"+tc.output+"\nexit 7\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			out, err := prepareStrataModel(ctx, profile, model, root, filepath.Join(root, "strata"), root, root, root, nil, nil)
			if len(out) != 0 || err == nil || !strings.Contains(err.Error(), tc.cause) ||
				!strings.Contains(err.Error(), tc.guidance) || strings.Contains(err.Error(), "local-only setup output") {
				t.Fatalf("expected setup failure guidance without raw stderr; config=%q err=%v", out, err)
			}
		})
	}
}

func TestREQNODE018StrataDraftFetchFailurePointsToServiceLog(t *testing.T) {
	const ref = "qwen4-35b-a3b:Compact"
	profile := strataProfileFixture(t, ref, `{"modelRef":"qwen4-35b-a3b:Compact","drafting":"dflash2"}`)
	model, err := validateStrataProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	python := filepath.Join(root, "python", "bin", "python3.12")
	if err := os.MkdirAll(filepath.Dir(python), 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(root, "setup.json")
	if err := os.WriteFile(config, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	done, err := json.Marshal(map[string]any{"event": "done", "exit_code": 0, "run_config": config})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(python, []byte("#!/bin/sh\nprintf '%s\\n' \"$STRATA_TEST_DONE\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(root, "strata")
	for _, tc := range []struct{ name, script, cause string }{
		{"nonzero exit", `exit 7`, "exit status 7"},
		{"malformed result", `printf '%s' '{'`, "unexpected end of JSON input"},
		{"missing pack", `printf '%s' '{"ok":true}'`, "did not yield its verified pack"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := "#!/bin/sh\nprintf '%s\\n' 'local-only draft output' >&2\n" + tc.script + "\n"
			if err := os.WriteFile(control, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			out, err := prepareStrataModel(ctx, profile, model, root, control, root, root, root, []string{"STRATA_TEST_DONE=" + string(done)}, nil)
			if len(out) != 0 || err == nil || !strings.Contains(err.Error(), "Strata DFlash2") || !strings.Contains(err.Error(), tc.cause) ||
				!strings.Contains(err.Error(), "Check the node agent service log") || strings.Contains(err.Error(), "local-only draft output") {
				t.Fatalf("expected draft fetch failure guidance without raw stderr; config=%q err=%v", out, err)
			}
		})
	}
}

func TestREQNODE018StrataSetupRequiresPreparedMTPRuntime(t *testing.T) {
	for _, tc := range []struct {
		name, cause, converterOutput string
		missing, convert             bool
	}{
		{name: "accepts setup with its required MTP runtime"},
		{name: "rejects successful setup with a missing MTP runtime file", missing: true, cause: "prepared Strata MTP is missing dense.bin"},
		{name: "points to the journal when the MTP converter exits zero without its output", convert: true, cause: "Strata MTP companion did not produce its runtime"},
		{name: "points to the journal when the converter writes an empty payload", convert: true, converterOutput: "empty", cause: "prepared Strata MTP payload is not a nonempty file"},
	} {
		t.Run("REQ-NODE-018: "+tc.name, func(t *testing.T) {
			profile, prepared, dense, _ := strataPreparedMTPFixture(t)
			root := filepath.Dir(prepared)
			model, err := validateStrataProfile(profile)
			if err != nil {
				t.Fatal(err)
			}
			if tc.missing {
				if err := os.Remove(dense); err != nil {
					t.Fatal(err)
				}
			}

			// Run the real setup protocol and validation with a controlled stand-in
			// for the publisher executable. No CUDA, package download or Hub needed.
			control := filepath.Join(root, "control")
			python := filepath.Join(control, "python", "bin", "python3.12")
			if err := os.MkdirAll(filepath.Dir(python), 0o700); err != nil {
				t.Fatal(err)
			}
			const setup = `#!/bin/sh
case "$1" in
  */setup.py) shift;;
  */tools/mtp_rt.py)
    printf '%s\n' 'local-only converter output' >&2
    if [ "$STRATA_TEST_CONVERTER_OUTPUT" = empty ]; then
      [ "$4" = --out ] && mkdir -p "$5" && : > "$5/dense.bin" || exit 4
    fi
    exit 0;;
  *) exit 2;;
esac
while [ "$#" -gt 1 ]; do
  if [ "$1" = --data-dir ] && [ "$2" = "$STRATA_TEST_DATA" ]; then
    printf '%s\n' 'local-only setup output' >&2
    printf '%s\n' "$STRATA_TEST_DONE"
    exit 0
  fi
  shift
done
exit 3
`
			if err := os.WriteFile(python, []byte(setup), 0o700); err != nil {
				t.Fatal(err)
			}
			done, err := json.Marshal(map[string]any{"event": "done", "exit_code": 0, "run_config": prepared})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			data := filepath.Dir(filepath.Dir(dense))
			var files map[string]string
			if tc.convert {
				files = map[string]string{"mtpFile": filepath.Join(root, "mtp.gguf")}
			}
			out, err := prepareStrataModel(ctx, profile, model, control, filepath.Join(control, "bin", "strata"), root, data, root,
				[]string{"STRATA_TEST_DONE=" + string(done), "STRATA_TEST_DATA=" + data, "STRATA_TEST_CONVERTER_OUTPUT=" + tc.converterOutput}, files)
			if tc.cause != "" {
				logHint := "Check the node agent service log for setup output"
				if tc.convert {
					logHint = "Check the node agent service log for MTP converter output"
				}
				if len(out) != 0 || err == nil || !strings.Contains(err.Error(), tc.cause) ||
					!strings.Contains(err.Error(), logHint) || strings.Contains(err.Error(), "local-only") {
					t.Fatalf("expected unusable MTP result to retain its cause and journal guidance without raw output: %s, err=%v", out, err)
				}
				if tc.converterOutput == "" && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing output lost the underlying file error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var config map[string]any
			if err := json.Unmarshal(out, &config); err != nil {
				t.Fatal(err)
			}
			if config["qwen4_mtp"] != filepath.Dir(dense) {
				t.Fatalf("prepared profile did not preserve the selected runtime: %s", out)
			}
		})
	}
}

func TestREQNODE018StrataRetainsStandaloneNativeSetupAcrossControlVersions(t *testing.T) {
	for _, tc := range []struct {
		name, selection, ref, settings, exe string
		wantFlags                          map[string]string
		wantError                          string
	}{
		{
			name: "0.1.78 native standalone", selection: "standalone", ref: "qwen4-35b-a3b:Compact",
			settings: `"parallel":4,"contextWindow":280576,"kv":"int8","drafting":"mtp","vision":"cpu","prefill":1024,"vramReserveMib":3072`,
			exe:      "component:strata-q4-lite/strata-q4-lite",
			wantFlags: map[string]string{"--max-ctx": "280576", "--parallel": "4", "--kv": "int8", "--vision-device": "cpu", "--chunk": "1024", "--vram-reserve": "3072"},
		},
		{
			name: "0.1.79 fresh four-slot setup with drafting off", selection: "auto", ref: "qwen4-35b-a3b:Compact",
			settings: `"parallel":4,"contextWindow":280576,"kv":"int8","drafting":"off","vision":"cpu","prefill":1024,"vramReserveMib":2048`,
			exe:      "component:strata-q4-lite/strata-q4-lite",
			wantFlags: map[string]string{"--max-ctx": "280576", "--parallel": "4", "--kv": "int8", "--vision-device": "cpu", "--chunk": "1024", "--vram-reserve": "2048"},
		},
		{
			name: "rejects converted native plan if Control ignores route selection", selection: "main", ref: "qwen4-35b-a3b:Compact",
			settings: `"parallel":4,"drafting":"mtp","vision":"cpu"`, wantError: "unexpected engine component",
		},
		{
			name: "leaves GGUF on the main engine", selection: "gguf", ref: "qwen4-35b-a3b:UD-IQ4_XS",
			settings: `"parallel":1,"contextWindow":280576,"drafting":"off","vision":"off","pleIO":"ram","prefill":1024,"vramReserveMib":3072`,
			exe:      "component:strata-q4-lite",
			wantFlags: map[string]string{"--max-context": "280576", "--prefill": "1024", "--vram-reserve-mib": "3072", "--ple-io": "ram"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := strataProfileFixture(t, tc.ref, fmt.Sprintf(`{"modelRef":%q,%s}`, tc.ref, tc.settings))
			model, err := validateStrataProfile(profile)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			python := filepath.Join(root, "python", "bin", "python3.12")
			if err := os.MkdirAll(filepath.Dir(python), 0o700); err != nil {
				t.Fatal(err)
			}
			// Control 0.1.79 receives --parallel but does not pass it to its main-route selector.
			const setup = `#!/bin/sh
set -eu
route="$TEST_SELECTION"
if [ "$route" = auto ]; then
  slots=1
  while [ "$#" -gt 1 ]; do
    if [ "$1" = --parallel ]; then slots="$2"; break; fi
    shift
  done
  [ "$slots" = 4 ]
  if [ "${STRATA_QWEN4_ON_MAIN:-}" = 0 ]; then route=standalone; else route=main; fi
fi
if [ "$route" = gguf ]; then [ -z "${STRATA_QWEN4_ON_MAIN:-}" ]; fi
printf '%s\n' "{\"event\":\"done\",\"exit_code\":0,\"run_config\":\"$TEST_ROOT/$route.json\"}"
`
			if err := os.WriteFile(python, []byte(setup), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, asset := range []string{"tokenizer.json", "Compact.strata", "vision.strata", "MTP.strata", "Compact.gguf", "ple.gguf"} {
				if err := os.WriteFile(filepath.Join(root, asset), []byte("fixture"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			pack := filepath.Join(root, "pack")
			if err := os.Mkdir(pack, 0o700); err != nil {
				t.Fatal(err)
			}
			for route, spec := range map[string]struct {
				exe  string
				args []string
			}{
				"standalone": {"component:strata-q4-lite/strata-q4-lite", []string{"--model", filepath.Join(root, "Compact.strata"), "--ple-gguf", filepath.Join(root, "ple.gguf"), "--vision", filepath.Join(root, "vision.strata"), "--mtp", filepath.Join(root, "MTP.strata"), "--max-ctx", "262144"}},
				"main":       {"component:strata-q4-lite", []string{"--pack", pack, "--native", filepath.Join(root, "Compact.gguf"), "--native-dense-gguf", filepath.Join(root, "Compact.gguf"), "--ple-gguf", filepath.Join(root, "ple.gguf"), "--ple-io", "ram", "--expert-cache", "auto", "--kv-grow", "--prefill", "1024", "--max-context", "262144"}},
				"gguf":       {"component:strata-q4-lite", []string{"--native", filepath.Join(root, "Compact.gguf"), "--ple-gguf", filepath.Join(root, "ple.gguf"), "--max-context", "262144"}},
			} {
				cfg := map[string]any{"exe": spec.exe, "cwd": root, "tokenizer": filepath.Join(root, "tokenizer.json"), "args": spec.args, "arch": "qwen4exp_q4_lite"}
				if err := writeStrataFixtureJSON(filepath.Join(root, route+".json"), cfg); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			prepared, err := prepareStrataModel(ctx, profile, model, root, filepath.Join(root, "strata"), root, root, root,
				[]string{"TEST_ROOT=" + root, "TEST_SELECTION=" + tc.selection}, nil)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("expected the unsupported launch to be rejected, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var config map[string]any
			if err := json.Unmarshal(prepared, &config); err != nil {
				t.Fatal(err)
			}
			rendered, err := renderStrataConfig(profile, config, root)
			if err != nil {
				t.Fatal(err)
			}
			var launch strataPreparedFixture
			if err := json.Unmarshal(rendered, &launch); err != nil {
				t.Fatal(err)
			}
			if launch.Exe != tc.exe {
				t.Fatalf("launch selected %q, want %q", launch.Exe, tc.exe)
			}
			for flag, expected := range tc.wantFlags {
				if got := strataFlagValue(launch.Args, flag); got != expected {
					t.Errorf("%s = %q, want %q", flag, got, expected)
				}
			}
			if tc.selection != "gguf" {
				hasMTP := strataFlagValue(launch.Args, "--mtp") != ""
				if launch.Drafting != profile.Strata.Drafting || hasMTP != (profile.Strata.Drafting == "mtp") || strataFlagValue(launch.Args, "--vision") == "" || slices.Contains(launch.Args, "--pack") || slices.Contains(launch.Args, "--max-context") {
					t.Fatalf("launch did not honor native drafting and vision settings: %s", rendered)
				}
			} else if slices.Contains(launch.Args, "--parallel") || slices.Contains(launch.Args, "--max-ctx") {
				t.Fatalf("GGUF launch includes standalone engine flags: %s", rendered)
			}
		})
	}
}
