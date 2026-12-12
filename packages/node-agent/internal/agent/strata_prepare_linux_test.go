package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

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

func TestREQNODE018StrataSetupRequiresPreparedMTPRuntime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		missing bool
	}{
		{name: "accepts setup with its required MTP runtime"},
		{name: "rejects successful setup with a missing MTP runtime file", missing: true},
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
case "$1" in */setup.py) printf '%s\n' "$STRATA_TEST_DONE";; *) exit 2;; esac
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
			out, err := prepareStrataModel(ctx, profile, model, control, filepath.Join(control, "bin", "strata"), root, root, root, []string{"STRATA_TEST_DONE=" + string(done)}, nil)
			if tc.missing {
				if err == nil || len(out) != 0 {
					t.Fatalf("incomplete MTP runtime yielded a usable prepared profile: %s, err=%v", out, err)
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
