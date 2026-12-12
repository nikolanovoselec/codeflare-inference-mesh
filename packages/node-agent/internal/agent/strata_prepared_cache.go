package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type strataPreparedFile struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type strataPreparationStamp struct {
	Config string                        `json:"config"`
	Files  map[string]strataPreparedFile `json:"files"`
	Bindings map[string]string `json:"bindings"`
}

// Inventory the logical files named by the launch plan and the target each path
// currently selects. Relative engine inputs resolve from its cwd.
func strataPreparedBindings(ctx context.Context, rendered []byte, root string) (map[string]string, error) {
	var cfg struct {
		Cwd       string   `json:"cwd"`
		Tokenizer string   `json:"tokenizer"`
		MTP       string   `json:"qwen4_mtp"`
		Loop      string   `json:"qwen4_loop"`
		Draft     string   `json:"draft_model"`
		Args      []string `json:"args"`
		Vision    struct {
			Model  string `json:"model"`
			MMProj string `json:"mmproj"`
		} `json:"vision"`
	}
	if err := json.Unmarshal(rendered, &cfg); err != nil {
		return nil, err
	}
	inputs := []string{cfg.Tokenizer, cfg.MTP, cfg.Loop, cfg.Draft, cfg.Vision.Model, cfg.Vision.MMProj}
	for i, arg := range cfg.Args {
		if i == 0 {
			continue
		}
		flag := cfg.Args[i-1]
		if oneOf(flag, "--expert-profile-save", "--log") {
			continue
		}
		if filepath.IsAbs(arg) || (oneOf(flag, "--pack", "--native", "--native-dense-gguf", "--model", "--ple-gguf", "--expert-profile", "--mtp", "--vision", "--draft-model", "--loop-adapter", "--loop-file") && !strings.HasPrefix(arg, "--")) {
			if !filepath.IsAbs(arg) {
				arg = filepath.Join(cfg.Cwd, arg)
			}
			inputs = append(inputs, arg)
		}
	}
	bindings := make(map[string]string)
	for _, input := range inputs {
		if input == "" {
			continue
		}
		resolved, err := ownedStrataPath(input, root)
		if err != nil {
			return nil, err
		}
		if err := filepath.WalkDir(resolved, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return ctx.Err()
			}
			member, err := filepath.Rel(resolved, name)
			if err != nil {
				return err
			}
			logical, err := filepath.Rel(root, filepath.Join(input, member))
			if err != nil || logical == "." || !filepath.IsLocal(logical) {
				return fmt.Errorf("invalid Strata prepared input path: %s", input)
			}
			target, err := ownedStrataPath(name, root)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, target)
			if err != nil || rel == "." || !filepath.IsLocal(rel) {
				return fmt.Errorf("invalid resolved Strata prepared input: %s", name)
			}
			bindings[logical] = rel
			return ctx.Err()
		}); err != nil {
			return nil, err
		}
	}
	if len(bindings) == 0 {
		return nil, errors.New("Strata preparation named no launch files")
	}
	return bindings, nil
}

func snapshotStrataPreparation(ctx context.Context, rendered []byte, root string) (strataPreparationStamp, error) {
	bindings, err := strataPreparedBindings(ctx, rendered, root)
	if err != nil {
		return strataPreparationStamp{}, err
	}
	files := make(map[string]strataPreparedFile)
	for _, rel := range bindings {
		if _, ok := files[rel]; ok {
			continue
		}
		file, err := hashStrataPreparedFile(ctx, filepath.Join(root, rel))
		if err != nil {
			return strataPreparationStamp{}, err
		}
		files[rel] = file
	}
	return strataPreparationStamp{Config: strataIdentity(json.RawMessage(rendered)), Files: files, Bindings: bindings}, nil
}

func hashStrataPreparedFile(ctx context.Context, path string) (strataPreparedFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return strataPreparedFile{}, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return strataPreparedFile{}, err
	}
	if !stat.Mode().IsRegular() {
		return strataPreparedFile{}, fmt.Errorf("Strata prepared input is not a regular file: %s", path)
	}
	h := sha256.New()
	n, err := io.Copy(h, strataContextReader{ctx, f})
	if err != nil {
		return strataPreparedFile{}, err
	}
	if n != stat.Size() {
		return strataPreparedFile{}, fmt.Errorf("Strata prepared input changed during verification: %s", path)
	}
	return strataPreparedFile{n, hex.EncodeToString(h.Sum(nil))}, nil
}

func staleStrataPreparedFiles(ctx context.Context, root string, files map[string]strataPreparedFile) ([]string, error) {
	var stale []string
	for rel, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if rel == "." || !filepath.IsLocal(rel) {
			return nil, errors.New("invalid Strata preparation record path")
		}
		name := filepath.Join(root, rel)
		resolved, err := ownedStrataPath(name, root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err != nil || resolved != name || !matchesStrataDigest(ctx, resolved, file.Size, file.SHA256) {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	return stale, ctx.Err()
}

func reuseStrataPreparation(ctx context.Context, p ModelProfile, prepared, root, data string) (bool, error) {
	var stamp strataPreparationStamp
	f, err := os.Open(prepared + ".verified")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = json.NewDecoder(io.LimitReader(f, 16<<20)).Decode(&stamp)
	_ = f.Close()
	if err != nil || len(stamp.Files) == 0 || len(stamp.Bindings) == 0 {
		return false, nil
	}
	rendered, err := renderStrataProfile(p, prepared, root)
	if err != nil || stamp.Config != strataIdentity(json.RawMessage(rendered)) {
		return false, nil
	}
	bindings, err := strataPreparedBindings(ctx, rendered, root)
	if err != nil || !maps.Equal(bindings, stamp.Bindings) {
		return false, ctx.Err()
	}
	// Never hash or repair a historical target not selected by this launch.
	files := make(map[string]strataPreparedFile, len(stamp.Files))
	for _, rel := range bindings {
		file, ok := stamp.Files[rel]
		if !ok || file.Size < 0 || !strataDigest.MatchString(file.SHA256) {
			return false, nil
		}
		files[rel] = file
	}
	stale, err := staleStrataPreparedFiles(ctx, root, files)
	if err != nil {
		return false, err
	}
	for _, name := range stale {
		resolved, err := ownedStrataPath(name, root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || resolved != name {
			return false, fmt.Errorf("cannot repair an unsafe Strata artifact path: %s", name)
		}
		rel, err := filepath.Rel(data, name)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			return false, fmt.Errorf("verified Strata input outside preparation is damaged: %s", name)
		}
		if err := os.Remove(name); err != nil {
			return false, err
		}
	}
	return len(stale) == 0, nil
}
