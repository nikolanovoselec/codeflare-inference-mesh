package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Both suites use the publisher assets (847042464 and 847042412). The
// signature envelope’s line ending is normalized; the signed feed is unchanged.
func readStrata028PublisherFeed(t *testing.T) (feed, signature []byte) {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "router-worker", "src", "test-fixtures", "strata-v0.2.28")
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	return read("strata-feed.json"), read("strata-feed.json.sig")
}

const strata028ControlSHA = "789524bf1d9b140260c519648bc4afe3df63810b258838b98e1872dae9bb5274"

// Resolver seam: resolveStrataReleaseFeed(feed, signature []byte,
// tag, goos, goarch, family string) (control, engine strataPackage, err error).
// The resolver applies the production publisher key and returns install pins;
// it does no I/O and takes neither a key nor a trust override from its caller.
func TestREQNODE018StrataSignedReleaseResolvesExactNativeBundle(t *testing.T) {
	feed, signature := readStrata028PublisherFeed(t)
	wantControl := strataPackage{
		version:  "0.1.76",
		release:  "v0.2.28",
		name:     "strata-control-0.1.76-linux-x86_64.tar.gz",
		sha256:   strata028ControlSHA,
		size:     96640046,
		unpacked: 340380836,
	}
	for _, tc := range []struct {
		name   string
		family string
		engine strataPackage
	}{
		{
			name:   "q4_lite",
			family: "qwen4-35b-a3b",
			engine: strataPackage{
				version:       "0.1.76",
				release:       "v0.2.28",
				name:          "strata-q4-lite-0.1.76-linux-x86_64-cuda-cuda13.tar.gz",
				sha256:        "f65d423d202d4ead1e09ed7b69e6042dce4de8c92457bc2752f106c1ff018f8e",
				manifest:      "40665ffec51b754e6990f74e8b6b9dabeb1e4c183b9a60ef8c3ef5196dd5a556",
				size:          717954365,
				unpacked:      1242639996,
				minDriver:     "580.65",
				architectures: "sm_75 sm_86 sm_89 sm_120 compute_120",
			},
		},
		{
			name:   "generic publisher cross-release asset",
			family: "qwen",
			engine: strataPackage{
				version:       "0.1.73",
				release:       "v0.2.25",
				name:          "strata-engine-0.1.73-linux-x86_64-cuda-cuda13.tar.gz",
				sha256:        "cb26b74a4e62b0f820e600e3dad0d30d33bb69f8de0f2ad3916f9c882cee41a2",
				manifest:      "fd6857cf7c0ae10b184691c043cf2fbc82e4474e9232fd0e5e154340b10344e3",
				size:          612551028,
				unpacked:      975540386,
				minDriver:     "580.65",
				architectures: "sm_75 sm_86 sm_89 sm_120 compute_120",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control, engine, err := resolveStrataReleaseFeed(feed, signature, "v0.2.28", "linux", "amd64", tc.family)
			if err != nil {
				t.Fatalf("authentic v0.2.28 feed rejected: %v", err)
			}
			if control != wantControl || engine != tc.engine {
				t.Errorf("resolved Control %+v, engine %+v; want Control %+v, engine %+v", control, engine, wantControl, tc.engine)
			}
		})
	}
}

func TestREQNODE018StrataSignedReleaseRejectsUnusableFeedBeforeArchiveSelection(t *testing.T) {
	feed, signature := readStrata028PublisherFeed(t)
	// Change only a signed digest digit, leaving a syntactically valid feed
	// with the correct release and matching platform entries.
	tampered := bytes.Replace(feed, []byte(strata028ControlSHA), []byte("0"+strata028ControlSHA[1:]), 1)
	if bytes.Equal(tampered, feed) {
		t.Fatal("could not tamper with the Control digest in the fixture")
	}
	forged := bytes.Replace(signature, []byte(`"Upb7exEI`), []byte(`"Apb7exEI`), 1)
	if bytes.Equal(forged, signature) {
		t.Fatal("could not tamper with the detached signature fixture")
	}
	for _, tc := range []struct {
		name              string
		feed, signature   []byte
		tag, goos, goarch string
	}{
		{"changed signed digest", tampered, signature, "v0.2.28", "linux", "amd64"},
		{"wrong detached signature", feed, forged, "v0.2.28", "linux", "amd64"},
		{"missing detached signature", feed, nil, "v0.2.28", "linux", "amd64"},
		{"authentic feed from another tag", feed, signature, "v0.2.29", "linux", "amd64"},
		{"unsupported OS despite published packages", feed, signature, "v0.2.28", "windows", "amd64"},
		{"no matching Linux architecture", feed, signature, "v0.2.28", "linux", "arm64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			control, engine, err := resolveStrataReleaseFeed(tc.feed, tc.signature, tc.tag, tc.goos, tc.goarch, "qwen4-35b-a3b")
			if err == nil {
				t.Fatal("resolver accepted unusable feed")
			}
			if control != (strataPackage{}) || engine != (strataPackage{}) {
				t.Errorf("resolver returned usable or partial archive pins on rejection: Control %+v, engine %+v", control, engine)
			}
		})
	}
}
