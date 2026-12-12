package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type LlamaCppInput struct {
	ProfileID      string
	ProfileVersion int
	UpstreamModel  string
	Settings       LlamaCppSettings
	BinaryPath     string
	// InstalledVersion is the release confirmed by provisioning this binary.
	InstalledVersion string
	// Backend is the verified managed backend family, or unknown for a custom or
	// host-selected binary whose build cannot be inferred reliably.
	Backend string
	// DataDir is the agent's data directory; the runtime's Hugging Face cache is
	// pinned under it so direct llama.cpp models never accumulate outside dataDir
	// (in root's home) where disk accounting and cleanup cannot see them.
	DataDir string
}

type LlamaCppManager struct {
	mu        sync.Mutex
	input     LlamaCppInput
	proc      meshProcess
	done      chan error
	cancel    context.CancelFunc
	state     string
	lastError string
	apiReady  bool
	models    []string
	stderrLog *runtimeLog

	launch           meshLauncher
	httpClient       *http.Client
	pollInterval     time.Duration
	readinessTimeout time.Duration
	stopGrace        time.Duration

	// Live throughput derives from llama-server's cumulative Prometheus counters
	// sampled once per heartbeat tick; rates are the deltas over the tick window.
	nowFn            func() time.Time
	throughputSeeded bool
	throughputAt     time.Time
	promptTokTotal   float64
	predictTokTotal  float64
	promptRate       float64
	generationRate   float64
}

var _ RuntimeController = (*LlamaCppManager)(nil)
var _ RuntimeTargetProvider = (*LlamaCppManager)(nil)

func NewLlamaCppManager(in LlamaCppInput) *LlamaCppManager {
	if in.BinaryPath == "" {
		in.BinaryPath = "llama-server"
	}
	return &LlamaCppManager{
		input:            in,
		state:            "stopped",
		launch:           launchMeshProcess,
		httpClient:       &http.Client{Timeout: 2 * time.Second},
		pollInterval:     500 * time.Millisecond,
		readinessTimeout: 30 * time.Minute,
		stopGrace:        10 * time.Second,
		stderrLog:        &runtimeLog{},
		nowFn:            time.Now,
	}
}

func (m *LlamaCppManager) Runtime() string { return "llamacpp" }

func llamaCppRuntimeEnv(env []string, binaryPath string) []string {
	dir := filepath.Dir(binaryPath)
	if dir == "." || dir == "" {
		return env
	}
	next := upsertPathEnv(env, "LD_LIBRARY_PATH", dir)
	next = upsertPathEnv(next, "DYLD_LIBRARY_PATH", dir)
	return upsertPathEnv(next, "PATH", dir)
}

// llamaCppRuntimeEnvFor pins the runtime's environment to the managed install: the
// library search paths plus the Hugging Face cache under the agent's data directory.
// Without the HF pin, direct llama.cpp models download into the agent user's home
// (~/.cache/huggingface) — outside dataDir, invisible to disk accounting, and missed
// by any cleanup scoped to dataDir.
func llamaCppRuntimeEnvFor(env []string, binaryPath string, dataDir string) []string {
	next := llamaCppRuntimeEnv(env, binaryPath)
	if dataDir == "" {
		return next
	}
	hfHome := filepath.Join(dataDir, ".cache", "huggingface")
	return upsertSingleEnv(next, "HF_HOME", hfHome)
}

// upsertSingleEnv sets a single-value environment variable, replacing any existing
// entry (unlike upsertPathEnv, which prepends a path-list entry). This is for
// variables like HF_HOME that name one directory, not a search path.
func upsertSingleEnv(env []string, key string, value string) []string {
	prefix := key + "="
	for i, item := range env {
		if strings.HasPrefix(item, prefix) {
			copyEnv := append([]string(nil), env...)
			copyEnv[i] = prefix + value
			return copyEnv
		}
	}
	return append(append([]string(nil), env...), prefix+value)
}

func upsertPathEnv(env []string, key string, dir string) []string {
	prefix := key + "="
	for i, item := range env {
		if strings.HasPrefix(item, prefix) {
			current := strings.TrimPrefix(item, prefix)
			copyEnv := append([]string(nil), env...)
			if current == "" {
				copyEnv[i] = prefix + dir
			} else {
				copyEnv[i] = prefix + dir + string(os.PathListSeparator) + current
			}
			return copyEnv
		}
	}
	return append(append([]string(nil), env...), prefix+dir)
}

func (m *LlamaCppManager) TargetURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.input.Settings.BindPort <= 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d", m.input.Settings.BindPort)
}

func (m *LlamaCppManager) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	if m.proc != nil {
		m.mu.Unlock()
		return nil
	}
	m.stderrLog.ResetLifecycle()
	if _, err := exec.LookPath(m.input.BinaryPath); err != nil {
		m.state = "dependency-missing"
		m.lastError = fmt.Sprintf("llama-server binary missing: %s", m.input.BinaryPath)
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrRuntimeDependencyMissing, m.input.BinaryPath)
	}
	args := RenderLlamaCppArgs(m.input)
	env := llamaCppRuntimeEnvFor(os.Environ(), m.input.BinaryPath, m.input.DataDir)
	if err := authorizeRuntimeLaunch(ctx); err != nil {
		m.mu.Unlock()
		return err
	}
	processCtx, cancel := context.WithCancel(context.Background())
	m.state = "starting"
	m.lastError = ""
	proc, err := m.launch(processCtx, m.input.BinaryPath, args, env, m.stderrLog)
	if err != nil {
		cancel()
		m.state = "failed"
		m.lastError = err.Error()
		m.mu.Unlock()
		return fmt.Errorf("start llama.cpp: %w", err)
	}
	m.proc = proc
	m.cancel = cancel
	m.done = make(chan error, 1)
	done := m.done
	go func() { done <- proc.Wait() }()
	go m.awaitReadiness(proc)
	m.mu.Unlock()
	return nil
}

func RenderLlamaCppArgs(in LlamaCppInput) []string {
	settings := in.Settings
	args := []string{
		"--host", "127.0.0.1",
		"--port", fmt.Sprintf("%d", settings.BindPort),
		"--hf-repo", hfRepoWithQuant(settings),
		"--alias", in.UpstreamModel,
		"--ctx-size", fmt.Sprintf("%d", settings.ContextWindow),
		"--parallel", fmt.Sprintf("%d", settings.Parallel),
		"--cache-reuse", fmt.Sprintf("%d", settings.CacheReuse),
		"--slots",
		"--metrics",
		"--jinja",
	}
	// Unified KV shares one buffer across slots so a single request can use the whole
	// --ctx-size; non-unified divides it per slot (ctx/slots), which 400s long
	// requests. An absent toggle means on. REQ-RUN-015.
	if settings.KVUnified != nil && !*settings.KVUnified {
		args = append(args, "--no-kv-unified")
	} else {
		args = append(args, "--kv-unified")
	}
	if settings.HFFile != "" {
		args = append(args, "--hf-file", settings.HFFile)
	}
	if settings.CacheTypeK != "" {
		args = append(args, "--cache-type-k", settings.CacheTypeK)
	}
	if settings.CacheTypeV != "" {
		args = append(args, "--cache-type-v", settings.CacheTypeV)
	}
	if settings.Batch > 0 {
		args = append(args, "--batch-size", fmt.Sprintf("%d", settings.Batch))
	}
	if settings.Ubatch > 0 {
		args = append(args, "--ubatch-size", fmt.Sprintf("%d", settings.Ubatch))
	}
	if settings.FlashAttn != nil {
		if *settings.FlashAttn {
			args = append(args, "--flash-attn", "on")
		} else {
			args = append(args, "--flash-attn", "off")
		}
	}
	// An absent toggle keeps llama.cpp's default (auto-load the multimodal
	// projector); an explicit off opts a text workload out of the projector's
	// VRAM cost. REQ-RUN-015.
	if settings.MMProj != nil && !*settings.MMProj {
		args = append(args, "--no-mmproj")
	}
	if settings.MaxOutputTokens > 0 {
		args = append(args, "--predict", fmt.Sprintf("%d", settings.MaxOutputTokens))
	}
	if settings.GPULayers != "" {
		args = append(args, "--gpu-layers", settings.GPULayers)
	}
	if settings.CachePrompt {
		args = append(args, "--cache-prompt")
	}
	if settings.Reasoning != nil {
		if settings.Reasoning.Enabled != nil {
			if *settings.Reasoning.Enabled {
				args = append(args, "--reasoning", "on")
			} else {
				args = append(args, "--reasoning", "off")
			}
		}
		if settings.Reasoning.Format != "" {
			args = append(args, "--reasoning-format", settings.Reasoning.Format)
		}
		if settings.Reasoning.Budget != 0 {
			args = append(args, "--reasoning-budget", fmt.Sprintf("%d", settings.Reasoning.Budget))
		}
	}
	return args
}

func hfRepoWithQuant(settings LlamaCppSettings) string {
	if settings.Quant == "" || strings.Contains(settings.HFRepo, ":") {
		return settings.HFRepo
	}
	return settings.HFRepo + ":" + settings.Quant
}

func (m *LlamaCppManager) Stop(ctx context.Context) error {
	m.mu.Lock()
	proc := m.proc
	done := m.done
	cancel := m.cancel
	if proc == nil {
		m.state = "stopped"
		m.mu.Unlock()
		return nil
	}
	if done == nil {
		// A concurrent Stop owns this process's shutdown; fail loudly so a
		// restart cannot swap input and report success without relaunching.
		m.mu.Unlock()
		return ErrStopInProgress
	}
	m.done = nil
	m.state = "stopping"
	m.mu.Unlock()
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		_ = proc.Kill()
	}
	grace := time.NewTimer(m.stopGrace)
	defer grace.Stop()
	select {
	case <-ctx.Done():
		_ = proc.Kill()
		m.finishStop(proc, cancel, "failed")
		return ctx.Err()
	case err := <-done:
		state := "stopped"
		if err != nil && !strings.Contains(err.Error(), "signal") {
			state = "failed"
		}
		m.finishStop(proc, cancel, state)
		return nil
	case <-grace.C:
		_ = proc.Kill()
		m.finishStop(proc, cancel, "stopped")
		return nil
	}
}

func (m *LlamaCppManager) Restart(ctx context.Context) error {
	if err := m.Stop(ctx); err != nil {
		return err
	}
	return m.Start(ctx)
}

func (m *LlamaCppManager) RestartWithLlamaInput(ctx context.Context, in LlamaCppInput) error {
	if err := m.Stop(ctx); err != nil {
		return err
	}
	m.mu.Lock()
	m.input = in
	m.mu.Unlock()
	return m.Start(ctx)
}

func (m *LlamaCppManager) finishStop(proc meshProcess, cancel context.CancelFunc, state string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.proc == proc {
		m.proc = nil
		m.cancel = nil
		m.state = state
		m.apiReady = false
		m.models = nil
		if cancel != nil {
			cancel()
		}
	}
}

func (m *LlamaCppManager) awaitReadiness(proc meshProcess) {
	// The render input is swapped under m.mu on restart; capture the model this
	// lifecycle is waiting for once, instead of racing the swap on every poll.
	m.mu.Lock()
	upstream := m.input.UpstreamModel
	m.mu.Unlock()
	deadline := time.NewTimer(m.readinessTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(m.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-deadline.C:
			// Only the goroutine still owning the live process may fail it: a
			// restart orphans this loop, and the replacement runtime must not be
			// marked failed by its predecessor's deadline.
			m.mu.Lock()
			if m.proc == proc {
				m.state = "failed"
				m.lastError = "llama.cpp readiness timed out"
			}
			m.mu.Unlock()
			return
		case <-ticker.C:
			models, ok := m.pollModels(context.Background())
			if ok && containsString(models, upstream) {
				m.mu.Lock()
				if m.proc == proc {
					m.state = "ready"
					m.apiReady = true
					m.models = models
					// A fresh ready state outlives the previous lifecycle: clear the
					// captured startup error and the stderr ring so a healthy node
					// reports no error (REQ-OBS-011).
					m.lastError = ""
					m.stderrLog.Reset()
				}
				m.mu.Unlock()
				return
			}
		}
	}
}

func (m *LlamaCppManager) pollModels(ctx context.Context) ([]string, bool) {
	url := strings.TrimRight(m.TargetURL(), "/") + "/v1/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, false
	}
	var body struct {
		Data []struct{ ID string `json:"id"` } `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, false
	}
	models := make([]string, 0, len(body.Data))
	for _, item := range body.Data {
		if item.ID != "" {
			models = append(models, item.ID)
		}
	}
	return models, true
}

func (m *LlamaCppManager) Metrics() NodeMetrics {
	m.mu.Lock()
	defer m.mu.Unlock()
	return NodeMetrics{
		RuntimeKind:               "llamacpp",
		RuntimeState:              m.state,
		LoadedModel:               m.input.UpstreamModel,
		LoadedProfileID:           m.input.ProfileID,
		LoadedProfileVersion:      m.input.ProfileVersion,
		ReadyModels:               append([]string(nil), m.models...),
		APIReady:                  m.apiReady,
		CtxSize:                   m.input.Settings.ContextWindow,
		Parallel:                  m.input.Settings.Parallel,
		CachePrompt:               m.input.Settings.CachePrompt,
		CacheReuse:                m.input.Settings.CacheReuse,
		TokensPerSecond:           m.generationRate,
		PromptTokensPerSecond:     m.promptRate,
		GenerationTokensPerSecond: m.generationRate,
		LlamaCppVersion:           m.input.InstalledVersion,
		LlamaCppBackend:           m.input.Backend,
		LastError:                 m.lastError,
		RuntimeDetail:             m.RuntimeErrorDetail(),
		Multimodal:                m.multimodal(),
	}
}

// PollThroughput samples llama-server's cumulative token counters and turns the
// deltas since the previous heartbeat tick into live prompt/generation tok/s. A
// failed poll zeroes the rates and drops the seed, and a counter that goes
// backwards (llama-server restarted) reseeds instead of computing a negative
// delta — a stale burst must never ride later heartbeats. REQ-OBS-009.
func (m *LlamaCppManager) PollThroughput(ctx context.Context) {
	prompt, predicted, ok := m.pollCounters(ctx)
	now := m.nowFn()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !ok {
		m.throughputSeeded = false
		m.promptRate = 0
		m.generationRate = 0
		return
	}
	elapsed := now.Sub(m.throughputAt).Seconds()
	if m.throughputSeeded && elapsed > 0 && prompt >= m.promptTokTotal && predicted >= m.predictTokTotal {
		m.promptRate = (prompt - m.promptTokTotal) / elapsed
		m.generationRate = (predicted - m.predictTokTotal) / elapsed
	} else {
		m.promptRate = 0
		m.generationRate = 0
	}
	m.throughputSeeded = true
	m.throughputAt = now
	m.promptTokTotal = prompt
	m.predictTokTotal = predicted
}

func (m *LlamaCppManager) pollCounters(ctx context.Context) (prompt float64, predicted float64, ok bool) {
	target := m.TargetURL()
	if target == "" {
		return 0, 0, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(target, "/")+"/metrics", nil)
	if err != nil {
		return 0, 0, false
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return 0, 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, 0, false
	}
	return parseLlamaCounters(resp.Body)
}

// parseLlamaCounters scans llama-server's Prometheus text exposition for the two
// cumulative token counters; both must be present for a valid sample.
func parseLlamaCounters(r io.Reader) (prompt float64, predicted float64, ok bool) {
	scanner := bufio.NewScanner(r)
	var havePrompt, havePredicted bool
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseFloat(fields[len(fields)-1], 64)
		if err != nil {
			continue
		}
		// The metric name may carry a label blob (`name{...}`); match on the bare name
		// so a future labeled exposition does not silently zero the sample.
		name, _, _ := strings.Cut(fields[0], "{")
		switch name {
		case "llamacpp:prompt_tokens_total":
			prompt, havePrompt = value, true
		case "llamacpp:tokens_predicted_total":
			predicted, havePredicted = value, true
		}
	}
	return prompt, predicted, havePrompt && havePredicted
}

func (m *LlamaCppManager) State() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *LlamaCppManager) LastError() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastError
}

func (m *LlamaCppManager) SetState(state string) {
	m.mu.Lock()
	m.state = state
	m.mu.Unlock()
}

func (m *LlamaCppManager) SetFailure(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = "failed"
	if err != nil {
		m.lastError = err.Error()
	}
}

func (m *LlamaCppManager) RuntimeErrorDetail() string {
	if m.stderrLog == nil {
		return ""
	}
	return m.stderrLog.Detail()
}

func (m *LlamaCppManager) multimodal() bool {
	if m.stderrLog == nil {
		return false
	}
	return m.stderrLog.Multimodal()
}

func (m *LlamaCppManager) ReadyModels() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.models...)
}

func (m *LlamaCppManager) APIReady() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.apiReady
}

// Inflight is llama-server's drain contribution: it exposes no inflight-request
// surface of its own, so only the agent proxy counter gates a drain.
func (m *LlamaCppManager) Inflight(_ context.Context) int { return 0 }

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

const LlamaCppManagerAnchors = "REQ-RUN-011 REQ-SCH-004"
