package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nikolanovoselec/codeflare-inference-mesh/packages/node-agent/internal/agent"
)

func TestREQRUN027OutgoingStrataCannotLaunchLegacyAfterWithdrawalDuringProvisioning(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		owned      bool
		reinstate  bool
	}{
		{name: "meshllm", kind: "meshllm"},
		{name: "llamacpp", kind: "llamacpp"},
		{name: "vllm", kind: "vllm"},
		{name: "meshllm-reinstated", kind: "meshllm", reinstate: true},
		{name: "meshllm-owned", kind: "meshllm", owned: true},
		{name: "llamacpp-owned", kind: "llamacpp", owned: true},
		{name: "vllm-owned", kind: "vllm", owned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy := agent.ModelProfile{ID: "legacy-profile", Version: 1, Runtime: tc.kind, Active: true}
			cfg := agent.Config{DataDir: t.TempDir(), Profiles: []agent.ModelProfile{legacy}, ActiveProfileIDs: []string{legacy.ID}}
			binDir := t.TempDir()
			t.Setenv("PATH", binDir)
			preparation := filepath.Join(binDir, "finish-version-probe")
			launched := filepath.Join(binDir, "runtime-launched")
			var binary, version string
			switch tc.kind {
			case "meshllm":
				version = agent.MeshLLMPinnedVersion
				cfg.RuntimeVersions.MeshLLM = version
				cfg.MeshLLMFlavor = "cpu"
				binary = filepath.Join(binDir, "mesh-llm")
			case "llamacpp":
				version = agent.LlamaCppDefaultVersion
				cfg.RuntimeVersions.LlamaCpp = version
				binary = filepath.Join(binDir, "llama-server")
			case "vllm":
				// Use a cached venv and the installer's real completion-marker read;
				// the CUDA preflight only needs nvidia-smi on PATH.
				writeLegacyLaunchFixture(t, filepath.Join(binDir, "nvidia-smi"), "#!/bin/sh\nexit 0\n")
				version = agent.VllmPinnedVersion
				cfg.RuntimeVersions.Vllm = version
				venv := filepath.Join(cfg.DataDir, "runtimes", "vllm", version)
				preparation = filepath.Join(venv, ".install-complete")
				binary = filepath.Join(venv, "venv", "bin", "vllm")
			}
			t.Setenv("TEST_LEGACY_PREPARATION", preparation)
			t.Setenv("TEST_LEGACY_LAUNCHED", launched)
			writeLegacyLaunchFixture(t, binary, `#!/bin/sh
if [ "$1" = --version ]; then
	exec /bin/cat "$TEST_LEGACY_PREPARATION"
fi
printf 'launched\n' > "$TEST_LEGACY_LAUNCHED"
exec /bin/sleep 30
`)
			if err := syscall.Mkfifo(preparation, 0o600); err != nil {
				t.Fatal(err)
			}
			marker := preparation + ".ready"
			if err := os.WriteFile(marker, []byte(version+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			counter := &agent.ActiveCounter{}
			outgoing := &strataWithdrawalRuntime{RuntimeManager: newFakeMeshRuntime(counter), counter: counter, drained: make(chan int, 1)}
			loop := newLoopForTest(t, cfg, counter, outgoing, nil, nil)
			loop.loadState.SetStarting(legacy)
			loop.restartPending = true
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			finished := make(chan struct{})
			var replacement agent.RuntimeManager
			var provisioningError string
			var startErr, launchObservationErr error
			defer func() {
				cancel()
				stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer stopCancel()
				select {
				case <-finished:
					// If the regression did launch a child, don't leave it behind
					// even if unpublished-result cleanup regresses too. The
					// owned controls also leave a child to stop.
					if replacement != nil {
						_ = replacement.Stop(stopCtx)
					}
				case <-stopCtx.Done():
					t.Error("legacy switch did not finish during fixture cleanup")
				}
			}()
			var writer *os.File
			release := sync.OnceValue(func() error {
				if writer == nil {
					// Setup timed out before the rendezvous. Open both ends so
					// cleanup can wake a late reader without blocking itself.
					var err error
					writer, err = os.OpenFile(preparation, os.O_RDWR|syscall.O_NONBLOCK, 0)
					if err != nil {
						return err
					}
				}
				// A waiting reader keeps its FIFO descriptor; later opens
				// (including through the current vLLM venv) see a regular file.
				renameErr := os.Rename(marker, preparation)
				_, writeErr := fmt.Fprintln(writer, version)
				return errors.Join(renameErr, writeErr, writer.Close())
			})
			defer release() // Release the reader before the fixture waits for finished.
			go func() {
				defer close(finished)
				loop.finishProfileRestartWithStarter(ctx, cfg, 0, "starting", 0, func(ctx context.Context, cfg agent.Config, profile agent.ModelProfile, bootstrap *agent.MeshBootstrap) (agent.RuntimeManager, string, error) {
					started, installError, err := startRuntimeForProfile(ctx, cfg, profile, bootstrap)
					replacement, provisioningError, startErr = started, installError, err
					if started != nil && installError == "" && err == nil {
						// If Start really spawned a child, let it record the launch
						// before the reconciler can clean it up as unpublished.
						markerCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
						defer cancel()
						for {
							_, statErr := os.Stat(launched)
							if statErr == nil {
								break
							}
							if !errors.Is(statErr, os.ErrNotExist) || markerCtx.Err() != nil {
								launchObservationErr = fmt.Errorf("successful legacy Start did not record its launch: %w", statErr)
								break
							}
							time.Sleep(10 * time.Millisecond)
						}
					}
					return started, installError, err
				})
			}()

			// Opening the FIFO writer only succeeds once real provisioning has
			// opened the read end. Withdraw during this pause, except in controls
			// that keep the same assignment through the same launch path.
			writer = waitForLegacyProvisioning(t, ctx, preparation, finished)
			if !tc.owned {
				updated := make(chan struct{})
				var sawWithdrawal bool
				go func() {
					defer close(updated)
					loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{}})
					_, selected := agent.SelectedProfile(loop.currentConfig())
					sawWithdrawal = !selected
					if tc.reinstate {
						loop.handleResponse(ctx, agent.HeartbeatResponse{DesiredProfiles: []agent.ModelProfile{legacy}})
					}
				}()
				select {
				case <-updated:
				case <-ctx.Done():
					t.Fatal("assignment updates could not complete while legacy provisioning was blocked")
				}
				if !sawWithdrawal {
					t.Fatal("explicit empty heartbeat did not withdraw the pending switch")
				}
				if tc.reinstate {
					if profile, ok := agent.SelectedProfile(loop.currentConfig()); !ok || profile.ID != legacy.ID {
						t.Fatal("router did not reinstate the original legacy profile")
					}
				}
			}
			if err := release(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-finished:
			case <-ctx.Done():
				t.Fatal("legacy starter did not settle after provisioning returned")
			}
			if provisioningError != "" {
				t.Errorf("provisioning failed instead of reaching the launch boundary: %s", provisioningError)
			}
			if launchObservationErr != nil {
				t.Error(launchObservationErr)
			}
			if tc.owned {
				if _, err := os.Stat(launched); err != nil {
					t.Errorf("owned %s replacement did not launch: %v (start error: %v)", tc.kind, err, startErr)
				}
				if manager, installError := loop.managerSnapshot(); manager == nil || manager.Runtime() != tc.kind || installError != "" {
					t.Errorf("owned switch did not publish %s: manager %T, install error %q", tc.kind, manager, installError)
				}
				return
			}
			if _, err := os.Stat(launched); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("legacy process launched after withdrawal (launch marker stat: %v)", err)
			}
			if manager, installError := loop.managerSnapshot(); manager != outgoing || installError != "" {
				t.Errorf("withdrawn switch published manager %T or install error %q", manager, installError)
			}
		})
	}
}

func writeLegacyLaunchFixture(t *testing.T, path, script string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func waitForLegacyProvisioning(t *testing.T, ctx context.Context, path string, finished <-chan struct{}) *os.File {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		writer, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			return writer
		}
		if !errors.Is(err, syscall.ENXIO) {
			t.Fatal(err)
		}
		select {
		case <-finished:
			t.Fatal("legacy switch finished without reaching the provisioning checkpoint")
		case <-ctx.Done():
			t.Fatal("legacy switch did not reach the provisioning checkpoint")
		case <-tick.C:
		}
	}
}
