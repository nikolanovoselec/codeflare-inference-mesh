package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nikolanovoselec/codeflare-inference-mesh/packages/node-agent/internal/agent"
)

func TestREQNODE018StrataProvisioningChoosesOnlyVerifiedReleaseArchives(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("fixture represents a Linux x86-64 CUDA13 host")
	}
	const publisher = "https://github.com/Niko1221/Strata/releases/download/"
	const feedName = "strata-feed.json"
	const signatureName = "strata-feed.json.sig"
	const control028 = "strata-control-0.1.76-linux-x86_64.tar.gz"
	const control029 = "strata-control-0.1.78-linux-x86_64.tar.gz"
	const engine028 = "strata-q4-lite-0.1.76-linux-x86_64-cuda-cuda13.tar.gz"
	const engine029 = "strata-q4-lite-0.1.77-linux-x86_64-cuda-cuda13.tar.gz"
	bin := t.TempDir()
	writeLegacyLaunchFixture(t, filepath.Join(bin, "nvidia-smi"), "#!/bin/sh\nprintf '580.65.06, 8.6\\n'\n")
	t.Setenv("PATH", bin)

	fixtureDir := filepath.Join("..", "..", "..", "router-worker", "src", "test-fixtures", "strata-v0.2.28")
	feed, err := os.ReadFile(filepath.Join(fixtureDir, feedName))
	if err != nil {
		t.Fatal(err)
	}
	signature, err := os.ReadFile(filepath.Join(fixtureDir, signatureName))
	if err != nil {
		t.Fatal(err)
	}
	// Whitespace is legal JSON, but the original signature does not cover it.
	tampered := append(bytes.Clone(feed), '\n')
	for _, tc := range []struct {
		name, tag       string
		control, engine string
		feed            []byte
	}{
		{name: "legacy omission uses built-in pin", control: control029, engine: engine029},
		{name: "authenticated explicit release", tag: "v0.2.28", control: control028, engine: engine028, feed: feed},
		{name: "tampered feed", tag: "v0.2.28", feed: tampered},
		{name: "wrong release despite valid signature", tag: "v0.2.27", feed: feed},
		{name: "unknown explicit release", tag: "v0.2.999999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := tc.tag
			if release == "" {
				release = "v0.2.29"
			}
			base := publisher + release + "/"
			var requested []string
			var mu sync.Mutex
			status := observeStrataProvisioningFailure(t, tc.tag, strataVersionTransport(func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				requested = append(requested, req.URL.String())
				mu.Unlock()
				var body []byte
				switch req.URL.String() {
				case base + feedName:
					body = tc.feed
				case base + signatureName:
					if tc.feed != nil {
						body = signature
					}
				}
				// Never forward a request to the network. Even for a valid feed,
				// stop at the archive boundary rather than transferring a package.
				code := http.StatusNotFound
				if body != nil {
					code = http.StatusOK
				}
				return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
			}))
			mu.Lock()
			requests := slices.Clone(requested)
			mu.Unlock()
			if tc.control != "" && !slices.Contains(requests, base+tc.control) {
				t.Errorf("provisioning did not reach the selected Control archive %s: %v", base+tc.control, requests)
			}
			if tc.tag != "" && !slices.Contains(requests, base+feedName) {
				t.Errorf("explicit selection did not fetch its fixed publisher feed: %v", requests)
			}
			for _, got := range requests {
				allowed := tc.control != "" && (got == base+tc.control || got == base+tc.engine)
				allowed = allowed || tc.tag != "" && (got == base+feedName || got == base+signatureName)
				if !allowed {
					t.Errorf("unexpected package download or fallback: %s", got)
				}
			}
			if tc.control == "" && status != "" {
				t.Errorf("dashboard reported unverified release %q", status)
			}
		})
	}
}

func observeStrataProvisioningFailure(t *testing.T, tag string, transport http.RoundTripper) string {
	t.Helper()

	oldTransport := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = oldTransport })

	profile := strataVersionProfile()
	profile.SourceMode = "strata-native"
	profile.Strata = &agent.StrataSettings{ModelRef: profile.UpstreamModel}
	cfg := agent.Config{DataDir: t.TempDir(), Profiles: []agent.ModelProfile{profile}, ActiveProfileIDs: []string{profile.ID}, RuntimeVersions: strataReleaseHeartbeat(t, tag).DesiredRuntimeVersions}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	manager, _, err := startRuntimeForProfile(ctx, cfg, profile, nil)
	if manager != nil {
		t.Cleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer stopCancel()
			if stopErr := manager.Stop(stopCtx); stopErr != nil {
				t.Errorf("stop Strata fixture: %v", stopErr)
			}
		})
		for manager.LastError() == "" {
			select {
			case <-ctx.Done():
				t.Fatal("fixture did not surface a provisioning error")
			case <-time.After(10 * time.Millisecond):
			}
		}
	} else if err == nil {
		t.Fatal("fixture produced neither a manager nor a provisioning error")
	}

	counter := &agent.ActiveCounter{}
	loop := newLoopForTest(t, cfg, counter, manager, nil, nil)
	loop.loadState.SetStarting(profile)
	if manager != nil {
		if manager.TargetURL() != "" || manager.APIReady() {
			t.Error("failed provisioning exposed an inference target")
		}
		if state := manager.State(); state != "dependency-missing" {
			t.Errorf("release install failure was not visible as a dependency error: %q", state)
		}
	}
	body, err := json.Marshal(loop.dashboardStatus("test"))
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		Metrics struct {
			ReleaseVersion string `json:"strataReleaseVersion"`
			APIReady       bool   `json:"apiReady"`
		} `json:"metrics"`
	}
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatal(err)
	}
	if status.Metrics.APIReady {
		t.Error("dashboard reported readiness after failed provisioning")
	}
	return status.Metrics.ReleaseVersion
}

type strataVersionTransport func(*http.Request) (*http.Response, error)

func (f strataVersionTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
