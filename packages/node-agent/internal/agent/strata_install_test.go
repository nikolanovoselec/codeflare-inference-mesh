package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestREQNODE018StrataStagesOnlyVerifiedNativeArchives(t *testing.T) {
	archive := buildFakeMeshLLMTarGz(t, []fakeArchiveEntry{
		{name: "bin/strata", body: []byte("control fixture"), mode: 0o755},
	})
	digest := sha256.Sum256(archive)
	previous := buildFakeMeshLLMTarGz(t, []fakeArchiveEntry{
		{name: "bin/strata", body: []byte("previous Control release"), mode: 0o755},
	})
	tampered := bytes.Clone(archive)
	// Change the gzip mtime, keeping the gzip and tar payload readable and the
	// file size identical. An extractor or size check alone cannot catch this.
	tampered[4] ^= 1
	for _, tc := range []struct {
		name     string
		body     []byte
		size     int64
		ok       bool
		existing bool
	}{
		{"verified archive", archive, int64(len(archive)), true, false},
		{"same-size tampering", tampered, int64(len(archive)), false, false},
		{"unexpected length", archive, int64(len(archive)) + 1, false, false},
		{"tampering cannot overwrite verified cache", tampered, int64(len(archive)), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "control.tar.gz")
			if tc.existing {
				if err := os.WriteFile(dest, previous, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := stageStrataArchive(context.Background(), dest, bytes.NewReader(tc.body), tc.size, hex.EncodeToString(digest[:]))
			staged, readErr := os.ReadFile(dest)
			if tc.ok {
				if err != nil || readErr != nil || !bytes.Equal(staged, archive) {
					t.Fatalf("verified archive not staged intact: stage=%v read=%v", err, readErr)
				}
				return
			}
			if err == nil {
				t.Error("verification accepted untrusted bytes")
			}
			if tc.existing {
				if readErr != nil || !bytes.Equal(staged, previous) {
					t.Fatalf("verification failure damaged the previously verified archive: %v", readErr)
				}
			} else if !errors.Is(readErr, os.ErrNotExist) {
				t.Fatalf("unverified archive was published: %v", readErr)
			}
		})
	}
}

// resolveStrataHubArtifacts is the metadata-to-download-plan boundary. It
// consumes the Hub model-info response for the requested ref (with file metadata),
// not a live Hub client. The returned Revision is the response's commit SHA;
// Files maps wire roles to repository-relative Path, Size and SHA256.
func TestREQNODE018StrataResolvesImmutableHubArtifacts(t *testing.T) {
	type lfs struct {
		SHA256 string `json:"sha256"`
	}
	type sibling struct {
		Name string `json:"rfilename"`
		Size int64  `json:"size,omitempty"`
		LFS  *lfs   `json:"lfs,omitempty"`
	}
	file := func(path string) sibling {
		content := []byte("GGUF fixture for " + path)
		return sibling{path, int64(len(content)), &lfs{fmt.Sprintf("%x", sha256.Sum256(content))}}
	}
	pair := func(dir string) []sibling {
		return []sibling{file(dir + "/file-00001-of-00002.gguf"), file(dir + "/file-00002-of-00002.gguf")}
	}
	const (
		model    = "example/qwen4-test:IQ4_XS"
		commit   = "7c0fc16c05d8a7049e91b067cba651e623181a6d"
		ref      = "candidate"
	)
	correct, wrong, normalized := pair("IQ4_XS"), pair("Q4_K_M"), pair("UD-IQ4_XS")
	projector, mtp := file("companions/mmproj-f16.gguf"), file("companions/mtp-f16.gguf")
	otherProjector := file("companions/mmproj-q8.gguf")
	noHash := correct[1]
	noHash.LFS = nil
	noSize := correct[1]
	noSize.Size = 0

	for _, tc := range []struct {
		name           string
		sha            string
		siblings       []sibling
		override       string
		want           map[string]sibling
		wantErrorParts []string
	}{
		{
			name: "selects the exact quant pair among competing weights", sha: commit,
			siblings: []sibling{wrong[0], correct[1], wrong[1], correct[0]},
			want:     map[string]sibling{"shard1": correct[0], "shard2": correct[1]},
		},
		{
			name: "explicit normalized pair and companions disambiguate exact files", sha: commit,
			siblings: []sibling{correct[0], otherProjector, normalized[1], correct[1], mtp, normalized[0], projector},
			override: fmt.Sprintf(`,"shard1":%q,"shard2":%q,"projector":%q,"mtpFile":%q`, normalized[0].Name, normalized[1].Name, projector.Name, mtp.Name),
			want:     map[string]sibling{"shard1": normalized[0], "shard2": normalized[1], "projector": projector, "mtpFile": mtp},
		},
		{name: "rejects ambiguous matching pairs", sha: commit, siblings: append(pair("first/IQ4_XS"), pair("second/IQ4_XS")...)},
		{name: "rejects a missing shard rather than mixing quants", sha: commit, siblings: []sibling{correct[0], wrong[1]}},
		{name: "rejects a sole pair for the wrong quant", sha: commit, siblings: wrong},
		{
			name: "rejects explicit shards for the wrong quant", sha: commit, siblings: wrong,
			override: fmt.Sprintf(`,"shard1":%q,"shard2":%q`, wrong[0].Name, wrong[1].Name),
		},
		{
			name: "does not substitute a different projector when the explicit one is missing", sha: commit,
			siblings: []sibling{correct[0], correct[1], otherProjector},
			override: fmt.Sprintf(`,"projector":%q,"vision":"cpu"`, projector.Name),
			wantErrorParts: []string{"Vision projector GGUF", projector.Name, "Vision reader to Off", "Max image tokens"},
		},
		{
			name: "names the conflicting projectors and how to unblock CPU vision", sha: commit,
			siblings: []sibling{correct[0], correct[1], otherProjector, projector}, override: `,"vision":"cpu"`,
			wantErrorParts: []string{"CPU vision", "multiple projectors", "Vision projector GGUF", projector.Name, otherProjector.Name, "Vision reader to Off", "Max image tokens"},
		},
		{
			name: "explains a missing projector required for CPU vision", sha: commit,
			siblings: []sibling{correct[0], correct[1]}, override: `,"vision":"cpu"`,
			wantErrorParts: []string{"CPU vision", "no projector", "Vision projector GGUF", "Vision reader to Off", "Max image tokens"},
		},
		{
			name: "explains an unverifiable sole CPU vision projector", sha: commit,
			siblings: []sibling{correct[0], correct[1], {Name: projector.Name, Size: projector.Size}}, override: `,"vision":"cpu"`,
			wantErrorParts: []string{"Vision projector GGUF", projector.Name, "publisher length and SHA-256", "Vision reader to Off", "Max image tokens"},
		},
		{name: "rejects a selected shard without a publisher hash", sha: commit, siblings: []sibling{correct[0], noHash}},
		{name: "rejects a selected shard without a publisher size", sha: commit, siblings: []sibling{correct[0], noSize}},
		{name: "rejects metadata without a commit SHA", siblings: correct},
		{
			name: "rejects metadata that differs from the immutable assignment even for a mutable configured ref",
			sha: commit, siblings: correct,
			override: `,"resolvedRevision":"1234567890abcdef1234567890abcdef12345678"`,
		},
	} {
		t.Run("REQ-NODE-018: "+tc.name, func(t *testing.T) {
			profile := strataProfileFixture(t, model, fmt.Sprintf(`{"modelRef":%q,"revision":%q%s}`, model, ref, tc.override))
			metadata, err := json.Marshal(struct {
				SHA      string    `json:"sha,omitempty"`
				Siblings []sibling `json:"siblings"`
			}{tc.sha, tc.siblings})
			if err != nil {
				t.Fatal(err)
			}
			got, err := resolveStrataHubArtifacts(bytes.NewReader(metadata), profile)
			if tc.want == nil {
				if err == nil || len(got.Files) != 0 {
					t.Fatalf("unsafe metadata produced a usable download plan: %+v, err=%v", got, err)
				}
				for _, part := range tc.wantErrorParts {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("expected operator guidance %q in %q", part, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Revision != commit || len(got.Files) != len(tc.want) {
				t.Fatalf("wrong commit or artifact set: %+v", got)
			}
			for role, want := range tc.want {
				artifact, ok := got.Files[role]
				if !ok || artifact.Path != want.Name || artifact.Size != want.Size || artifact.SHA256 != want.LFS.SHA256 {
					t.Errorf("artifact %s = %+v, want %s (%d bytes, SHA-256 %s)", role, artifact, want.Name, want.Size, want.LFS.SHA256)
				}
			}
		})
	}
}

// ensureStrataArchive is the verified package-cache boundary; open supplies
// publisher bytes on a miss. An identical restart must work with no network.
func TestREQNODE018StrataReusesVerifiedArchiveOffline(t *testing.T) {
	archive := buildFakeMeshLLMTarGz(t, []fakeArchiveEntry{
		{name: "bin/strata", body: []byte("control fixture"), mode: 0o755},
	})
	dest := filepath.Join(t.TempDir(), "control.tar.gz")
	digest := fmt.Sprintf("%x", sha256.Sum256(archive))
	ctx := context.Background()
	if err := ensureStrataArchive(ctx, dest, int64(len(archive)), digest, func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(archive)), nil
	}); err != nil {
		t.Fatalf("cold cache: %v", err)
	}
	if err := ensureStrataArchive(ctx, dest, int64(len(archive)), digest, func(context.Context) (io.ReadCloser, error) {
		t.Error("an offline restart tried to fetch an already verified package")
		return nil, errors.New("publisher unreachable")
	}); err != nil {
		t.Fatalf("verified cached archive was not usable offline: %v", err)
	}
	if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, archive) {
		t.Fatalf("offline reuse did not preserve the verified archive: %v", err)
	}

	// A cache hit must verify content, not just the filename and byte count.
	corrupt := bytes.Clone(archive)
	corrupt[4] ^= 1
	if err := os.WriteFile(dest, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureStrataArchive(ctx, dest, int64(len(archive)), digest, func(context.Context) (io.ReadCloser, error) {
		return nil, errors.New("publisher unreachable")
	}); err == nil {
		t.Fatal("same-size corrupt cache was accepted without a verified replacement")
	}
}

// validateStrataPlatform gates native package selection before any installation
// I/O. Pass observed platform facts so tests do not depend on the CI host.
func TestREQNODE018StrataRejectsUnsupportedPlatforms(t *testing.T) {
	for _, tc := range []struct {
		name, goos, goarch, diagnostic string
		cuda                           bool
	}{
		{"accepts the pinned platform", "linux", "amd64", "", true},
		{"refuses non-Linux hosts", "windows", "amd64", "linux", true},
		{"refuses an unsupported architecture", "linux", "arm64", "arm64", true},
		{"refuses hosts without CUDA", "linux", "amd64", "cuda", false},
	} {
		t.Run("REQ-NODE-018: "+tc.name, func(t *testing.T) {
			err := validateStrataPlatform(tc.goos, tc.goarch, tc.cuda)
			if tc.diagnostic == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.diagnostic) {
				t.Fatalf("want a diagnostic for %s, got %v", tc.name, err)
			}
		})
	}
}
