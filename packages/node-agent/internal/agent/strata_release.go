package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"
)

const strataBaselineRelease = "v0.2.29"

const (
	// Feed signing key pinned from upstream source 3f72fa28.
	strataPublisherKeyID = "5d1bc23abbeffd0d"
	strataPublisherKey   = "KjnXZB0T1r3dmBNot8h+c4rTicRtllg1LH9fUlTw4ZY="
	strataFeedName       = "strata-feed.json"
)

var (
	strataReleaseTag     = regexp.MustCompile(`^v0\.2\.(0|[1-9][0-9]{0,8})$`)
	strataComponentTag   = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	strataPackageDigest  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	strataNvidiaArchName = regexp.MustCompile(`^(sm|compute)_[0-9]{2,3}$`)
)

// EffectiveStrataRelease treats an absent selection as the built-in release.
func EffectiveStrataRelease(tag string) string {
	if tag == "" {
		return strataBaselineRelease
	}
	return tag
}

func selectStrataRelease(ctx context.Context, tag, family string, download strataDownload) (control, engine strataPackage, err error) {
	if tag == strataBaselineRelease {
		if family == "qwen" {
			return strataControl, strataGenericEngine, nil
		}
		return strataControl, strataShapeEngine, nil
	}
	if !strataReleaseTag.MatchString(tag) {
		return control, engine, fmt.Errorf("invalid Strata publisher release %q", tag)
	}
	ctx, cancel := context.WithTimeout(ctx, strataMetadataTimeout)
	defer cancel()
	base := strataReleases + tag + "/"
	feed, err := readStrataMetadata(ctx, base+strataFeedName, 256<<10, download)
	if err != nil {
		return control, engine, fmt.Errorf("fetch Strata release %s feed: %w", tag, err)
	}
	signature, err := readStrataMetadata(ctx, base+strataFeedName+".sig", 1024, download)
	if err != nil {
		return control, engine, fmt.Errorf("fetch Strata release %s signature: %w", tag, err)
	}
	return resolveStrataReleaseFeed(feed, signature, tag, runtime.GOOS, runtime.GOARCH, family)
}

func readStrataMetadata(ctx context.Context, url string, limit int64, download strataDownload) ([]byte, error) {
	body, err := download(ctx, url)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("Strata metadata exceeds %d bytes", limit)
	}
	return data, nil
}

type strataFeedPackage struct {
	URL           string   `json:"url"`
	Version       string   `json:"version"`
	Platform      string   `json:"platform"`
	Format        string   `json:"format"`
	Shape         string   `json:"shape"`
	Backend       string   `json:"backend"`
	Variant       string   `json:"variant"`
	SHA256        string   `json:"sha256"`
	Manifest      string   `json:"manifest_sha256"`
	Size          int64    `json:"size"`
	Unpacked      int64    `json:"installed_bytes"`
	Architectures []string `json:"archs"`
	MinDriver     struct {
		Nvidia string `json:"nvidia"`
	} `json:"min_driver"`
}

// resolveStrataReleaseFeed verifies the raw upstream asset before decoding it
// and returns only a complete install pair. It performs no network or disk I/O.
func resolveStrataReleaseFeed(feed, signature []byte, tag, goos, goarch, family string) (control, engine strataPackage, err error) {
	if err := validateStrataPlatform(goos, goarch, true); err != nil {
		return control, engine, err
	}
	if !strataReleaseTag.MatchString(tag) {
		return control, engine, fmt.Errorf("invalid Strata publisher release %q", tag)
	}
	var detached struct {
		Algorithm string `json:"alg"`
		KeyID     string `json:"key_id"`
		Value     string `json:"value"`
	}
	if err := json.Unmarshal(signature, &detached); err != nil || detached.Algorithm != "ed25519" || detached.KeyID != strataPublisherKeyID {
		return control, engine, fmt.Errorf("invalid Strata publisher signature envelope")
	}
	key, err := base64.StdEncoding.DecodeString(strataPublisherKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return control, engine, fmt.Errorf("invalid pinned Strata publisher key")
	}
	sig, err := base64.StdEncoding.DecodeString(detached.Value)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(key), feed, sig) {
		return control, engine, fmt.Errorf("Strata publisher Ed25519 verification failed")
	}
	var index struct {
		Feed    string `json:"feed"`
		Channel string `json:"channel"`
		Schema  int    `json:"schema_version"`
		App     struct {
			Version string `json:"version"`
		} `json:"app"`
		Control struct {
			Version  string              `json:"version"`
			Packages []strataFeedPackage `json:"packages"`
		} `json:"control"`
		Engine struct {
			Packages []strataFeedPackage `json:"packages"`
		} `json:"engine"`
		ShapeEngines struct {
			Packages []strataFeedPackage `json:"packages"`
		} `json:"shape_engines"`
	}
	if !utf8.Valid(feed) {
		return control, engine, fmt.Errorf("signed Strata feed is not valid UTF-8")
	}
	if err := json.Unmarshal(feed, &index); err != nil {
		return control, engine, fmt.Errorf("decode signed Strata feed: %w", err)
	}
	if index.Feed != "strata-updates" || index.Channel != "stable" || index.Schema != 1 || "v"+index.App.Version != tag {
		return control, engine, fmt.Errorf("signed Strata feed does not match stable release %s", tag)
	}
	var controls, engines []strataFeedPackage
	for _, pkg := range index.Control.Packages {
		if pkg.Platform == "linux-x86_64" {
			pkg.Version = index.Control.Version
			controls = append(controls, pkg)
		}
	}
	var packages []strataFeedPackage
	var shape string
	switch family {
	case "qwen":
		packages = index.Engine.Packages
	case strataQwen4:
		packages, shape = index.ShapeEngines.Packages, "q4_lite"
	default:
		return control, engine, fmt.Errorf("unsupported Strata release family %q", family)
	}
	for _, pkg := range packages {
		if pkg.Platform == "linux-x86_64" && pkg.Backend == "cuda" && pkg.Variant == "cuda13" && pkg.Shape == shape {
			engines = append(engines, pkg)
		}
	}
	if len(controls) != 1 || len(engines) != 1 {
		return control, engine, fmt.Errorf("signed Strata release %s has no unique Linux x86-64 CUDA13 bundle for %s", tag, family)
	}
	controlPin, err := strataReleasePackage(tag, "control", controls[0])
	if err != nil {
		return control, engine, err
	}
	kind := "engine"
	if shape != "" {
		kind = "q4-lite"
	}
	enginePin, err := strataReleasePackage(tag, kind, engines[0])
	if err != nil {
		return control, engine, err
	}
	return controlPin, enginePin, nil
}

func strataReleasePackage(tag, kind string, pkg strataFeedPackage) (strataPackage, error) {
	bad := func(reason string) (strataPackage, error) {
		return strataPackage{}, fmt.Errorf("signed Strata %s package for %s: %s", kind, tag, reason)
	}
	if pkg.Format != "tar.gz" || !strataComponentTag.MatchString(pkg.Version) || !strataPackageDigest.MatchString(pkg.SHA256) ||
		pkg.Size <= 0 || pkg.Size > 1<<53-1 || pkg.Unpacked <= 0 || pkg.Unpacked > 1<<53-1 {
		return bad("invalid archive metadata")
	}
	name := "strata-" + kind + "-" + pkg.Version + "-linux-x86_64"
	if kind != "control" {
		name += "-cuda-cuda13"
	}
	name += ".tar.gz"
	assetTag := tag
	if pkg.URL != name {
		absolute, ok := strings.CutPrefix(pkg.URL, strataReleases)
		release, asset, hasAsset := strings.Cut(absolute, "/")
		if !ok || !hasAsset || !strataReleaseTag.MatchString(release) || asset != name || (kind == "control" && release != tag) {
			return bad("unexpected publisher asset URL")
		}
		assetTag = release
	}
	pin := strataPackage{version: pkg.Version, release: assetTag, name: name, sha256: pkg.SHA256, size: pkg.Size, unpacked: pkg.Unpacked}
	if kind != "control" {
		if !strataPackageDigest.MatchString(pkg.Manifest) || len(pkg.Architectures) == 0 {
			return bad("invalid engine manifest or architecture metadata")
		}
		for _, arch := range pkg.Architectures {
			if !strataNvidiaArchName.MatchString(arch) {
				return bad("invalid NVIDIA architecture")
			}
		}
		if _, ok := parseStrataDriver(pkg.MinDriver.Nvidia); !ok {
			return bad("invalid minimum NVIDIA driver")
		}
		pin.manifest = pkg.Manifest
		pin.minDriver = pkg.MinDriver.Nvidia
		pin.architectures = strings.Join(pkg.Architectures, " ")
	}
	return pin, nil
}
