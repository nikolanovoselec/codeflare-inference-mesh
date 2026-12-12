package agent

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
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
	if err := os.WriteFile(filepath.Join(bin, "nvidia-smi"), []byte("#!/bin/sh\nprintf '580.65.06, 8.6\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	feed, signature := readStrata028PublisherFeed(t)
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
				t.Errorf("manager reported unverified release %q", status)
			}
		})
	}
}

func observeStrataProvisioningFailure(t *testing.T, tag string, transport http.RoundTripper) string {
	t.Helper()

	const model = "qwen4-35b-a3b:Balanced"
	profile := ModelProfile{ID: "strata-profile", Version: 3, UpstreamModel: model, Runtime: "strata", Active: true,
		SourceMode: "strata-native", Strata: &StrataSettings{ModelRef: model}}
	manager := NewStrataManagerForRelease(profile, t.TempDir(), tag)
	manager.provision = func(ctx context.Context, dir string, profile ModelProfile) (strataProvision, error) {
		return provisionStrata(ctx, dir, profile, manager.release, func(ctx context.Context, url string) (io.ReadCloser, error) {
			return fetchStrataWithTransport(ctx, url, transport)
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := manager.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer stopCancel()
		if err := manager.Stop(stopCtx); err != nil {
			t.Errorf("stop Strata fixture: %v", err)
		}
	})
	for manager.LastError() == "" {
		select {
		case <-ctx.Done():
			t.Fatal("fixture did not surface a provisioning error")
		case <-time.After(10 * time.Millisecond):
		}
	}
	metrics := manager.Metrics()
	if manager.TargetURL() != "" || metrics.APIReady {
		t.Error("failed provisioning exposed an inference target")
	}
	if metrics.RuntimeState != "dependency-missing" {
		t.Errorf("release install failure was not visible as a dependency error: %q", metrics.RuntimeState)
	}
	return metrics.StrataReleaseVersion
}

type strataVersionTransport func(*http.Request) (*http.Response, error)

func (f strataVersionTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
