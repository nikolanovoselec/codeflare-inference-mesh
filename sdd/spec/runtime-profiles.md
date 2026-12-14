# Runtime Profiles

This domain covers stable aliases, concrete model profiles, profile rollout, managed MeshLLM runtime behavior, private mesh formation, and split serving.

---

### REQ-RUN-001: Stable public model

**Intent:** AI Gateway and clients target one stable public model id per mesh while the router changes which concrete local model actually serves behind it. Each mesh's stable id is the first public alias of every profile assigned to that mesh, and the per-mesh single-active invariant leaves exactly one owner, so switching a mesh's active model never changes the Gateway route or the public model name that mesh's clients call.

**Applies To:** Client

**Acceptance Criteria:**

1. The router exposes one stable public model id per mesh: `codeflare-mesh` for the default mesh and `codeflare-mesh-<mesh>` for every other mesh, carried as the leading alias by that mesh's profiles and pinned as that mesh's AI Gateway route and forwarded model. <!-- @impl: packages/router-worker/src/profiles.ts::STABLE_PUBLIC_MODEL = codeflare-mesh --> <!-- @impl: packages/router-worker/src/meshes.ts::meshAliasFor --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-001 exposes one stable public model constant carried as a shared alias by every profile) --> <!-- @test: packages/router-worker/src/meshes.test.ts (REQ-RUN-016 meshAliasFor pins default and derives per-mesh aliases) --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-GWY-003 gateway sync pins route and model to codeflare-mesh regardless of request body) -->
2. The provider model-listing surface returns the stable public model id `codeflare-mesh`. <!-- @impl: packages/router-worker/src/handlers/inference.ts::handleModels --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-001 REQ-RUN-002 exposes seeded public model aliases through the provider API) -->
3. A chat request for a mesh's stable id resolves to that mesh's single active serving model, because that mesh's profiles carry the alias and per-mesh single-active leaves exactly one owner. <!-- @impl: packages/router-worker/src/store.ts::getProfileByPublicModel --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-001 the stable public model codeflare-mesh resolves to whichever model is active) -->
4. The resolved request is rewritten to the active model's upstream model name before node forwarding. <!-- @impl: packages/router-worker/src/handlers/inference.ts::handleChat --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-002 REQ-SCH-002 REQ-OBS-001 forwards the rewritten chat request to the selected node and streams the response) -->
5. Switching which model is active in a mesh never changes that mesh's Gateway dynamic route name or stable public model id. <!-- @impl: packages/router-worker/src/profiles.ts::STABLE_PUBLIC_MODEL --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-001 the stable public model codeflare-mesh resolves to whichever model is active) --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-GWY-003 gateway sync pins route and model to codeflare-mesh regardless of request body) -->
6. A request for `codeflare-mesh` while no model is active returns an OpenAI-style model-not-found error. <!-- @impl: packages/router-worker/src/handlers/inference.ts::handleChat --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-001 a chat for codeflare-mesh with no active model returns model-not-found) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth)

**Priority:** P0

**Dependencies:** [REQ-GWY-001](gateway.md#req-gwy-001-gateway-custom-provider)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-002: Default model profiles

**Intent:** A fresh deployment needs one resolved starter model so install and Gateway validation never stall on model selection: a small active smoke-test profile verifies inference end-to-end on a cheap model before an admin onboards the target model. The starter is seeded exactly once and is an ordinary deletable profile afterwards, so the catalog belongs to the operator, not the ship image.

**Applies To:** Admin

**Acceptance Criteria:**

1. The shipped catalog is exactly one profile: `mesh-smoke-qwen25-1.5b`, active with display name `Qwen2.5 Coder 1.5B`, rollout percent `100`, aliases `codeflare-mesh`, `mesh-smoke`, and `smoke-test`, model ref `unsloth/Qwen2.5-Coder-1.5B-Instruct-GGUF:Q4_K_M`, split disabled, mesh bind port `4320`, and default-mesh membership. <!-- @impl: packages/router-worker/src/profiles.ts::DEFAULT_MODEL_PROFILES --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-002 ships only the starter profile and seeds it exactly once) --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-002 seeds the smoke starter with contract values and leaves stored legacy rows intact) -->
2. The starter is seeded only while the seeding marker is absent; existing rows are never refreshed or retired, and a deleted starter never re-seeds. <!-- @impl: packages/router-worker/src/store.ts::seedDefaultProfiles --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-002 ships only the starter profile and seeds it exactly once) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-API-008 REQ-RUN-012 deletes the switched-off starter like any other model and it never re-seeds) -->
3. When an active non-default profile already owns a starter alias at first seed, the starter arrives inactive so the alias keeps a single active owner. <!-- @impl: packages/router-worker/src/store.ts::seedDefaultActivation --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-002 first seed yields an inactive starter when an active custom already owns its alias) --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-009 preserves active llama.cpp custom profiles during first seeding) -->
4. A profile definition enumerates a display name, public aliases, upstream model name, source mode `meshllm-ref`, context limit (`0` = Auto), runtime `meshllm` settings (model ref, split, mandatory bind port, optional max VRAM, and the runtime tunables), profile version, rollout percent, and active flag. <!-- @impl: packages/router-worker/src/profiles.ts::PROFILE_ANCHORS --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-002 exposes profile source modes and meshllm contract values) -->
5. Each default profile's upstream model name is the verbatim `/v1/models` id MeshLLM reports for its model ref. <!-- @impl: packages/router-worker/src/profiles.ts::PROFILE_ANCHORS --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-002 exposes profile source modes and meshllm contract values) -->
6. The MeshLLM runtime tunables: parallel lanes, KV cache types, prefill batch, micro-batch, flash attention, max output tokens, reasoning, forced tool-call emulation, staged transport (wire precision, prefill pacing, prefill chunk size), and prefix cache (enable, payload mode, max entries, shared-prefix tuning) — optional, Auto/native when omitted. <!-- @impl: packages/router-worker/src/profiles.ts::MESHLLM_TUNABLE_DEFAULTS --> <!-- @impl: packages/router-worker/src/profiles.ts::meshllmPayloadMode --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-002 persists per-model runtime tunables and clears them back to Auto) --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-002 a new model ships with input caching enabled and multi-lane by default) -->
7. A config update can clear a previously set tunable back to Auto. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveMeshllmTunables --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-002 persists per-model runtime tunables and clears them back to Auto) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries), [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases)

**Priority:** P0

**Dependencies:** [REQ-RUN-001](#req-run-001-stable-public-model)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-009: Profile seeding and activation exclusivity

**Intent:** Seeding happens exactly once so the catalog belongs to the operator afterwards, and activation is single-active per mesh: each mesh serves at most one model at a time while alias-disjoint active models in other meshes stay untouched, and no public alias ever has two active owners.

**Applies To:** Admin

**Acceptance Criteria:**

1. Seeding writes the starter only while the seeding marker is absent and never resurrects or refreshes stored rows afterwards. <!-- @impl: packages/router-worker/src/store.ts::seedDefaultProfiles --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-009 seeds the starter exactly once and never resurrects or refreshes rows) -->
2. A first seed against a store that already holds an active alias-owning profile leaves that profile the active owner. <!-- @impl: packages/router-worker/src/store.ts::seedDefaultActivation --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-009 preserves active llama.cpp custom profiles during first seeding) -->
3. `POST /admin/profiles/activate` activates the target profile and atomically deactivates the other active profiles in its mesh, so each mesh serves at most one model. <!-- @impl: packages/router-worker/src/store.ts::setActiveProfile --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-009 activation is single-active) -->
4. Activation also deactivates any alias-overlapping active profile in another mesh, so a public alias never has two active owners. <!-- @impl: packages/router-worker/src/store.ts::setActiveProfile --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-016 activation deactivates only same-mesh and alias-overlapping actives) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-016: D1 activation displaces cross-mesh alias overlaps and same-mesh actives but preserves disjoint actives) -->
5. Activating a model in one mesh leaves another mesh's alias-disjoint active model active. <!-- @impl: packages/router-worker/src/store.ts::setActiveProfile --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-016 activation deactivates only same-mesh and alias-overlapping actives) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-016: D1 concurrent activations preserve exclusivity without losing disjoint mesh actives) -->
6. Activation, disabling, and displacement preserve Strata's latest committed settings and model pin even when a profile edit overlaps rollout. <!-- @impl: packages/router-worker/src/store.ts::setActiveProfile --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-026: D1 %s preserves a newer Strata pin and settings) -->
7. A stale settings edit cannot restore old rollout or undo displacement. <!-- @impl: packages/router-worker/src/store.ts::setActiveProfile --> <!-- @impl: packages/router-worker/src/store.ts::setProfileIfCurrent --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-009: delayed legacy settings cannot restore rollout after Strata displaces the active model) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries), [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases)

**Priority:** P0

**Dependencies:** [REQ-RUN-002](#req-run-002-default-model-profiles)

**Verification:** Automated: [Profile seeding and activation](../../packages/router-worker/src/router-runtime.test.ts), [Activation selection](../../packages/router-worker/src/store.test.ts), [Strata rollout](../../packages/router-worker/src/router-meshes.test.ts)

**Status:** Implemented

---

### REQ-RUN-003: Managed MeshLLM runtime

**Intent:** The node agent renders one deterministic `mesh-llm serve` command from the selected profile so nodes are prepared consistently. MeshLLM owns model acquisition and embeds its inference runtime, so the rendered argv passes model references verbatim and the agent never manages model files itself.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The agent renders `mesh-llm serve` as an exact argument list with `--model <model ref>`, `--split` only for split profiles, `--headless`, `--mesh-discovery-mode nostr`, `--disable-iroh-relays`, `--mesh-name codeflare-<profileId>-r<rotation>`, `--bind-ip <MeshIP>`, `--log-format json`, and one `--nostr-relay <url>` per operator-configured relay. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN003RendererContract) -->
2. The rendered argv sets `--bind-ip` to the node's Mesh IP, `--bind-port` to the profile's mandatory mesh bind port, and `--port`/`--console` to node-local agent config values (defaults `9337`/`3131`). <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN003RendererContract) -->
3. `--max-vram` is rendered only when the profile sets a VRAM cap, and `--llama-flavor` only from hardware detection or an agent config override. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN003RendererContract) -->
4. Rendered argv never contains `--publish`, `--listen-all`, `--auto`, or `--discover`. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN003RendererForbidsPublicDiscoveryFlags) -->
5. Profiles carry the single source mode `meshllm-ref`; the agent passes the model ref to MeshLLM verbatim and never downloads or checksums model files itself. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN003RendererContract) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-NODE-002](node-agent.md#req-node-002-node-claim-and-heartbeat), [REQ-RUN-002](#req-run-002-default-model-profiles)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-014: MeshLLM runtime configuration and versioning

**Intent:** The agent must render optional MeshLLM configuration, install the selected MeshLLM binary version, and restart when saved launch inputs change.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. When a profile sets supported tunables, the agent writes a per-profile MeshLLM config file under the model-fit, throughput, and request-defaults tables. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::MeshLLMConfigTOML --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN014ContextLimitConfigRendering) -->
2. The staged-transport table renders explicit wire-precision, prefill-pacing, and chunk-size tunables; unset values resolve to the WARP-optimized defaults on split profiles (`activation_wire_dtype = "q8"`, `prefill_chunking = "adaptive-ramp"`) — the stage lane rides the WARP overlay, never LAN. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::MeshLLMConfigTOML --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN014SplitProfilesRenderWarpTransportDefaults) -->
3. Unset configuration values are omitted so MeshLLM auto-plans them; a single-node profile that sets nothing writes no config file, while a split profile always writes one carrying the staged-transport defaults, whose config-owned model entry replaces the `--model` argv flag. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::MeshLLMConfigTOML --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN014ContextLimitConfigRendering) -->
4. The MeshLLM binary version is selected from router-delivered runtime settings and installed by the agent before launch. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::EnsureMeshLLMVersion --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQRUN014SelectedMeshLLMVersionDownloadsChecksumSidecar) -->
5. Changes to selected-profile launch inputs request a runtime restart even when the profile ID and version are unchanged. <!-- @impl: packages/node-agent/internal/agent/client.go::ApplyDesiredProfiles --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_state.go::profileKey --> <!-- @test: packages/node-agent/internal/agent/agent_runtime_test.go (TestREQRUN014DesiredProfileContentChangeRestartsRuntime) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN014ProfileContentChangeRestartsWithUpdatedRenderInput) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-RUN-003](#req-run-003-managed-meshllm-runtime), [REQ-NODE-013](node-agent.md#req-node-013-runtime-binary-bootstrap)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-010: MeshLLM process lifecycle

**Intent:** The node agent supervises one managed `mesh-llm` process end to end: it applies desired profile state from heartbeats, launches only the provisioned binary, keeps the runtime environment controlled, and stops the process gracefully before escalating.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The agent can fetch desired model profile state from the heartbeat response. <!-- @impl: packages/node-agent/internal/agent/client.go::ApplyDesiredProfiles --> <!-- @test: packages/node-agent/internal/agent/agent_runtime_test.go (TestREQRUN003HeartbeatDesiredProfilesUpdateConfig) -->
2. The runtime process inherits the agent service environment, always sets `MESH_LLM_NO_SELF_UPDATE=1`, and adds `MESH_FORCE_TOOL_EMULATION=1` when the profile forces tool-call emulation. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::MeshLLMEnv --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN010RuntimeEnvInheritsServiceEnvAndDisablesSelfUpdate) --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN010MeshLLMEnvAppendsNoSelfUpdate) -->
3. The agent stops the runtime with SIGTERM first and escalates to kill only after a grace period. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN010StopSendsSIGTERMBeforeKill) -->
4. The agent launches the `mesh-llm` binary provisioned per REQ-NODE-013; a missing or failed install surfaces as a dependency-missing error instead of a runtime start. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN010MissingBinaryReportsDependencyMissing) -->
5. When the selected profile changes, the agent preempts an in-flight download or start of a now-deselected profile and switches to the newly selected profile without requiring a manual restart. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::beginRuntimeProfileRestart --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN010PreemptsDeselectedInflightDownload) -->

6. Each heartbeat reconciles a mismatch between two managed runtime kinds through the cross-runtime switch path. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::runtimeKindMismatch --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::beginRuntimeProfileRestart --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN010RuntimeKindMismatchSelfHealsEachHeartbeat) -->
7. A runtime stop/restart attempt is timeout-bounded, releases the restart latch, marks failure on timeout, and allows later heartbeat retry. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::finishProfileRestart --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::restartCtx --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN010RestartLatchReleasedWhenRuntimeHangs) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-RUN-003](#req-run-003-managed-meshllm-runtime), [REQ-NODE-002](node-agent.md#req-node-002-node-claim-and-heartbeat), [REQ-NODE-013](node-agent.md#req-node-013-runtime-binary-bootstrap)

**Verification:** Automated: [Runtime reconciliation](../../packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go), [MeshLLM lifecycle](../../packages/node-agent/internal/agent/meshllm_manager_test.go)

**Status:** Implemented

---

### REQ-RUN-005: Runtime readiness and status reporting

**Intent:** Managed runtimes should only look schedulable after MeshLLM is actually serving the requested model, and status surfaces must describe the live runtime state honestly.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The agent reports a managed profile loaded only when the MeshLLM console `/api/status` responds and the profile's upstream model name appears among the ids parsed from the node's own `/v1/models` response; a 2xx response without the parsed id is not ready. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @impl: packages/node-agent/internal/agent/meshllm_status.go::ParseMeshLLMStatus --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN005ReadinessRequiresUpstreamModelInOwnModels) -->
2. While the console reports `node_state` `loading`, the readiness deadline extends instead of marking the runtime failed. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN005LoadingStateExtendsReadinessDeadline) -->
3. Dashboard start requests return after launch while readiness continues outside the request deadline. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/internal/agent/agent_runtime_test.go (TestREQRUN005RuntimeStartDoesNotUseDashboardRequestDeadline) -->
4. Child-process exit before readiness marks the runtime failed. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN005MeshLLMReadinessFailsWhenProcessExits) -->
5. Readiness-deadline failures retry on the next create directive, and stuck split states self-heal once unless serving/stage evidence is already present. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/service_loop.go::serviceLoop --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN005LoadingStateExtendsReadinessDeadline) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN005WaitingForPeersSelfHealsWithOneRestart) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN005ModelSizeUnknownSelfHealsOnlyWhenNotServing) -->
6. The agent drains and stops the runtime before shutdown, update, or profile switch. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/main.go::runService --> <!-- @test: packages/node-agent/internal/agent/agent_runtime_test.go (TestREQRUN005RuntimeManagerUsesProcessLifetimeContext) -->
7. The agent reports runtime state, loaded model, active profile ID/version, mesh membership state, and dependency-missing errors on heartbeat/dashboard status; it includes the MeshLLM version only when established by runtime or installer evidence. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_metrics.go::runtimeMetrics --> <!-- @impl: packages/node-agent/internal/agent/metrics.go::RuntimeMetricsWithError --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN005RuntimeMetricsMarksLaunchedProfileLoaded) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN005RuntimeMetricsMarksReadySelectedProfileLoaded) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN005RuntimeMetricsReportsActualLoadedProfile) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN005RuntimeRestartMarksPendingProfileNotReady) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE013HeartbeatUsesProvisionedLegacyVersion) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-RUN-003](#req-run-003-managed-meshllm-runtime)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-004: Profile rollout

**Intent:** Model changes must be staged so nodes prepare a new MeshLLM mesh profile before the public alias switches traffic to it.

**Applies To:** Admin

**Acceptance Criteria:**

1. Profile updates increment the profile version. <!-- @impl: packages/router-worker/src/profiles.ts::PROFILE_ANCHORS --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-004 updates profile rollout as versioned configuration) -->
2. Claim responses can ask compatible nodes to prepare desired profiles before first runtime start. <!-- @impl: packages/node-agent/internal/agent/client.go::ApplyClaim --> <!-- @test: packages/node-agent/internal/agent/agent_runtime_test.go (TestREQRUN003ClaimAppliesDesiredProfilesBeforeRuntimeStart) -->
3. Heartbeat responses can ask compatible nodes to prepare desired profiles before alias activation. <!-- @impl: packages/router-worker/src/profiles.ts::PROFILE_ANCHORS --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-004 updates profile rollout as versioned configuration) -->
4. Nodes report ready profiles with profile ID, version, loaded model, and runtime state. <!-- @impl: packages/router-worker/src/handlers/status.ts::handleAdminStatus --> <!-- @test: packages/router-worker/src/router-admin-domains.test.ts (REQ-ADM-002 REQ-OBS-002 returns redacted machine-readable admin status and REQ-RUN-004 reports profile readiness in admin status) -->
5. The Admin can see which active profiles have ready, downloading, or failed nodes before changing rollout. <!-- @impl: packages/router-worker/src/handlers/status.ts::handleAdminStatus --> <!-- @test: packages/router-worker/src/router-admin-domains.test.ts (REQ-ADM-002 REQ-OBS-002 returns redacted machine-readable admin status and REQ-RUN-004 reports profile readiness in admin status) -->
6. Desired profile downloads and restarts do not hold the heartbeat config lock. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/service_loop.go::heartbeatLoop --> <!-- @test: packages/node-agent/internal/agent/agent_runtime_test.go (TestREQRUN003HeartbeatDesiredProfilesUpdateConfig) -->
7. The previous profile remains available as a rollback target until the Admin removes it. <!-- @impl: packages/router-worker/src/profiles.ts::PROFILE_ANCHORS --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-004 updates profile rollout as versioned configuration) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases)

**Priority:** P1

**Dependencies:** [REQ-RUN-001](#req-run-001-stable-public-model), [REQ-RUN-003](#req-run-003-managed-meshllm-runtime), [REQ-RUN-005](#req-run-005-runtime-readiness-and-status-reporting)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-006: Private mesh formation

**Intent:** Nodes serving the same MeshLLM profile must form one private mesh with no public discovery, relay, or STUN egress, over WARP unicast where multicast discovery cannot work. The agent acts only on router directives: it defers launch until told to create or join, reports its own invite token, and reforms the mesh when the router's directive changes.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. On `wait` the agent reports the runtime starting without launching `mesh-llm`; on `join` it renders one `--join <token>` argument per distributed token. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN006WaitDefersLaunchAndJoinRendersTokens) -->
2. The agent includes its current invite token and mesh id, read from the console status, in every heartbeat request. <!-- @impl: packages/node-agent/internal/agent/client.go::ClientAnchors --> <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManagerAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_runtime_test.go (TestREQRUN006HeartbeatCarriesMeshTokenAndMeshId) --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN006PollStatusCapturesTokenAndMeshID) -->
3. The agent drains and restarts when rotation, mesh id, late join-token, or create-vs-join directive changes require a fresh mesh process. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN006RestartTriggersDrainAndRelaunch) --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN006TokenlessStartupRestartsWhenJoinArrivesBeforeMeshID) -->
4. Rendered mesh transport always binds `--bind-ip` to the node's Mesh IP so peers dial each other over the WARP overlay, and `--disable-iroh-relays` removes any public relay/STUN fallback so iroh data stays private; `nostr` discovery carries rendezvous metadata only, never inference. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN006BindsMeshIPSoTokensEmbedDialableAddresses) -->
5. The agent runs at most one `mesh-llm` process; when several active MeshLLM profiles apply to a node, the first active profile is selected. <!-- @impl: packages/node-agent/internal/agent/runtime.go::SelectedProfile --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN006SingleProcessSelectsFirstActiveProfile) -->
6. Draining waits for local proxy and MeshLLM console in-flight counters until the drain timeout, then proceeds with operator-driven restarts. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_state.go::waitForDrain --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::restartRuntimeForSelectedProfile --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN006DrainWaitsForMeshLLMConsoleInflight) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN010ProfileRestartContinuesAfterStaleDrainCounter) -->
7. The tracked mesh id mirrors only the current process and resets with invite token and readiness on each new launch. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN006PollStatusClearsStaleMeshIDWhenConsoleReportsNone) --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN006StartClearsStaleMeshIdentity) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries), [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth)

**Priority:** P1

**Dependencies:** [REQ-RUN-003](#req-run-003-managed-meshllm-runtime), [REQ-NODE-002](node-agent.md#req-node-002-node-claim-and-heartbeat), [REQ-RUN-008](#req-run-008-router-mesh-membership-authority)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-008: Router mesh membership authority

**Intent:** The router is the mesh membership authority: it elects the seed node, accepts current invites from eligible members, and distributes eligible peer invites so mesh membership converges toward router state.

**Applies To:** Admin

**Acceptance Criteria:**

1. When an active MeshLLM profile has no recorded seed, the router records the first seed-eligible heartbeating node with a store-if-absent write serialized through the registry Durable Object; eligibility requires a fresh heartbeat, runtime `meshllm`, and an active profile, not API readiness. <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> <!-- @test: packages/router-worker/src/mesh-state.test.ts (REQ-RUN-008 elects the first seed-eligible heartbeater with a store-if-absent write) -->
2. The elected seed receives `create` for the current rotation even after its invite lands. An eligible non-seed heartbeat receives `join` with the mesh ID and eligible peer invites, or `wait` when no peer invite is available. <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> <!-- @test: packages/router-worker/src/mesh-state.test.ts (REQ-RUN-008 returns create to the seed and wait then join with live tokens to peers) -->
3. A current, eligible MeshLLM heartbeat can publish changed invite-token and mesh-ID values for its profile. Lease renewal does not require invite publication. <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> <!-- @test: packages/router-worker/src/mesh-state.test.ts (REQ-RUN-008 upserts reported invite tokens into the profile token set) --> <!-- @impl: packages/router-worker/src/store.ts::putMeshStateIfCurrent --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-SEC-006 a revoked legacy credential cannot publish at the encrypted write boundary) -->
4. An elected seed that reports no invite token within four heartbeat intervals expires, clearing the whole rotation's mesh state (seed, mesh id, and tokens) before election reruns. <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> <!-- @test: packages/router-worker/src/mesh-state.test.ts (REQ-RUN-008 clears a seed that reports no token within four heartbeat intervals and re-elects) --> <!-- @test: packages/router-worker/src/mesh-state.test.ts (REQ-RUN-008 seed expiry clears the whole rotation including stale mesh id and foreign tokens) -->
5. Token entries are removed when their node is revoked or offline more than 24 hours; an empty token set with no live seed clears mesh state, preserves the rotation counter, and re-elects on the next heartbeat. <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> <!-- @test: packages/router-worker/src/mesh-state.test.ts (REQ-RUN-008 prunes revoked and stale tokens and re-elects when the set empties) -->
6. A node is never handed its own invite token as a join target; it joins only on invite tokens reported by other nodes. <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> <!-- @test: packages/router-worker/src/mesh-state.test.ts (REQ-RUN-008 re-elects a node holding only its own token instead of joining it to itself) -->
7. An eligible node's sole self-token does not block seed election when there is no live seed. The router re-elects the node to create, not join. <!-- @impl: packages/router-worker/src/mesh-state.ts::electSeedIfAbsent --> <!-- @impl: packages/router-worker/src/mesh-state.ts::meshBootstrapFor --> <!-- @test: packages/router-worker/src/mesh-state.test.ts (REQ-RUN-008 re-elects a node holding only its own token instead of joining it to itself) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries), [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth)

**Priority:** P1

**Dependencies:** [REQ-NODE-002](node-agent.md#req-node-002-node-claim-and-heartbeat), [REQ-SEC-006](security.md#req-sec-006-mesh-token-lifecycle)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-007: Split serving via layer packages

**Intent:** Models larger than one node's VRAM are served across nodes through MeshLLM layer packages. MeshLLM owns layer placement and stage readiness; the router treats a split profile like any other profile and stays fail-closed until the whole pipeline is ready.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. Every serving node of a split profile renders `--model <layer-package ref>` and `--split`; joining nodes add `--join` tokens and never render a bare join without the model and split flags. <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQRUN007SplitProfilesRenderModelAndSplitOnEveryNode) -->
2. The agent derives mesh role `coordinator` when the node owns stage 0 in console status, `serving-peer` when it owns any other stage even if MeshLLM's raw node state is standby, else `serving-peer` or `api-client` from the node state. <!-- @impl: packages/node-agent/internal/agent/meshllm_status.go::ParseMeshLLMStatus --> <!-- @test: packages/node-agent/internal/agent/meshllm_status_test.go (TestREQRUN007DerivesCoordinatorFromStageZeroOwnership) -->
3. A split profile reports loaded only when the full model id appears in the node's `/v1/models`, which MeshLLM populates only after every stage is ready. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQRUN007SplitReadinessGatedOnFullModelId) -->
4. A profile version bump on an active split profile drains and restarts every serving node, interrupting the whole mesh until all stages reload; split rollout is a mesh-wide outage, not a rolling update. <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::MeshLLMManager --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN007VersionBumpRestartsEverySplitServingNode) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries), [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases)

**Priority:** P1

**Dependencies:** [REQ-RUN-002](#req-run-002-default-model-profiles), [REQ-RUN-005](#req-run-005-runtime-readiness-and-status-reporting), [REQ-RUN-006](#req-run-006-private-mesh-formation)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-011: Custom model onboarding

**Intent:** Operators must be able to add a model beyond the seeded profiles by supplying a model reference, serving mode, and runtime. MeshLLM models can be single-node or split; llama.cpp models are direct single-node profiles for cache-local coding sessions. The router creates a new inactive profile that joins the model catalog and becomes available for rollout and activation without redeploying the Worker.

**Applies To:** Admin

**Acceptance Criteria:**

1. `POST /admin/profiles/add` with a non-empty model reference and serving mode `single` creates a new profile carrying the `codeflare-mesh` shared alias with `split` false, `active` false, and `rolloutPercent` zero. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @impl: packages/router-worker/src/profiles.ts::buildCustomProfile --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-011 adds a single-machine model as an inactive profile carrying the stable alias) -->

2. Serving mode `split` creates the profile with `split` true and is otherwise the same inactive shape. <!-- @impl: packages/router-worker/src/profiles.ts::buildCustomProfile --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-011 adds a split model as a profile with split enabled) -->

3. The new profile identifier is derived from the model reference and mode and must be unique; a reference that would collide with an existing profile is rejected without overwriting it. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-011 derives a unique profile id and refuses a duplicate model) --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-011 single and split of the same model create distinct profiles) -->

4. A missing or blank model reference is rejected with status 400 and creates no profile. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-011 rejects a blank model reference) -->

5. An added profile serves only after the existing activation path makes it active, using [the shared activation rules](#req-run-009-profile-seeding-and-activation-exclusivity). <!-- @impl: packages/router-worker/src/store.ts::setActiveProfile --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-011 activating an added model deactivates the previously active profile) -->

6. Adding a model requires admin authentication. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-011 requires admin authentication to add a model) -->

7. A successful add records a profile-added audit event. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-011 records a profile-added audit event on a successful add) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth)

**Priority:** P2

**Dependencies:** [REQ-RUN-001](#req-run-001-stable-public-model), [REQ-RUN-002](#req-run-002-default-model-profiles), [REQ-RUN-007](#req-run-007-split-serving-via-layer-packages)

**Verification:** Automated: [Model onboarding](../../packages/router-worker/src/router-runtime.test.ts)

**Status:** Implemented

---

### REQ-RUN-013: Direct llama.cpp custom profiles

**Intent:** Operators must be able to add and tune direct llama.cpp profiles for single-node cache-local coding sessions while split serving remains MeshLLM-only.

**Applies To:** Admin

**Acceptance Criteria:**

1. `POST /admin/profiles/add` with runtime `llamacpp` and serving mode `single` creates an inactive direct profile with source mode `llamacpp-hf` and no MeshLLM split state. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @impl: packages/router-worker/src/profiles.ts::buildCustomProfile --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-013 adds a direct llama.cpp single model as an inactive profile) -->

2. New direct profiles apply the proven direct default tunables — catalogued on the profile-config API reference — and profiles stored before the unified-KV field normalize to unified KV on. <!-- @impl: packages/router-worker/src/profiles.ts::buildCustomProfile --> <!-- @impl: packages/router-worker/src/profiles.ts::normalizeModelProfile --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-013 adds a direct llama.cpp single model as an inactive profile) --> <!-- @test: packages/router-worker/src/router-admin-models.test.ts (REQ-ADM-021 configures direct llama.cpp settings through the admin profile config path) -->

3. Runtime `llamacpp` with serving mode `split` is rejected with status 400 and creates no direct profile. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @impl: packages/router-worker/src/profiles.ts::buildCustomProfile --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-013 rejects direct llama.cpp for split models) -->

4. The Admin UI model-add runtime selector posts the authenticated `runtime` field accepted by the Admin API, and split mode forces the selector back to `meshllm`. <!-- @impl: packages/router-worker/src/admin-ui-views.ts::addModelCard --> <!-- @impl: packages/router-worker/src/admin-ui-client.ts::ADMIN_UI_CLIENT_SCRIPT --> <!-- @test: packages/router-worker/src/router-observability.test.ts (REQ-OBS-012 REQ-RUN-013 keeps direct llama.cpp UI controls backed by admin API payloads) -->

5. A direct profile's Manage drawer exposes parallel slots (blank = Auto), a unified-KV toggle defaulting to on, GPU layers, KV cache, batch, micro-batch, flash attention, generation cap, prompt cache/reuse, and reasoning settings, and hides MeshLLM-only controls. <!-- @impl: packages/router-worker/src/client/drawers.ts::openModelDrawer --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (REQ-RUN-013 loads and saves direct llama.cpp runtime tunables from the model drawer) --> <!-- @test: packages/router-worker/src/router-observability.test.ts (REQ-OBS-012 REQ-RUN-013 keeps direct llama.cpp UI controls backed by admin API payloads) -->

6. Saving direct profile settings posts through `POST /admin/profiles/config` with a `llamacpp` settings block whose parallel and context-window fields accept their Auto sentinels or documented fixed ranges. <!-- @impl: packages/router-worker/src/admin-ui-client.ts::ADMIN_UI_CLIENT_SCRIPT --> <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (REQ-RUN-013 loads and saves direct llama.cpp runtime tunables from the model drawer) --> <!-- @test: packages/router-worker/src/router-admin-models.test.ts (REQ-ADM-021 configures direct llama.cpp settings through the admin profile config path) -->

7. Disabling unified KV together with Auto parallel is rejected with status 400. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings --> <!-- @test: packages/router-worker/src/router-admin-models.test.ts (REQ-ADM-021 configures direct llama.cpp settings through the admin profile config path) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-011](#req-run-011-custom-model-onboarding), [REQ-SCH-004](state-scheduling.md#req-sch-004-direct-session-affinity)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-015: Direct llama.cpp launch rendering

**Intent:** Direct llama.cpp profile settings saved by the control plane must become deterministic `llama-server` launch arguments on each node.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The node agent renders saved direct llama.cpp settings into `llama-server` launch arguments. <!-- @impl: packages/node-agent/internal/agent/llamacpp_manager.go::RenderLlamaCppArgs --> <!-- @test: packages/node-agent/internal/agent/llamacpp_manager_test.go (TestREQRUN015LlamaCppRenderArgsIncludesCacheAndAlias) -->

2. Rendered launch arguments enable unified KV (`--kv-unified`) unless the profile explicitly disables it (`--no-kv-unified`); Auto parallel passes through as `--parallel -1` and Auto context as `--ctx-size 0`, so llama-server plans slots itself and loads the model's native training context. <!-- @impl: packages/node-agent/internal/agent/llamacpp_manager.go::RenderLlamaCppArgs --> <!-- @test: packages/node-agent/internal/agent/llamacpp_manager_test.go (TestREQRUN015LlamaCppRenderArgsKVUnifiedAndAutoParallel) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_manager_test.go (TestREQRUN015LlamaCppRenderArgsAutoContext) -->

3. Disabling the multimodal projector renders its opt-out launch flag; enabled or absent settings preserve llama.cpp's default auto-load behavior. <!-- @impl: packages/node-agent/internal/agent/llamacpp_manager.go::RenderLlamaCppArgs --> <!-- @test: packages/node-agent/internal/agent/llamacpp_manager_test.go (TestREQRUN015LlamaCppRenderArgsNoMMProjOptOut) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-013](#req-run-013-direct-llamacpp-custom-profiles), [REQ-SCH-004](state-scheduling.md#req-sch-004-direct-session-affinity)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-018: Direct launch-source integrity

**Intent:** A direct profile's displayed model and effective Hugging Face launch source must remain one consistent operator choice.

**Applies To:** Admin

**Acceptance Criteria:**

1. Changing a direct profile's model reference re-derives its repository and optional quantization and removes a stale per-file override. <!-- @impl: packages/router-worker/src/profile-config.ts::configureLlamaCppProfile --> <!-- @impl: packages/router-worker/src/profiles.ts::parseLlamaCppModelRef --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-013 re-derives the launch source when the model reference is edited) -->
2. A save is refused when its effective repository or optional quantization differs from the model reference. <!-- @impl: packages/router-worker/src/profile-config.ts::configureLlamaCppProfile --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-013 refuses launch sources that cannot reconstruct the model reference) -->
3. Quantization tags ending in a period or containing whitespace are refused during creation and configuration. <!-- @impl: packages/router-worker/src/profiles.ts::llamaCppQuantError --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-013 refuses launch sources that cannot reconstruct the model reference) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-013 refuses a quant tag that resolves no file at creation) -->
4. The model drawer shows the effective launch source read-only before an operator saves changes. <!-- @impl: packages/router-worker/src/client/drawers.ts::openModelDrawer --> <!-- @test: packages/router-worker/src/router-observability.test.ts (REQ-OBS-012 REQ-RUN-013 keeps direct llama.cpp UI controls backed by admin API payloads) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-RUN-013](#req-run-013-direct-llamacpp-custom-profiles)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-019: Direct projector control

**Intent:** Operators must control multimodal-projector loading per direct profile without host-wide environment changes.

**Applies To:** Admin

**Acceptance Criteria:**

1. The model drawer exposes a per-profile projector toggle and saves its selected boolean state. <!-- @impl: packages/router-worker/src/client/drawers.ts::openModelDrawer --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (REQ-RUN-013 loads and saves direct llama.cpp runtime tunables from the model drawer) -->
2. The admin configuration API accepts the projector boolean, while null restores the default behavior. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings --> <!-- @impl: packages/node-agent/internal/agent/runtime.go::LlamaCppSettings --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-RUN-013 sets and clears the multimodal projector opt-out) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-013](#req-run-013-direct-llamacpp-custom-profiles), [REQ-RUN-015](#req-run-015-direct-llamacpp-launch-rendering)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-020: Automation projector control

**Intent:** Automation clients must control the same per-profile projector behavior as the admin console.

**Applies To:** Automation

**Acceptance Criteria:**

1. The automation model-configuration API accepts the projector boolean, while null restores llama.cpp's default projector auto-load. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings --> <!-- @impl: packages/node-agent/internal/agent/runtime.go::LlamaCppSettings --> <!-- @test: packages/router-worker/src/router-api-fleet.test.ts (REQ-API-005 REQ-RUN-020 configures direct llama.cpp settings over the automation API) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-015](#req-run-015-direct-llamacpp-launch-rendering), [REQ-RUN-019](#req-run-019-direct-projector-control)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-021: Direct vLLM custom profiles

**Intent:** Operators must be able to add, tune, and version direct vLLM profiles that serve a Hugging Face safetensors repository on a single CUDA node, with the same console and automation surfaces as the other runtimes, while split serving remains MeshLLM-only.

**Applies To:** Admin, Node Agent

**Acceptance Criteria:**

1. `POST /admin/profiles/add` and its automation twin with runtime `vllm` and serving mode `single` create an inactive direct profile with source mode `vllm-hf` whose reference is a bare Hugging Face repository. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @impl: packages/router-worker/src/handlers/models.ts::handleApiModelAdd --> <!-- @impl: packages/router-worker/src/profiles.ts::buildCustomProfile --> <!-- @test: packages/router-worker/src/router-admin-models.test.ts (REQ-RUN-021 adds and configures a direct vLLM profile through the admin paths) -->

2. A llama-style `:quant` file tag on a vLLM model reference is rejected with `400 invalid_model_ref` without creating or changing a profile. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @impl: packages/router-worker/src/handlers/models.ts::handleApiModelAdd --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-API-007 REQ-RUN-021 refuses a :quant reference for a vLLM model at creation) -->

3. Serving mode `split` with any non-MeshLLM runtime is rejected with `400 split_requires_meshllm`. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @impl: packages/router-worker/src/handlers/models.ts::handleApiModelAdd --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-API-007 rejects direct vLLM split model onboarding) -->

4. `POST /admin/profiles/config` and its automation twin validate a `vllm` block: max sequences integer ≥ 1, GPU memory fraction in (0, 1], dtype from vLLM's vocabulary, open quantization string, context window 0 (Auto) or ≥ 4096, bind port off the agent's reserved ports; invalid values return 400 without persisting. <!-- @impl: packages/router-worker/src/profile-config.ts::configureVllmProfile --> <!-- @impl: packages/router-worker/src/profile-config.ts::resolveVllmSettings --> <!-- @test: packages/router-worker/src/router-admin-models.test.ts (REQ-RUN-021 adds and configures a direct vLLM profile through the admin paths) -->

5. New-profile bind-port allocation scans every runtime's settings block — meshllm, llamacpp, and vllm — so profiles of different runtimes never collide on a node port. <!-- @impl: packages/router-worker/src/profiles.ts::buildCustomProfile --> <!-- @impl: packages/router-worker/src/profiles.ts::buildDuplicateProfile --> <!-- @test: packages/router-worker/src/router-admin-models.test.ts (REQ-RUN-021 advances new bind ports past every runtime block including vllm) -->

6. A stored vLLM profile round-trips normalization unchanged: the vllm arm precedes the unknown-runtime fallback, so a router rollback boundary is the only path that could repatriate it to meshllm. <!-- @impl: packages/router-worker/src/profiles.ts::normalizeModelProfile --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-021 round-trips a stored vllm profile without meshllm repatriation) -->

7. A chat request for a vLLM profile dispatches direct to a pinned eligible node with session affinity, rewrites the public alias to the profile's Hugging Face repository, and crosses the Worker-to-node credential boundary with only the upstream token. <!-- @impl: packages/router-worker/src/inference.ts::runDirectInference --> <!-- @impl: packages/router-worker/src/scheduler.ts::isDirectEligible --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RUN-021 dispatches a vllm profile direct with session affinity and the node credential boundary) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-011](#req-run-011-custom-model-onboarding), [REQ-RUN-013](#req-run-013-direct-llamacpp-custom-profiles), [REQ-SCH-004](state-scheduling.md#req-sch-004-direct-session-affinity)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-022: Direct vLLM launch rendering

**Intent:** Saved vLLM profile settings must become deterministic `vllm serve` launch arguments on the node, and the managed process must be judged ready only by its own OpenAI-compatible API.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The node agent renders saved vLLM settings into deterministic launch arguments: `serve <hfRepo>` with `--served-model-name`, the profile's bind port as `--port`, and a fixed context window as `--max-model-len`. <!-- @impl: packages/node-agent/internal/agent/vllm_manager.go::RenderVllmArgs --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmRenderArgsCoreContract) -->

2. Unset tunables are omitted from the argv entirely — Auto means vLLM's model-derived defaults rule, never a fabricated flag value. <!-- @impl: packages/node-agent/internal/agent/vllm_manager.go::RenderVllmArgs --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmRenderArgsOmitsUnsetTunables) -->

3. The manager reports kind `vllm`, launches the installed venv binary, and polls the runtime's own `/v1/models` for readiness: connection-refused counts as still loading under a generous first-load deadline, and the deadline passing or the process exiting first fails closed. <!-- @impl: packages/node-agent/internal/agent/vllm_manager.go::VllmManager --> <!-- @impl: packages/node-agent/internal/agent/vllm_manager.go::awaitReadiness --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmManagerIdentityAndTarget) --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmReadinessTreatsConnectionRefusedAsLoading) --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmReadinessDeadlineFailsClosed) --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmExitBeforeReadinessFailsRuntime) -->

4. The drain gate counts a direct vLLM runtime's in-flight work as its running plus waiting engine requests, so a profile switch drains the continuous-batch queue depth, not just active decodes. <!-- @impl: packages/node-agent/internal/agent/vllm_manager.go::Inflight --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmInflightCountsRunningAndWaiting) -->

5. The launched runtime's model and engine caches are pinned beneath the agent data directory, so disk accounting and cleanup cover vLLM downloads. <!-- @impl: packages/node-agent/internal/agent/vllm_manager.go::vllmRuntimeEnvFor --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmLaunchEnvPinsCachesUnderDataDir) -->

6. The launched runtime's process resolves binaries through the version venv. <!-- @impl: packages/node-agent/internal/agent/vllm_manager.go::vllmRuntimeEnvFor --> <!-- @test: packages/node-agent/internal/agent/vllm_manager_test.go (TestREQRUN022VllmLaunchEnvPinsCachesUnderDataDir) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-021](#req-run-021-direct-vllm-custom-profiles), [REQ-NODE-017](node-agent.md#req-node-017-vllm-runtime-bootstrap), [REQ-SEC-013](security.md#req-sec-013-vllm-api-exposure)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-023: Sampling parameter defaults

**Intent:** Every model must serve with tuned sampling defaults — temperature, top-p, top-k, min-p, presence penalty, and repetition penalty — even when neither the caller nor the operator configured them, and operators must be able to override each parameter per model from the console or the automation API, with the values taking effect across runtimes.

**Applies To:** Admin, Automation, Provider

**Acceptance Criteria:**

1. Each unset sampling parameter resolves from the profile's mode preset: thinking uses temperature 1.0, top-p 0.95, top-k 20, min-p 0, presence penalty 0, repetition penalty 1.0; instruct uses temperature 0.7, top-p 0.8, top-k 20, min-p 0, presence penalty 1.5, repetition penalty 1.0. <!-- @impl: packages/router-worker/src/sampling.ts::SAMPLING_PRESETS --> <!-- @test: packages/router-worker/src/sampling.test.ts (REQ-RUN-023 resolves instruct for non-reasoning profiles and thinking for reasoning-enabled ones) -->

2. A stored per-parameter override beats the preset field-wise. <!-- @impl: packages/router-worker/src/sampling.ts::effectiveSampling --> <!-- @test: packages/router-worker/src/sampling.test.ts (REQ-RUN-023 stored overrides beat the preset field-wise) -->

3. A profile without an explicit sampling mode derives it from its runtime's reasoning setting — thinking when reasoning is enabled, instruct otherwise, and always instruct for vLLM profiles, which carry no reasoning knob. <!-- @impl: packages/router-worker/src/sampling.ts::samplingMode --> <!-- @test: packages/router-worker/src/sampling.test.ts (REQ-RUN-023 resolves instruct for non-reasoning profiles and thinking for reasoning-enabled ones) -->

4. The data plane injects the effective values into every forwarded chat completion for parameters the caller left unset, on mesh and direct paths alike, and a caller-supplied value is never overridden. <!-- @impl: packages/router-worker/src/sampling.ts::withSamplingDefaults --> <!-- @impl: packages/router-worker/src/inference.ts::forwardInference --> <!-- @test: packages/router-worker/src/sampling.test.ts (REQ-RUN-023 injects only unset parameters and maps the repetition key per runtime) --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RUN-023 injects the profile sampling defaults into forwarded requests the caller left unset) -->

5. The injected repetition penalty rides the serving runtime's parameter name — `repeat_penalty` for llama.cpp, `repetition_penalty` for mesh-llm, vLLM, and Strata — with either caller spelling respected. <!-- @impl: packages/router-worker/src/sampling.ts::withSamplingDefaults --> <!-- @test: packages/router-worker/src/sampling.test.ts (REQ-RUN-023 injects only unset parameters and maps the repetition key per runtime) --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RUN-023 direct llama.cpp requests carry repeat_penalty and stored sampling overrides) --> <!-- @test: packages/router-worker/src/sampling.test.ts (REQ-RUN-023 injects omitted Strata repetition penalty under its OpenAI-compatible name) -->

6. `POST /admin/profiles/config` and `POST /api/v1/models/{id}` accept a `sampling` block through one shared validation core: out-of-range values are rejected with a named `invalid_sampling_*` token and no write, `null` clears one parameter back to the preset, and a `null` block clears every override. <!-- @impl: packages/router-worker/src/sampling.ts::resolveSampling --> <!-- @impl: packages/router-worker/src/sampling.ts::applySamplingUpdate --> <!-- @test: packages/router-worker/src/sampling.test.ts (REQ-RUN-023 validates ranges, clears fields with null, and clears the block with a null value) --> <!-- @test: packages/router-worker/src/router-admin-models.test.ts (REQ-RUN-023 configures sampling through the console profile-config path for a mesh profile) --> <!-- @test: packages/router-worker/src/router-api-fleet.test.ts (REQ-RUN-023 REQ-API-005 configures sampling overrides over the automation API) -->

7. The console model drawer carries a sampling section for every runtime — a mode selector plus the six parameters, blank meaning the preset — saved through the profile-config path, and model projections carry the stored block. <!-- @impl: packages/router-worker/src/client/drawers.ts::openModelDrawer --> <!-- @impl: packages/router-worker/src/client/actions.ts::modelSavePayload --> <!-- @impl: packages/router-worker/src/handlers/models.ts::toApiModel --> <!-- @test: packages/router-worker/src/admin-ui-mesh-console.test.ts (REQ-RUN-023 model drawer edits sampling for every runtime and saves the block) --> <!-- @test: packages/router-worker/src/admin-ui-mesh-console.test.ts (REQ-RUN-023 a save with no sampling fields rendered omits every sampling key) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-011](#req-run-011-custom-model-onboarding), [REQ-API-005](control-plane-api.md#req-api-005-programmatic-model-management), [REQ-ADM-021](setup-admin.md#req-adm-021-model-serving-configuration)

**Verification:** Automated: [Sampling defaults](../../packages/router-worker/src/sampling.test.ts), [Inference forwarding](../../packages/router-worker/src/router-routing.test.ts), [Model settings](../../packages/router-worker/src/router-api-fleet.test.ts), [Sampling editor](../../packages/router-worker/src/admin-ui-mesh-console.test.ts)

**Status:** Implemented

---

### REQ-RUN-024: Managed vLLM node lifecycle

**Intent:** The node agent must treat vLLM as a first-class managed runtime kind whose launch, replacement, and restart-on-change flow through the shared lifecycle machinery rather than vLLM-specific paths.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. Launch-kind resolution routes `vllm` to its own `{start, restart}` spec — never the legacy meshllm fallback, which would launch a mesh process and open its mesh-peer port — while unknown kinds still resolve to meshllm. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::effectiveRuntimeKind --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::startVllmRuntime --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/vllm_runtime_test.go (TestREQRUN024VllmIsAManagedRuntimeKind) -->

2. Kind reconciliation flags a mismatch in both directions — a vLLM manager under a meshllm profile and a meshllm manager under a vLLM profile — so the reconciler replaces the wrong runtime. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::runtimeKindMismatch --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/vllm_runtime_test.go (TestREQRUN024VllmIsAManagedRuntimeKind) -->

3. The launch profile key includes the vLLM settings, so a saved configuration or desired-version change re-keys the profile and restarts the runtime. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_state.go::profileKey --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::restartVllmRuntime --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/vllm_runtime_test.go (TestREQRUN024ProfileKeyHashesVllmSettings) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-021](#req-run-021-direct-vllm-custom-profiles), [REQ-RUN-022](#req-run-022-direct-vllm-launch-rendering)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-025: Console vLLM surface

**Intent:** Operators must manage vLLM from the console with the same visibility and controls the other runtimes get: tunables in the model drawer, runtime identity on the card, installed version on the node, desired release in Settings.

**Applies To:** Admin

**Acceptance Criteria:**

1. The model drawer loads and saves the four vLLM tunables and shows the launch source derived from the model reference. <!-- @impl: packages/router-worker/src/client/drawers.ts::openModelDrawer --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (REQ-RUN-025 loads and saves direct vLLM runtime tunables from the model drawer) -->

2. A vLLM model card carries a `vllm` runtime pill in its stable data attribute. <!-- @impl: packages/router-worker/src/client/playground.ts::profilePills --> <!-- @test: packages/router-worker/src/admin-ui-playground.test.ts (REQ-RUN-025 a vllm model card carries its runtime pill attribute) -->

3. The node drawer reports the installed vLLM version when the node runs a direct vLLM profile. <!-- @impl: packages/router-worker/src/client/drawers.ts::openNodeDrawer --> <!-- @test: packages/router-worker/src/admin-ui-nodes.test.ts (REQ-RUN-025 vllm node drawer reports the installed vllm version) -->

4. Settings lists, defaults, and persists the desired vLLM release tag alongside its sibling runtimes. <!-- @impl: packages/router-worker/src/runtime-versions.ts::desiredRuntimeVersions --> <!-- @impl: packages/router-worker/src/runtime-versions.ts::handleRuntimeVersionsSelect --> <!-- @impl: packages/router-worker/src/admin-ui-views.ts::settingsSection --> <!-- @test: packages/router-worker/src/admin-ui-settings.test.ts (REQ-RUN-025 renders and saves the vllm runtime version control from Settings) --> <!-- @test: packages/router-worker/src/runtime-versions.test.ts (REQ-RUN-025 resolves the desired vllm version alongside its siblings) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases)

**Priority:** P2

**Dependencies:** [REQ-RUN-021](#req-run-021-direct-vllm-custom-profiles), [REQ-ADM-033](setup-admin.md#req-adm-033-runtime-binary-version-and-install-visibility)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-026: Direct Strata profiles

**Intent:** Operators can manage a native Strata profile through the existing console and automation API.

**Applies To:** Admin

**Acceptance Criteria:**

1. The existing model-add endpoints accept a supported Strata reference in single-node mode, return the resolved settings, and create an inactive profile. Invalid references and split mode are rejected. <!-- @impl: packages/router-worker/src/handlers/models.ts::buildOnboardedProfile --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: creates an inactive single-machine profile and returns the resolved Qwen4 GGUF defaults) -->
2. Editor and API share applicable Strata settings except [API-only joint prefill](#req-run-031-experimental-compact-joint-prefill). Create omissions and resets use shared defaults. Edit omissions preserve saved values subject to source-change rules. Save supported explicit zero and off. Reject fixed context below 262,144 and unsupported combinations. <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (REQ-RUN-026: adds and edits Strata through the existing console with defaults and resets visible in the API) --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (explains and saves the text-only recovery for a custom Strata model with vision settings) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: preserves explicit false, zero and off across an omitted edit and restores the same defaults on reset) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: rejects a fixed context below 262,144 on create and accepts the floor) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: rejects a below-floor edit through %s without changing the saved model) --> <!-- @impl: packages/node-agent/internal/agent/strata_profile.go::validateStrataProfile --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN026StrataProfileRejectsFixedContextBelowFloor) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: rejects a conflicting Strata context reset and accepts matching nulls) -->
3. A duplicated profile retains its settings and mesh assignment on a fresh bind port. <!-- @impl: packages/router-worker/src/profiles.ts::buildDuplicateProfile --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: rejects repeat onboarding but clones settings to an inactive sibling on a fresh port) --> <!-- @impl: packages/router-worker/src/handlers/models.ts::duplicateProfileCore --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026 REQ-API-005: overlapping duplicates cannot replace an already committed Strata copy) -->
4. Existing node status surfaces show installed Strata versions and observed context, drafting and vision. The Strata machine drawer omits unsupported direct-runtime context, slot and cache rows. <!-- @impl: packages/router-worker/src/client/drawers.ts::openNodeDrawer --> <!-- @impl: packages/router-worker/src/handlers/status.ts::runtimeBinaryStatus --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (REQ-RUN-026: shows both observed Strata versions plus effective context, drafting and vision in the existing machine drawer) -->
5. For custom Strata, a blank revision resolves `main`, and named revisions keep their case. A 40-digit hexadecimal commit SHA skips save-time lookup regardless of letter case. Saves pin the resolved commit in lowercase; unrelated edits and assigned nodes retain that immutable pin. <!-- @impl: packages/router-worker/src/admin-ui-views.ts::addModelCard --> <!-- @impl: packages/router-worker/src/client/events.ts::applyModelAddContext --> <!-- @impl: packages/router-worker/src/client/actions.ts::CLIENT_ACTIONS --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (REQ-RUN-026: adds a custom Strata profile at a pinned commit when the Hub lookup is unavailable) --> <!-- @impl: packages/router-worker/src/strata-profile.ts::pinStrataRevision --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: pins a mutable Hub revision once and preserves the exact commit across unrelated edits) --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-026: activates, disables and reassigns Strata through the same mesh-scoped desired profile handshake) -->
6. Competing saves cannot replace a committed generation. <!-- @impl: packages/router-worker/src/store.ts::setProfileIfCurrent --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: a delayed custom add cannot replace the first committed profile) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: a delayed custom edit cannot overwrite a committed edit or restore a deleted profile) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: rejects a delayed edit after an identical delete and recreate) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-026: outgoing Strata conversion to %s rejects an identical replacement incarnation) -->
7. Competing claims involving Strata cannot take the same bind port or own callable name in either commit order. Shared mesh aliases remain valid. A stale legacy edit cannot reuse a port reacquired through a Strata conversion; a freshly validated legacy edit can reuse it. <!-- @impl: packages/router-worker/src/store.ts::setProfileIfCurrent --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: distinct delayed adds cannot commit the same automatic bind port) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026 REQ-ADM-027: overlapping edits in distinct meshes cannot claim the same callable name) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-026: delayed legacy %s loses when Strata commits the %s first) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-026: delayed legacy %s loses when an outgoing Strata conversion commits the destination %s first) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-026: outgoing Strata conversion checks the destination %s against a committed legacy claim) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-026: a nonconflicting legacy edit keeps established port reuse across an unrelated outgoing Strata conversion) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-026: delayed legacy reuse after a peer %s with a %s row) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-011](#req-run-011-custom-model-onboarding), [REQ-RUN-017](#req-run-017-profile-duplication), [REQ-SCH-004](state-scheduling.md#req-sch-004-direct-session-affinity), [REQ-API-005](control-plane-api.md#req-api-005-programmatic-model-management)

**Verification:** Automated: [Model console](../../packages/router-worker/src/admin-ui-models.test.ts), [Model mutations](../../packages/router-worker/src/router-api-models.test.ts), [Mesh assignment](../../packages/router-worker/src/router-meshes.test.ts), [Profile commit conflicts](../../packages/router-worker/src/store.test.ts)

**Status:** Implemented

---

### REQ-RUN-027: Managed native Strata lifecycle

**Intent:** The standard node agent owns Strata from profile preparation through withdrawal and reports only observed readiness.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. Strata runs the prepared profile under the agent in the foreground on loopback with typed settings. A withdrawn or replaced assignment cannot launch after preparation. <!-- @impl: packages/node-agent/internal/agent/strata_render.go::renderStrataProfile --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027StrataLaunchRendersFormatSpecificSettingsAndUsesOfflineLoopback) --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::run --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatRevokesStrataLaunchBeforePublishingAssignment) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027StrataDoesNotLaunchAfterStoppingDuringPreparation) -->
2. The existing authenticated proxy forwards chat completions without exposing management endpoints or forwarding caller credentials. <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyHandler --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027StrataProxyAdmitsOnlyAuthenticatedInferenceWithoutCallerCredentials) -->
3. Require a fresh ready record, ready supervised instance, requested loaded model, observed context ≥262,144 or higher configured window, and matching explicit drafting and vision. Native metrics accept the exact underscore-normalized launched basename. Native CPU vision requires active engine reader evidence and matching device. <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::run --> <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::pollStrataLive --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027StrataWithdrawsReadinessWhenLiveEvidenceDisagrees) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027StrataManagerClearsTargetOnExitAndCanRestart) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027StrataReadinessEnforcesContextFloor) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027StrataNativeBatchReadinessChecksLaunchedPackAndInstance) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027StrataNativeCPUImageReadiness) -->
4. Strata follows the existing drain, switch and reload lifecycle. Explicit empty assignment withdraws Strata and any pending switch from it. Continued withdrawal drains and stops Strata even without a replacement. Omitted directives and legacy-only behavior are unchanged. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::reconcileStrata --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatWithdrawalDrainsAndStopsStrataWithoutReplacement) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027StrataWithdrawalDoesNotChangeLegacyEmptyAssignment) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatStopsStillWithdrawnStrataAfterSupersededRestart) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027OutgoingStrataSwitchLosesOwnership) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027EmptyHeartbeatPreservesLegacyOnlyAssignment) -->
5. Withdrawal, replacement, deactivation, or a new desired Strata version invalidates Strata work even after reinstatement. Superseded work cannot authorize teardown, startup, or publication. Before Stop authorization, restored legacy keeps serving; matching, previously ready Strata can resume after fresh probes. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::finishStrataRestart --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::checkStrataRestartBeforeStop --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027StrataRestartDoesNotLaunchAfterDeactivation) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027DashboardStrataRestartRejectsReinstatedAssignment) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatStrataRestartRejectsReinstatedAssignment) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatRecoversLegacyAssignmentAfterSupersededStrataSwitch) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatPreservesRestoredLegacyBeforeStrataSwitchStops) --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::publishLegacyAfterStrata --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027OutgoingStrataSwitchLosesOwnership) --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::startMeshRuntimeManager --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027SupersededHardMeshLLMStartDoesNotCrashAndReconciles) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatPreservesRestoredLiveStrataBeforeStop) --> <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::ResumeLiveProfile --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027RestoredStrataRequiresFreshLiveProbes) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN027LaunchedStrataCannotResumeBeforeFirstReadiness) --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::finishProfileRestartWithStarter --> <!-- @impl: packages/node-agent/internal/agent/meshllm_manager.go::Start --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_legacy_launch_linux_test.go (TestREQRUN027OutgoingStrataCannotLaunchLegacyAfterWithdrawalDuringProvisioning) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_version_test.go (TestREQRUN027StrataVersionChangeRevokesPreparingLifetimeAndQueuedReplacement) -->
6. An accepted dashboard Strata restart continues if its HTTP request disconnects. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/service_loop.go::restartStrataFromDashboard --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027DashboardStrataRestartSurvivesRequestCancellation) -->
7. Dashboard Start or Restart cannot interfere with a Strata replacement already in progress. Explicit Stop still acts on the current manager. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/service_loop.go::startCurrentRuntime --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/service_loop.go::restartStrataFromDashboard --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027DashboardStartLeavesOutgoingStrataStoppedDuringSameProfileReload) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027DashboardRestartPreservesStrataDrainDuringSameProfileReload) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatWithdrawalWinsDuringDashboardStrataRestart) --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/service_loop.go::Stop --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_version_test.go (TestREQRUN027DashboardStopStopsInvalidatedStrataDuringPendingRestart) -->

**Notes:** A switch from Strata rechecks assignment ownership after legacy preparation, before committing to launch. Preparation and physical start do not block assignment updates. If ownership is lost after launch authorization, the agent stops any unpublished replacement instead of publishing it.

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-026](#req-run-026-direct-strata-profiles), [REQ-NODE-003](node-agent.md#req-node-003-upstream-proxy), [REQ-NODE-018](node-agent.md#req-node-018-strata-native-provisioning)

**Verification:** Automated: [Native manager](../../packages/node-agent/internal/agent/strata_manager_test.go), [Agent runtime lifecycle and ingress](../../packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go)

**Status:** Implemented

---

### REQ-RUN-028: Bounded Strata engine recovery

**Intent:** Recover a previously ready Strata engine that unloads while Control remains reachable.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. An empty model list and an unloaded, idle engine for the assigned model withdraw inference readiness. <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::pollStrataLive --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN028StrataRecoversUnloadedEngineWithoutInference) -->
2. Repeated matching observations and a backoff allow replacement of supervised Control without sending or replaying inference. Routing resumes only after fresh readiness evidence. <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::serveStrata --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN028StrataRecoversUnloadedEngineWithoutInference) -->
3. A recovery that fails before stable serving remains out of rotation on unchanged heartbeats, without preventing an explicit reload or a new assignment or release. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::reconcileStrata --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN028UnchangedHeartbeatPreservesFailedStrataRecovery) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN028StrataRecoversUnloadedEngineWithoutInference) -->
4. Assignment withdrawal cancels pending automatic recovery. <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::PauseForReconcile --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN028StrataCancelsUnloadedRecoveryDuringWithdrawal) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-027](#req-run-027-managed-native-strata-lifecycle)

**Verification:** Automated: [Native manager](../../packages/node-agent/internal/agent/strata_manager_test.go), [Heartbeat lifecycle](../../packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go)

**Status:** Implemented

---

### REQ-RUN-029: Compact KV defaults

**Intent:** Use `int8` KV as the safer starting value for native Qwen4 Compact profiles.

**Applies To:** Admin, Automation

**Acceptance Criteria:**

1. New native Qwen4 Compact profiles and explicit KV resets use `int8`. Other defaults are unchanged. <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-029: new native Compact profiles default to int8 and explicit KV choices survive edits) -->
2. Omitting KV on edits preserves the saved choice or its absence. <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-029: new native Compact profiles default to int8 and explicit KV choices survive edits) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-026](#req-run-026-direct-strata-profiles)

**Verification:** Automated: [Profile mutation tests](../../packages/router-worker/src/router-api-models.test.ts)

**Status:** Implemented

---

### REQ-RUN-030: Unchanged legacy runtime assignment

**Intent:** Avoid unnecessary or repeated automatic restarts for an unchanged legacy assignment.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. Ordinary same-kind profile reconciliation leaves a legacy runtime loading or serving the same target in place. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::beginRuntimeProfileRestart --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go (TestREQRUN010ReadyRuntimeForSelectedProfileIsNotRestarted) -->
2. Ordinary profile reconciliation does not restart a failed legacy runtime for the same previously loaded profile. Independent reload, version, reactivation and mesh recovery directives still apply. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::beginRuntimeProfileRestart --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/vllm_runtime_test.go (TestREQRUN010CrashedVllmRuntimeIsNotHotRelaunched) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-RUN-010](#req-run-010-meshllm-process-lifecycle)

**Verification:** Automated: [Runtime reconciliation](../../packages/node-agent/cmd/inference-mesh-agent/profile_restart_test.go), [vLLM lifecycle](../../packages/node-agent/cmd/inference-mesh-agent/vllm_runtime_test.go)

**Status:** Implemented

---

### REQ-RUN-012: Model removal

**Intent:** Operators must be able to remove any model they no longer serve — including the seed-once starter — so the catalog does not accumulate abandoned entries, while the one model currently answering a mesh's stable route stays protected.

**Applies To:** Admin, Automation

**Acceptance Criteria:**

1. Any switched-off model, including the starter, is permanently removed from the catalog and never re-seeds. <!-- @impl: packages/router-worker/src/handlers/models.ts::classifyModelDeletion --> <!-- @impl: packages/router-worker/src/store.ts::deleteProfile --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-API-008 REQ-RUN-012 deletes a custom inactive model over the API) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-API-008 REQ-RUN-012 deletes the switched-off starter like any other model and it never re-seeds) -->

2. Removing the active model is refused with status 409 so its mesh's stable route is never left without a target. <!-- @impl: packages/router-worker/src/handlers/models.ts::classifyModelDeletion --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-API-008 REQ-RUN-012 refuses deleting the active model) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-ADM-026 refuses console deletion only while the model is active) -->

3. Removing an unknown model returns status 404 and changes nothing. <!-- @impl: packages/router-worker/src/handlers/models.ts::classifyModelDeletion --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-API-008 REQ-RUN-012 returns 404 deleting an unknown model) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth)

**Priority:** P2

**Dependencies:** [REQ-RUN-011](#req-run-011-custom-model-onboarding), [REQ-RUN-001](#req-run-001-stable-public-model), [REQ-RUN-002](#req-run-002-default-model-profiles)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-016: Per-mesh model assignment

**Intent:** Every model profile belongs to exactly one mesh (operator-named machine group), and that mesh's stable route name is the profile's leading public alias. Operators onboard a model directly into a mesh or move it later; a moved model arrives switched off in its new group so activation there is always an explicit decision. Serving the same model in two meshes is done by duplicating the profile and reassigning the copy ([REQ-RUN-017](#req-run-017-profile-duplication)).

**Applies To:** Admin, Automation

**Acceptance Criteria:**

1. Every model profile carries exactly one mesh membership; stored rows without a mesh field read back as members of the default mesh. <!-- @impl: packages/router-worker/src/profiles.ts::normalizeModelProfile --> <!-- @impl: packages/router-worker/src/profiles.ts::profileMeshId --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-RUN-016 coerces stored profiles and nodes without meshId to the default mesh) -->

2. A profile's leading public alias is its mesh's stable route name: `codeflare-mesh` for the default mesh and `codeflare-mesh-<mesh>` otherwise. <!-- @impl: packages/router-worker/src/meshes.ts::meshAliasFor --> <!-- @impl: packages/router-worker/src/profiles.ts::buildCustomProfile --> <!-- @test: packages/router-worker/src/meshes.test.ts (REQ-RUN-016 meshAliasFor pins default and derives per-mesh aliases) -->

3. Model onboarding accepts an optional target mesh, defaulting to the default mesh; the created profile carries the target mesh's membership and alias, and an unknown mesh is rejected with status 400 creating nothing. <!-- @impl: packages/router-worker/src/handlers/models.ts::resolveOnboardingMesh --> <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileAdd --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-016 onboarding accepts a target mesh and stamps its alias) -->

4. Reassigning a model through the profile-config path swaps its leading alias to the new mesh's route name, keeps its own call name, switches it off (`active` false, rollout `0`), and bumps its version. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveMeshReassignment --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-016 reassigning a model swaps its mesh alias and deactivates it) --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-026: activates, disables and reassigns Strata through the same mesh-scoped desired profile handshake) -->

5. A mesh reassignment records a `model_mesh_assigned` audit event, and an unknown mesh is rejected with status 400 changing nothing. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveMeshReassignment --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-016 mesh reassignment records the audit event and rejects an unknown mesh) -->

6. Call-name edits preserve the profile's mesh alias as the leading alias and reject any reserved stable route name (`codeflare-mesh` or any `codeflare-mesh-` prefix) with status 409. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveCallNameAliases --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-016 call-name edits preserve the mesh alias and reject reserved names) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth)

**Priority:** P1

**Dependencies:** [REQ-SCH-006](state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-001](#req-run-001-stable-public-model), [REQ-RUN-011](#req-run-011-custom-model-onboarding)

**Verification:** Automated: [Mesh registry](../../packages/router-worker/src/meshes.test.ts), [Profile and node assignment](../../packages/router-worker/src/router-meshes.test.ts), [Stored membership](../../packages/router-worker/src/store.test.ts)

**Status:** Implemented

---

### REQ-RUN-017: Profile duplication

**Intent:** Operators must be able to clone an existing model profile into an independent copy — identical model reference, runtime, and tunables — so a variant can be tuned or moved to another mesh without touching the profile currently serving. The copy is an ordinary profile afterwards: editable, reassignable, activatable, and deletable like any other.

**Applies To:** Admin, Automation

**Acceptance Criteria:**

1. `POST /admin/profiles/duplicate` creates a switched-off copy in the source's mesh with the same model reference, runtime, context, and tunables; a `(copy)` display name and derived unique call name; and its own id, bind port, version, and rollout. <!-- @impl: packages/router-worker/src/handlers/models.ts::duplicateProfileCore --> <!-- @impl: packages/router-worker/src/profiles.ts::buildDuplicateProfile --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-017 duplicates a profile as an inactive same-mesh copy with a derived call name) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-API-005 REQ-RUN-017 duplicates a vLLM model with its settings on a fresh bind port) -->

2. Duplicating an unknown profile returns status 404; repeated duplicates of the same source coexist under successive derived names. <!-- @impl: packages/router-worker/src/profiles.ts::buildDuplicateProfile --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-017 duplicates a profile as an inactive same-mesh copy with a derived call name) -->

3. The copy is edited independently through the ordinary profile-config path and the source keeps its own settings. <!-- @impl: packages/router-worker/src/handlers/models.ts::handleProfileConfig --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-017 duplicates a profile as an inactive same-mesh copy with a derived call name) -->

4. `POST /api/v1/models/{id}/duplicate` is the automation twin: automation-key authenticated, same duplication core, returning the created model projection. <!-- @impl: packages/router-worker/src/handlers/models.ts::duplicateProfileCore --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-017 the automation duplicate twin mirrors the console behavior) -->

5. The console model drawer offers Duplicate for any model — including the active one — posting through the admin endpoint and closing the drawer so the refreshed catalog shows the copy. <!-- @impl: packages/router-worker/src/client/drawers.ts::openModelDrawer --> <!-- @test: packages/router-worker/src/admin-ui-mesh-console.test.ts (REQ-RUN-017 model drawer duplicates a model through the duplicate endpoint) -->

6. A successful duplicate records a `model_duplicated` audit event targeting the copy and naming the source. <!-- @impl: packages/router-worker/src/handlers/models.ts::duplicateProfileCore --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-RUN-017 duplicates a profile as an inactive same-mesh copy with a derived call name) -->

**Constraints:** [CON-MODEL-001](constraints.md#con-model-001-stable-gateway-aliases), [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth)

**Priority:** P2

**Dependencies:** [REQ-RUN-011](#req-run-011-custom-model-onboarding), [REQ-RUN-016](#req-run-016-per-mesh-model-assignment)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RUN-031: Experimental Compact joint prefill

**Intent:** Evaluate joint prompt ingestion on the existing native Compact runtime without changing profile defaults or qualification.

**Applies To:** Automation, Node Agent

**Acceptance Criteria:**

1. API boolean `strata.experimentalJointPrefill` defaults off; `true` requires four-slot native INT8 Compact. On supported sources, omission preserves, `false` persists disabled, and `null` clears. Compatible moves to unsupported sources drop explicit or inherited `false`. Reject incompatible activation and invalid types. <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-031: joint prefill is opt-in and limited to four-slot INT8 Compact) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-031: %s false does not block a compatible GGUF source change) -->
2. Only an enabled, compatible launch supplies the fixed joint-prefill options to managed Control. <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::serveStrata --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQRUN031StrataJointPrefillLaunch) -->

**Constraints:** Preserve [authenticated inference](node-agent.md#req-node-003-upstream-proxy) and [long-context qualification](control-plane-api.md#req-api-009-programmatic-speed-test).

**Priority:** P2

**Dependencies:** [REQ-RUN-026](#req-run-026-direct-strata-profiles), [REQ-RUN-027](#req-run-027-managed-native-strata-lifecycle)

**Verification:** Automated: [Model API](../../packages/router-worker/src/router-api-models.test.ts), [Control launch](../../packages/node-agent/internal/agent/strata_manager_test.go)

**Status:** Implemented

---

### REQ-RUN-032: Qwen4 performance presets

**Intent:** Start compatible Qwen4 profiles with measured prefill settings without rewriting operator choices.

**Applies To:** Admin, Automation

**Acceptance Criteria:**

1. New Strata Qwen4 profiles and explicit prefill resets use 1,024-token chunks. Omitted edits preserve saved values, including absent native prefill, subject to source-change rules. Explicit overrides take precedence. <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-032: prefills benchmarked Qwen4 settings without overriding saved choices) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-032: preserves omitted legacy native prefill until an explicit reset) -->
2. A move to a source without prefill support drops a saved 1,024-token default but rejects an incompatible non-default value unless cleared in the move. Compatible values remain saved. <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-032: drops inapplicable native defaults but rejects incompatible overrides on a source change) --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-026: preserves compatible saved context and prefill equal to previous defaults on a format change) -->
3. Where drafting applies, new Qwen4 profiles and explicit drafting resets use Auto. Explicit compatible choices take precedence and persist across omitted edits. <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings --> <!-- @test: packages/router-worker/src/router-api-models.test.ts (REQ-RUN-032: prefills benchmarked Qwen4 settings without overriding saved choices) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-RUN-026](#req-run-026-direct-strata-profiles)

**Verification:** Automated: [Profile mutation tests](../../packages/router-worker/src/router-api-models.test.ts)

**Status:** Implemented

---

## Related documentation

- [documentation/lanes/architecture.md](../../documentation/lanes/architecture.md)
- [documentation/lanes/configuration.md](../../documentation/lanes/configuration.md)
- [documentation/lanes/deployment.md](../../documentation/lanes/deployment.md)
