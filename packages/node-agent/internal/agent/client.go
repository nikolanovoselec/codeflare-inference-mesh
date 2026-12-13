package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"time"
)

type Client struct {
	RouterURL  string
	HTTPClient *http.Client
}

type ClaimRequest struct {
	DisplayName      string   `json:"displayName"`
	MeshIP           string   `json:"meshIp"`
	InferencePort    int      `json:"inferencePort"`
	PublicModels     []string `json:"publicModels"`
	ActiveProfileIDs []string `json:"activeProfileIds"`
	Capacity         int      `json:"capacity"`
}

type MeshBootstrap struct {
	Action     string   `json:"action"`
	Rotation   int      `json:"rotation"`
	MeshID     string   `json:"meshId,omitempty"`
	JoinTokens []string `json:"joinTokens,omitempty"`
}

type ClaimResponse struct {
	NodeID                 string                `json:"nodeId"`
	NodeToken              string                `json:"nodeToken"`
	UpstreamToken          string                `json:"upstreamToken"`
	Profiles               []ModelProfile        `json:"profiles"`
	MeshBootstrap          *MeshBootstrap        `json:"meshBootstrap,omitempty"`
	DesiredAgentVersion    string                `json:"desiredAgentVersion,omitempty"`
	DesiredRuntimeVersions RuntimeBinaryVersions `json:"desiredRuntimeVersions,omitempty"`
}

type HeartbeatRequest struct {
	NodeID             string      `json:"nodeId"`
	DisplayName        string      `json:"displayName"`
	MeshIP             string      `json:"meshIp"`
	InferencePort      int         `json:"inferencePort"`
	LocalDashboardPort int         `json:"localDashboardPort"`
	Status             string      `json:"status"`
	PublicModels       []string    `json:"publicModels"`
	ActiveProfileIDs   []string    `json:"activeProfileIds"`
	Capacity           int         `json:"capacity"`
	InFlight           int         `json:"inFlight"`
	Runtime            string      `json:"runtime"`
	RuntimeModel       string      `json:"runtimeModel,omitempty"`
	MeshID             string      `json:"meshId,omitempty"`
	MeshToken          string      `json:"meshToken,omitempty"`
	AgentVersion       string      `json:"agentVersion,omitempty"`
	// ReloadNonce echoes the accepted Force Reload directive so the router can
	// retire it. It does not report completion or readiness (REQ-NODE-012).
	ReloadNonce string      `json:"reloadNonce,omitempty"`
	Metrics     NodeMetrics `json:"metrics"`
}

type HeartbeatResponse struct {
	OK                     bool                  `json:"ok"`
	DesiredProfiles        []ModelProfile        `json:"desiredProfiles"`
	MeshBootstrap          *MeshBootstrap        `json:"meshBootstrap,omitempty"`
	DesiredAgentVersion    string                `json:"desiredAgentVersion,omitempty"`
	DesiredRuntimeVersions RuntimeBinaryVersions `json:"desiredRuntimeVersions,omitempty"`
	// Deactivated tells a tainted node to run no model: it keeps heartbeating but tears down /
	// never launches mesh-llm until the taint clears. REQ-NODE-011.
	Deactivated bool `json:"deactivated,omitempty"`
	// ReloadNonce is a one-shot Force Reload directive for the selected managed
	// runtime. The node echoes it after accepting a restart (REQ-NODE-012).
	ReloadNonce string `json:"reloadNonce,omitempty"`
}

func (c Client) Claim(ctx context.Context, setupToken string, req ClaimRequest) (ClaimResponse, error) {
	var out ClaimResponse
	if err := c.post(ctx, "/node/claim", setupToken, req, &out); err != nil {
		return ClaimResponse{}, err
	}
	return out, nil
}

func (c Client) Heartbeat(ctx context.Context, nodeToken string, req HeartbeatRequest) (HeartbeatResponse, error) {
	var out HeartbeatResponse
	if err := c.post(ctx, "/node/heartbeat", nodeToken, req, &out); err != nil {
		return HeartbeatResponse{}, err
	}
	return out, nil
}

func ApplyClaim(cfg Config, claim ClaimResponse, path string) (Config, error) {
	next := cfg
	next.NodeID = claim.NodeID
	next.NodeToken = claim.NodeToken
	next.UpstreamToken = claim.UpstreamToken
	next.Profiles = append([]ModelProfile(nil), claim.Profiles...)
	next.RuntimeVersions = mergeRuntimeVersions(next.RuntimeVersions, claim.DesiredRuntimeVersions)
	activeProfiles := activeDesiredProfiles(claim.Profiles)
	if len(activeProfiles) > 0 {
		next.ActiveProfileIDs = profileIDs(activeProfiles)
		next.PublicModels = profileAliases(activeProfiles)
	} else if before, ok := SelectedProfile(cfg); ok && before.Runtime == "strata" {
		next.ActiveProfileIDs = nil
		next.PublicModels = nil
		next.RuntimeModel = ""
	}
	if selected, ok := SelectedProfile(next); ok {
		next.RuntimeModel = selected.UpstreamModel
	}
	next.SetupToken = ""
	if err := SaveConfig(path, next); err != nil {
		return Config{}, err
	}
	return next, nil
}

func ApplyDesiredRuntimeVersions(cfg Config, desired RuntimeBinaryVersions, path string) (Config, bool, error) {
	next := cfg
	next.RuntimeVersions = mergeRuntimeVersions(next.RuntimeVersions, desired)
	if reflect.DeepEqual(cfg.RuntimeVersions, next.RuntimeVersions) {
		return cfg, false, nil
	}
	if err := SaveConfig(path, next); err != nil {
		return Config{}, false, err
	}
	return next, true, nil
}

func ApplyDesiredProfiles(cfg Config, desired []ModelProfile, path string) (Config, bool, bool, error) {
	return ApplyDesiredProfilesForRuntime(cfg, desired, path, "")
}

// ApplyDesiredProfilesForRuntime also treats an explicit empty assignment as
// withdrawal while Strata still owns the runtime, even if a pending switch has
// already persisted a legacy target. A nil directive never withdraws profiles.
func ApplyDesiredProfilesForRuntime(cfg Config, desired []ModelProfile, path, currentRuntime string) (Config, bool, bool, error) {
	before, hadBefore := SelectedProfile(cfg)
	strataWithdrawal := hadBefore && before.Runtime == "strata"
	if len(desired) == 0 {
		if desired == nil || (!strataWithdrawal && currentRuntime != "strata") {
			return cfg, false, false, nil
		}
		strataWithdrawal = true
	}
	next := cfg
	next.Profiles = append([]ModelProfile(nil), desired...)
	activeProfiles := activeDesiredProfiles(desired)
	if len(activeProfiles) > 0 {
		next.ActiveProfileIDs = profileIDs(activeProfiles)
		next.PublicModels = profileAliases(activeProfiles)
	} else if strataWithdrawal {
		next.ActiveProfileIDs = nil
		next.PublicModels = nil
		next.RuntimeModel = ""
	}
	if selected, ok := SelectedProfile(next); ok {
		next.RuntimeModel = selected.UpstreamModel
	}
	changed := !reflect.DeepEqual(cfg.Profiles, next.Profiles) || !reflect.DeepEqual(cfg.ActiveProfileIDs, next.ActiveProfileIDs) || !reflect.DeepEqual(cfg.PublicModels, next.PublicModels) || cfg.RuntimeModel != next.RuntimeModel
	if !changed {
		return cfg, false, false, nil
	}
	if err := SaveConfig(path, next); err != nil {
		return Config{}, false, false, err
	}
	after, hasAfter := SelectedProfile(next)
	restart := hadBefore != hasAfter || (hadBefore && hasAfter && !reflect.DeepEqual(before, after))
	return next, true, restart, nil
}

func mergeRuntimeVersions(current RuntimeBinaryVersions, desired RuntimeBinaryVersions) RuntimeBinaryVersions {
	next := current
	if desired.MeshLLM != "" {
		next.MeshLLM = desired.MeshLLM
	}
	if desired.LlamaCpp != "" {
		next.LlamaCpp = desired.LlamaCpp
	}
	if desired.Vllm != "" {
		next.Vllm = desired.Vllm
	}
	if desired.Strata != "" {
		next.Strata = desired.Strata
	}
	// The repository override follows the router's word exactly: a present value
	// adopts it, an absent one resets to upstream, so a fleet can switch source
	// repos in both directions without touching nodes.
	next.MeshLLMRepository = desired.MeshLLMRepository
	return next
}

func activeDesiredProfiles(profiles []ModelProfile) []ModelProfile {
	active := make([]ModelProfile, 0, len(profiles))
	for _, profile := range profiles {
		if profile.Active {
			active = append(active, profile)
		}
	}
	return active
}

func profileIDs(profiles []ModelProfile) []string {
	ids := make([]string, 0, len(profiles))
	for _, profile := range profiles {
		ids = append(ids, profile.ID)
	}
	return ids
}

func profileAliases(profiles []ModelProfile) []string {
	seen := map[string]bool{}
	aliases := []string{}
	for _, profile := range profiles {
		for _, alias := range profile.PublicAliases {
			if !seen[alias] {
				seen[alias] = true
				aliases = append(aliases, alias)
			}
		}
	}
	return aliases
}

// HeartbeatIdentity carries the values resent in every heartbeat request:
// the node's current mesh id and invite token as last captured from the
// MeshLLM console, plus the compiled-in agent version. Resending every tick
// keeps token delivery idempotent so the router can upsert on change.
type HeartbeatIdentity struct {
	MeshID       string
	MeshToken    string
	AgentVersion string
	ReloadNonce  string
}

func HeartbeatFromConfig(cfg Config, metrics NodeMetrics, inFlight int, identity HeartbeatIdentity) HeartbeatRequest {
	runtimeKind := "meshllm"
	if profile, ok := SelectedProfile(cfg); ok && profile.Runtime != "" {
		runtimeKind = profile.Runtime
	}
	return HeartbeatRequest{
		NodeID:             cfg.NodeID,
		DisplayName:        cfg.DisplayName,
		MeshIP:             cfg.MeshIP,
		InferencePort:      cfg.InferencePort,
		LocalDashboardPort: 17777,
		Status:             "online",
		PublicModels:       append([]string{}, cfg.PublicModels...),
		ActiveProfileIDs:   append([]string{}, cfg.ActiveProfileIDs...),
		Capacity:           cfg.Capacity,
		InFlight:           inFlight,
		Runtime:            runtimeKind,
		RuntimeModel:       metrics.LoadedModel,
		MeshID:             identity.MeshID,
		MeshToken:          identity.MeshToken,
		AgentVersion:       identity.AgentVersion,
		ReloadNonce:        identity.ReloadNonce,
		Metrics:            metrics,
	}
}

func (c Client) post(ctx context.Context, path string, token string, req any, out any) error {
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.RouterURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("content-type", "application/json")
	httpReq.Header.Set("authorization", "Bearer "+token)
	resp, err := client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("router returned %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

const ClientAnchors = "REQ-NODE-002 REQ-RUN-003 REQ-RUN-006"
