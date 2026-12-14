# Configuration

## Contents

- [Worker secrets](#worker-secrets)
- [Worker vars](#worker-vars)
- [Wrangler bindings](#wrangler-bindings)
- [Wrangler environments](#wrangler-environments)
- [Cloudflare One prerequisite](#cloudflare-one-prerequisite)
- [Node agent config](#node-agent-config)
- [Model runtime tunables](#model-runtime-tunables)
- [GitHub secrets](#github-secrets)
- [GitHub variables](#github-variables)
- [SDD config](#sdd-config)
- [Source anchors and specification backlinks](#source-anchors-and-specification-backlinks)

## Worker secrets

| Variable | Default | Required | Consumed by | Implements |
| --- | --- | --- | --- | --- |
| `ROUTER_PROVIDER_TOKEN` | n/a | yes for seeded provider auth | `packages/router-worker/src/auth-gates.ts::authenticateKind` | [REQ-GWY-002](../../sdd/spec/gateway.md) |
| `ADMIN_TOKEN` | n/a | no after browser setup creates admin token records | `packages/router-worker/src/auth-gates.ts::authenticateKind` | [REQ-ADM-002](../../sdd/spec/setup-admin.md) |
| `ADMIN_RECOVERY_TOKEN` | n/a | yes only for emergency admin reset | `packages/router-worker/src/auth-gates.ts::resolveGate` | [REQ-ADM-002](../../sdd/spec/setup-admin.md) |
| `SETUP_REOPEN` | n/a | no (break-glass only, set via wrangler) | `packages/router-worker/src/setup-state.ts::breakGlassActive`, `packages/router-worker/src/handlers/setup.ts::handleSetupComplete` | [REQ-ADM-013](../../sdd/spec/setup-admin.md) |
| `NODE_UPSTREAM_TOKEN` | generated during first setup when absent | no | `packages/router-worker/src/inference.ts::resolveUpstreamToken` | [REQ-SEC-001](../../sdd/spec/security.md) |
| `CLOUDFLARE_API_TOKEN_RUNTIME` | n/a | yes for Gateway/domain automation | `packages/router-worker/src/handlers/gateway.ts::syncGatewayForActor`, `packages/router-worker/src/handlers/setup.ts::handleCustomDomain`, `packages/router-worker/src/handlers/setup.ts::handleSetupAccess`, `packages/router-worker/src/handlers/setup.ts::handleZones`, `packages/router-worker/src/handlers/gateway.ts::handleGatewayOptions` | [REQ-GWY-003](../../sdd/spec/gateway.md), [REQ-ADM-005](../../sdd/spec/setup-admin.md), [REQ-ADM-012](../../sdd/spec/setup-admin.md), [REQ-GWY-005](../../sdd/spec/gateway.md) |
| `CLOUDFLARE_ACCOUNT_ID` | n/a | yes for Gateway/domain automation | `packages/router-worker/src/handlers/gateway.ts::syncGatewayForActor`, `packages/router-worker/src/handlers/setup.ts::handleCustomDomain`, `packages/router-worker/src/handlers/setup.ts::handleSetupAccess`, `packages/router-worker/src/handlers/setup.ts::handleZones`, `packages/router-worker/src/handlers/gateway.ts::handleGatewayOptions` | [REQ-GWY-003](../../sdd/spec/gateway.md), [REQ-ADM-005](../../sdd/spec/setup-admin.md), [REQ-ADM-012](../../sdd/spec/setup-admin.md), [REQ-GWY-005](../../sdd/spec/gateway.md) |
| `MESH_STATE_KEY` | n/a | yes for mesh bootstrap and rotation | `packages/router-worker/src/mesh-state.ts::meshKeyFor` | [REQ-SEC-006](../../sdd/spec/security.md) |
| `SESSION_AFFINITY_KEY` | `ADMIN_TOKEN` only in local/test fallback | yes for deploy | `packages/router-worker/src/inference.ts::directAffinitySecret` | [REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity) |

`MESH_STATE_KEY` is the AES-GCM key for the per-profile mesh state envelope, so D1 holds only `{iv, ciphertext}` and never plaintext invite tokens. Deploy sets it from the GitHub secret of the same name via `wrangler secret put`. When it is absent, mesh bootstrap and rotation fail closed with `mesh_state_key_missing` and the Admin UI shows a missing-key banner, while claim, heartbeat persistence, and scheduling of already-ready nodes continue. ([REQ-SEC-006](../../sdd/spec/security.md)) <!-- @impl: packages/router-worker/src/mesh-state.ts::meshKeyFor --> <!-- @impl: packages/router-worker/src/admin-ui.ts::ADMIN_UI_ANCHORS -->

`SESSION_AFFINITY_KEY` is the HMAC key for direct llama.cpp `body.user` values. D1 stores only hashed user/session ids in `direct_sessions`; raw ids never persist. Local tests can fall back to `ADMIN_TOKEN`, but production should set a distinct secret. ([REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity)) <!-- @impl: packages/router-worker/src/inference.ts::directAffinitySecret --> <!-- @impl: packages/router-worker/src/inference.ts::hmacHex -->

## Worker vars

| Variable | Default | Required | Consumed by | Implements |
| --- | --- | --- | --- | --- |
| `AI_GATEWAY_ACCOUNT_ID` | `set-by-deploy-or-runtime-secret` | no | `packages/router-worker/src/handlers/gateway.ts::syncGatewayForActor`, `packages/router-worker/src/handlers/setup.ts::handleCustomDomain` | [REQ-GWY-003](../../sdd/spec/gateway.md), [REQ-ADM-005](../../sdd/spec/setup-admin.md) |
| `MAX_REQUEST_BYTES` | `16777216` | no | `packages/router-worker/src/handlers/inference.ts::handleChat` | [REQ-RTR-002](../../sdd/spec/router-worker.md) |
| `HEARTBEAT_TTL_SECONDS` | `45` | no | Declared in Wrangler but not consumed; live heartbeat TTL is hard-coded to 45s in `packages/router-worker/src/scheduler.ts` and `packages/router-worker/src/store.ts`. | [REQ-SCH-003](../../sdd/spec/state-scheduling.md) |
| `MESH_ALLOWED_CIDRS` | `100.64.0.0/10` | no | `packages/router-worker/src/scheduler.ts::isSafeMeshTarget` | [REQ-RTR-004](../../sdd/spec/router-worker.md#req-rtr-004-mesh-destination-safety) |
| `MESH_ALLOWED_PORTS` | `8080,11434` | no | `packages/router-worker/src/scheduler.ts::isSafeMeshTarget` | [REQ-RTR-004](../../sdd/spec/router-worker.md#req-rtr-004-mesh-destination-safety) |
| `AI_GATEWAY_ID` | `inference-mesh` | no | `packages/router-worker/src/handlers/gateway.ts::gatewaySettings` | [REQ-GWY-003](../../sdd/spec/gateway.md) |
| `AI_GATEWAY_ROUTE_NAME` | `codeflare-mesh` | no | Declared in Wrangler but not consumed; the default mesh's dynamic route name is pinned to the stable public model `codeflare-mesh` in `packages/router-worker/src/handlers/gateway.ts::gatewaySettings`, and non-default meshes' route names derive from the mesh registry (`codeflare-mesh-<id>`). | [REQ-GWY-003](../../sdd/spec/gateway.md) |
| `AI_GATEWAY_PROVIDER_NAME` | `codeflare-inference-mesh` | no | `packages/router-worker/src/handlers/gateway.ts::gatewaySettings` | [REQ-GWY-003](../../sdd/spec/gateway.md) |
| `AI_GATEWAY_PUBLIC_MODEL` | `codeflare-mesh` | no | Declared in Wrangler but not consumed; the forwarded public model is pinned to the stable public model `codeflare-mesh` in `packages/router-worker/src/handlers/gateway.ts::gatewaySettings`. | [REQ-GWY-003](../../sdd/spec/gateway.md) |
| `WORKER_BASE_URL` | optional bootstrap origin override | no; custom-domain setup and installers use the request origin when unset or still a placeholder; Gateway sync only uses it to distinguish stored explicit overrides | `packages/router-worker/src/handlers/setup.ts::handleCustomDomain`, `packages/router-worker/src/handlers/gateway.ts::syncGatewayForActor`, `packages/router-worker/src/handlers/setup.ts::handleInstaller` | [REQ-ADM-004](../../sdd/spec/setup-admin.md), [REQ-ADM-005](../../sdd/spec/setup-admin.md), [REQ-GWY-003](../../sdd/spec/gateway.md#req-gwy-003-dynamic-route-automation), [REQ-REL-005](../../sdd/spec/release-ci.md#req-rel-005-deploy-execution-safety) |
| `WORKER_NAME` | `codeflare-inference-mesh-router` (`codeflare-inference-mesh-router-integration` in integration) | no | `packages/router-worker/src/handlers/setup.ts::handleCustomDomain`, `packages/router-worker/src/handlers/setup.ts::handleSetupAccess` | [REQ-ADM-005](../../sdd/spec/setup-admin.md), [REQ-ADM-012](../../sdd/spec/setup-admin.md) |
| `AGENT_RELEASE_TAG` | `agent-release-tag-placeholder` | set by deploy for real installers | `packages/router-worker/src/handlers/setup.ts::handleInstallScript` | [REQ-REL-003](../../sdd/spec/release-ci.md) |
| `GITHUB_REPOSITORY` | `nikolanovoselec/codeflare-inference-mesh` | yes for installers and agent-version listing | `packages/router-worker/src/handlers/setup.ts::handleInstaller`, `packages/router-worker/src/handlers/setup.ts::handleInstallScript`, `packages/router-worker/src/agent-versions.ts::handleAgentVersionsList` | [REQ-ADM-004](../../sdd/spec/setup-admin.md), [REQ-REL-003](../../sdd/spec/release-ci.md), [REQ-ADM-008](../../sdd/spec/setup-admin.md) |
| `MESHLLM_RELEASE_REPOSITORY` | unset (upstream `Mesh-LLM/mesh-llm` only) | no — see note below | `packages/router-worker/src/runtime-versions.ts::meshllmReleaseRepository`, `packages/router-worker/src/runtime-versions.ts::activeMeshllmRepository`, `packages/node-agent/internal/agent/meshllm_install.go::EnsureMeshLLMVersion` | [REQ-NODE-014](../../sdd/spec/node-agent.md#req-node-014-configurable-runtime-release-source) |

A valid `owner/repo` for `MESHLLM_RELEASE_REPOSITORY` makes that fork (e.g. the overlay-hardened Codeflare mesh-llm fork) available as a binary source. The active source defaults to the fork and can switch between fork and official from Settings without a redeploy; invalid values leave upstream as the only source.

When the fork is active, the agent points the launched process at that repository's native-runtime manifest. Fresh nodes therefore fetch the platform runtime from the same source as the binary instead of failing on an unavailable upstream tag. ([REQ-NODE-014](../../sdd/spec/node-agent.md#req-node-014-configurable-runtime-release-source)) <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::meshLLMNativeRuntimeManifestURL -->

## Wrangler bindings

| Binding | Purpose | REQs |
| --- | --- | --- |
| `DB` | D1 database for durable router state. | [REQ-SCH-001](../../sdd/spec/state-scheduling.md) |
| `REGISTRY` | Durable Object namespace for mesh seed election; the MeshLLM inference request path is stateless and does not use it. | [REQ-RUN-008](../../sdd/spec/runtime-profiles.md) |
| `SESSION_AFFINITY` | Durable Object namespace for direct llama.cpp session-to-node pin decisions, backed by the D1 `direct_sessions` table. | [REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity) |
| `MESH` | Workers VPC Network binding using `network_id = "cf1:network"` and `remote = true` for the Worker-to-private-node `fetch()` path. | [REQ-RTR-002](../../sdd/spec/router-worker.md), [REQ-RTR-004](../../sdd/spec/router-worker.md) |
| `RL_INFERENCE` | Rate limit for credentialed `/v1` inference (the AI Gateway path), keyed by a hash of the provider token; 100000 per location per 60s. | [REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting) |
| `RL_HEARTBEAT` | Rate limit for `/node/heartbeat`, keyed by a hash of the node token; 120 per location per 60s. | [REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting) |
| `RL_ENROLL` | Rate limit for node enrollment (`/node/claim`, `/node/unregister`), keyed by client IP; 60 per location per 60s. | [REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting) |
| `RL_AUTH` | Rate limit for admin authentication (`/admin/login`, `/admin/setup`, recovery, setup-tokens), keyed by client IP; 30 per location per 60s. | [REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting) |
| `RL_PUBLIC` | Rate limit for token-less `/v1` and all other public routes, keyed by client IP; 600 per location per 60s. | [REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting) |

The `MESH` binding ships commented out in the committed `wrangler.toml` so CI dry-runs and forks without Workers VPC entitlement still pass. `.github/workflows/deploy.yml` uncomments and verifies it immediately before `wrangler deploy`. A local `wrangler dev` or manual deploy outside CI does not have this binding until the block is uncommented by hand.

Rate limits are per Cloudflare location per 60s (Cloudflare requires the period to be 10 or 60); the effective global limit is higher across locations. Because the AI Gateway forwards inference from a shared Cloudflare IP, credentialed `/v1` traffic is metered by provider token in `RL_INFERENCE` with a high ceiling sized for enterprise throughput, while token-less `/v1` hits and other anonymous callers fall to the low IP-keyed `RL_PUBLIC`. Retune by editing the `limit` values in `wrangler.toml`; no code change is needed. Integration uses distinct rate-limit namespaces so its counters never mix with production. ([REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting))

## Wrangler environments

| Environment | Worker | D1 database | Deploy path | REQs |
| --- | --- | --- | --- | --- |
| Production | `codeflare-inference-mesh-router` | `codeflare-inference-mesh` | Automatic after green `main` gates or manual from `main`. | [REQ-REL-002](../../sdd/spec/release-ci.md) |
| Integration | `codeflare-inference-mesh-router-integration` | `codeflare-inference-mesh-integration` | Manual deploy from any branch. | [REQ-REL-002](../../sdd/spec/release-ci.md) |

## Cloudflare One prerequisite

Each inference node must run Cloudflare One Client / WARP enrolled into the same account network as the Worker VPC binding. The node agent detects the WARP adapter by name (`CloudflareWARP`) and by the WARP CGNAT range `100.96.0.0/12`, so a headless `warp-cli` enrollment on a server is detected the same way as desktop WARP, and it advertises that WARP IP plus its Mesh-facing inference port. The router stores that `IP:PORT` and calls it through `env.MESH.fetch(...)`; it does not call public node URLs. ([REQ-NODE-001](../../sdd/spec/node-agent.md)) ([REQ-NODE-008](../../sdd/spec/node-agent.md)) ([REQ-RTR-004](../../sdd/spec/router-worker.md))

The agent provisions the inbound mesh firewall rule itself at startup, once WARP is up: on Linux it runs `ufw allow in on <WARP-interface> to any port <inferencePort> proto tcp` (only when ufw is present), and on Windows it creates an idempotent inbound `New-NetFirewallRule` for the port. This is best-effort and never blocks startup. On a Linux host without ufw, or when the WARP interface cannot be named, the agent logs that the rule was not provisioned; on macOS it is a silent no-op (the application firewall is app-scoped, not port-scoped). In any of those cases, allow inbound TCP on the mesh port over the WARP interface by hand. ([REQ-NODE-010](../../sdd/spec/node-agent.md))

Two Zero Trust settings are also mandatory for mesh reachability: the network policy must permit WARP-to-WARP reachability (the *Allow all Cloudflare One traffic to reach enrolled devices* toggle), and any split-tunnel Exclude list must not exclude the WARP CGNAT range `100.96.0.0/12`. ([REQ-NODE-008](../../sdd/spec/node-agent.md)) ([REQ-NODE-010](../../sdd/spec/node-agent.md))

## Node agent config

| Variable | Default | Required | Consumed by | Implements |
| --- | --- | --- | --- | --- |
| `routerUrl` | n/a | yes | `packages/node-agent/internal/agent/config.go::Config` | [REQ-NODE-002](../../sdd/spec/node-agent.md) |
| `setupToken` | n/a | yes until claim | `packages/node-agent/internal/agent/client.go::Claim` | [REQ-ADM-003](../../sdd/spec/setup-admin.md), [REQ-NODE-002](../../sdd/spec/node-agent.md) |
| `nodeId` | assigned by claim | yes after claim | `packages/node-agent/internal/agent/client.go::Heartbeat` | [REQ-NODE-002](../../sdd/spec/node-agent.md) |
| `nodeToken` | assigned by claim | yes after claim | `packages/node-agent/internal/agent/client.go::Heartbeat` | [REQ-NODE-002](../../sdd/spec/node-agent.md) |
| `upstreamToken` | assigned by claim | yes after claim | `packages/node-agent/internal/agent/proxy.go::ProxyHandler` | [REQ-NODE-003](../../sdd/spec/node-agent.md) |
| `displayName` | hostname-derived | no | `packages/node-agent/internal/agent/config.go::DefaultConfig` | [REQ-NODE-004](../../sdd/spec/node-agent.md) |
| `meshIp` | auto-detected from the WARP adapter (name + `100.96.0.0/12`) before claim | yes when detection is ambiguous | `packages/node-agent/internal/agent/config.go::DetectWARPMeshIP`, `packages/node-agent/internal/agent/config.go::DetectMeshIP`, `packages/node-agent/internal/agent/config.go::ApplyDetectedMeshIP`, `packages/node-agent/internal/agent/config.go::ListenerAddress` | [REQ-NODE-001](../../sdd/spec/node-agent.md), [REQ-NODE-008](../../sdd/spec/node-agent.md) |
| `listenAddress` | derived | no | `packages/node-agent/cmd/inference-mesh-agent/main.go` | [REQ-NODE-001](../../sdd/spec/node-agent.md) |
| `inferencePort` | `8080` | no | `packages/node-agent/internal/agent/config.go::ListenerAddress` | [REQ-NODE-001](../../sdd/spec/node-agent.md) |
| `dashboardAddress` | `127.0.0.1:17777` | no | `packages/node-agent/internal/agent/dashboard.go::DashboardHandler` | [REQ-NODE-004](../../sdd/spec/node-agent.md) |
| `dashboardToken` | generated on config load | yes for dashboard controls | `packages/node-agent/internal/agent/dashboard.go::dashboardControlAllowed` | [REQ-NODE-004](../../sdd/spec/node-agent.md), [REQ-SEC-008](../../sdd/spec/security.md), [REQ-SEC-005](../../sdd/spec/security.md) |
| `meshllmApiPort` | `9337` | no | `packages/node-agent/internal/agent/config.go::DefaultConfig`, `packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs`, `packages/node-agent/cmd/inference-mesh-agent/main.go` | [REQ-NODE-003](../../sdd/spec/node-agent.md), [REQ-RUN-003](../../sdd/spec/runtime-profiles.md) |
| `meshllmConsolePort` | `3131` | no | `packages/node-agent/internal/agent/config.go::DefaultConfig`, `packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs`, `packages/node-agent/internal/agent/meshllm_manager.go::PollStatus` | [REQ-RUN-003](../../sdd/spec/runtime-profiles.md), [REQ-RUN-005](../../sdd/spec/runtime-profiles.md) |
| `meshllmFlavor` | auto-detected on `nvidia-smi` hosts by CUDA runtime major (`cuda-13` on Linux with CUDA 13 libraries, else `cuda-12`), `metal` on darwin/arm64, else `cpu`; override with any of `cpu`, `cuda-12`, `cuda-13`, `metal` | no | `packages/node-agent/internal/agent/meshllm_install.go::DetectMeshLLMFlavor`, `packages/node-agent/internal/agent/meshllm_install.go::EnsureMeshLLM` | [REQ-NODE-006](../../sdd/spec/node-agent.md) |
| `meshllmAllowUnpinned` | `false` | no | `packages/node-agent/internal/agent/meshllm_install.go::EnsureMeshLLM` | [REQ-NODE-006](../../sdd/spec/node-agent.md) |
| `llamaCppBinaryPath` | empty (managed upstream release asset) | no | `packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::llamaCppBinaryPath`, `packages/node-agent/internal/agent/llamacpp_manager.go::LlamaCppManager` | [REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap) |
| `INFERENCE_MESH_LLAMA_CPP_BACKEND` | auto-detected (`metal` on macOS; `rocm`, `nvidia`, `vulkan`, else `cpu`) | no | `packages/node-agent/internal/agent/llamacpp_install.go::DetectLlamaCppBackend`, `packages/node-agent/internal/agent/llamacpp_install.go::ResolvedLlamaCppBackend` | [REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap) |
| `nostrRelays` | empty (mesh-llm's built-in public relay defaults) | no | `packages/node-agent/internal/agent/config.go::Config`, `packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs` | [REQ-SEC-004](../../sdd/spec/security.md) |
| `runtimeModel` | `unsloth/Qwen3.6-35B-A3B-GGUF:UD-IQ3_S` | no | `packages/node-agent/internal/agent/config.go::DefaultConfig`, `packages/node-agent/internal/agent/metrics.go::RuntimeMetrics` | [REQ-RUN-003](../../sdd/spec/runtime-profiles.md) |
| `publicModels` | `["codeflare-mesh"]` | no | `packages/node-agent/internal/agent/config.go::DefaultConfig`, `packages/node-agent/internal/agent/client.go::HeartbeatFromConfig` | [REQ-RUN-001](../../sdd/spec/runtime-profiles.md) |
| `activeProfileIds` | `["mesh-default-qwen36-35b"]` | no | `packages/node-agent/internal/agent/config.go::DefaultConfig`, `packages/node-agent/internal/agent/client.go::HeartbeatFromConfig` | [REQ-RUN-004](../../sdd/spec/runtime-profiles.md) |
| `profiles` | claim/heartbeat response | no | `packages/node-agent/internal/agent/client.go::ApplyDesiredProfiles`, `packages/node-agent/internal/agent/runtime.go::SelectedProfile`, `packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs`, `packages/node-agent/internal/agent/llamacpp_manager.go::LlamaCppManager` | [REQ-NODE-002](../../sdd/spec/node-agent.md), [REQ-RUN-002](../../sdd/spec/runtime-profiles.md), [REQ-RUN-003](../../sdd/spec/runtime-profiles.md), [REQ-RUN-010](../../sdd/spec/runtime-profiles.md), [REQ-RUN-011](../../sdd/spec/runtime-profiles.md#req-run-011-custom-model-onboarding) |
| `HF_TOKEN` | node service environment | no, only for gated Hugging Face models pulled by `mesh-llm` | `packages/node-agent/internal/agent/meshllm_render.go::MeshLLMEnv` | [REQ-RUN-010](../../sdd/spec/runtime-profiles.md) |
| `capacity` | `1` | no | `packages/node-agent/internal/agent/client.go::HeartbeatFromConfig` | [REQ-SCH-003](../../sdd/spec/state-scheduling.md) |
| `dataDir` | `.inference-mesh` (installers set a system dir: Linux `/var/lib/inference-mesh`, macOS `/usr/local/var/inference-mesh`, Windows `%ProgramData%\InferenceMesh`) | no | `packages/node-agent/cmd/inference-mesh-agent/main.go::defaultDataDir` | [REQ-RUN-003](../../sdd/spec/runtime-profiles.md) |
| `allowAllInterfaces` | `false` | no | `packages/node-agent/internal/agent/config.go::ListenerAddress` | [REQ-NODE-001](../../sdd/spec/node-agent.md), [REQ-SEC-004](../../sdd/spec/security.md) |

For direct llama.cpp, `DetectLlamaCppBackend` selects the requested managed backend and `ResolvedLlamaCppBackend` identifies the family in the chosen release archive. The agent first tries a host-installed `llama-server` before downloading that managed asset. `INFERENCE_MESH_LLAMA_CPP_BACKEND` can force the managed selector when auto-detection is wrong. ([REQ-NODE-016](../../sdd/spec/node-agent.md#req-node-016-direct-runtime-backend-identity))

`llamaCppBinaryPath` is the escape hatch when the service account cannot see a known-good CUDA-enabled install. The agent skips managed installation and runs that binary with the same profile flags; because its build is not verified by the installer, backend telemetry reports `unknown`. ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap)) ([REQ-NODE-016](../../sdd/spec/node-agent.md#req-node-016-direct-runtime-backend-identity))

Direct llama.cpp model downloads use `<dataDir>/.cache/huggingface`, keeping cache storage under the agent data directory for disk accounting and cleanup. Existing blobs elsewhere are not moved automatically. ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap))

Direct vLLM needs no agent config keys: the runtime installs into `<dataDir>/runtimes/vllm/<version>/venv` via a pinned, checksum-verified `uv` toolchain, and its model and engine caches are pinned to `<dataDir>/.cache/huggingface` and `<dataDir>/.cache/vllm`. Provisioning refuses hosts that are not Linux + NVIDIA CUDA and data directories without roughly 15 GB free before downloading anything. ([REQ-NODE-017](../../sdd/spec/node-agent.md#req-node-017-vllm-runtime-bootstrap))

`nostrRelays` sets the Nostr rendezvous relays `mesh-llm` uses to discover peers over the WARP overlay; leaving it empty uses `mesh-llm`'s built-in public relay defaults, and it is the hook for pointing the fleet at a private relay. Relays exchange peer identity and WARP Mesh IP only, never inference; the encrypted iroh data transport stays pinned to the WARP overlay ([security.md](security.md)). `capacity` is reported on every heartbeat but is advisory only: entry-node selection applies no capacity gate, since `mesh-llm` owns concurrency across the mesh. ([REQ-SEC-004](../../sdd/spec/security.md)) ([REQ-SCH-002](../../sdd/spec/state-scheduling.md))

Legacy config loads persist a generated `dashboardToken` before dashboard controls are served. ([REQ-SEC-005](../../sdd/spec/security.md)) <!-- @impl: packages/node-agent/internal/agent/config.go::LoadConfig -->

Before first claim, config startup persists `meshIp` from the detected WARP address, preferring the WARP-range address when a LAN address coexists; a host with no WARP adapter falls back to a single unambiguous private address, and a host that resolves neither must set `meshIp` explicitly or the agent fails with an actionable error before claim. ([REQ-NODE-008](../../sdd/spec/node-agent.md)) <!-- @impl: packages/node-agent/internal/agent/config.go::ApplyDetectedMeshIP --> <!-- @impl: packages/node-agent/internal/agent/config.go::RequireMeshIP -->

The `INFERENCE_MESH_CONFIG` environment variable overrides the config path for both the `install` and `run` commands. Each installer sets it (and passes `--config`) to a system state directory and points the service at it: the Linux installer uses `/var/lib/inference-mesh/config.json` via the systemd unit's `Environment` and `WorkingDirectory`, the macOS installer uses `/usr/local/var/inference-mesh/config.json` via the launchd plist, and the Windows installer uses `%ProgramData%\InferenceMesh\config.json` via the scheduled task. The running service therefore resolves the exact config the install step wrote regardless of the invoking user's home directory. ([REQ-NODE-001](../../sdd/spec/node-agent.md)) ([REQ-ADM-004](../../sdd/spec/setup-admin.md)) <!-- @impl: packages/node-agent/internal/agent/config.go::ConfigPath --> <!-- @impl: packages/router-worker/src/installers.ts::INSTALLER_ANCHORS -->

The router calls `seedDefaultProfiles(DEFAULT_MODEL_PROFILES)` at request entry. The shipped catalog is exactly one starter profile — `mesh-smoke-qwen25-1.5b` (Qwen2.5 Coder 1.5B) — seeded exactly once: the `default_profiles_seeded` router-config marker gates the write, so stored rows are never refreshed or retired afterwards and a deleted starter never re-seeds. When an active profile already owns a starter alias at first seed, the starter arrives inactive so the alias keeps a single active owner. Deployments that seeded earlier catalogs keep those rows as ordinary deletable profiles. ([REQ-RUN-002](../../sdd/spec/runtime-profiles.md#req-run-002-default-model-profiles)) ([REQ-RUN-009](../../sdd/spec/runtime-profiles.md#req-run-009-profile-seeding-and-activation-exclusivity)) <!-- @impl: packages/router-worker/src/router.ts::createRouter --> <!-- @impl: packages/router-worker/src/store.ts::seedDefaultProfiles --> <!-- @impl: packages/router-worker/src/store.ts::DEFAULT_PROFILES_SEEDED_KEY -->

`HF_TOKEN` is not stored in router profiles. When a gated Hugging Face model is used, provide `HF_TOKEN` in the node service environment; `MeshLLMEnv` passes the inherited service environment through to the supervised `mesh-llm` process (adding only `MESH_LLM_NO_SELF_UPDATE=1`) so `mesh-llm` can pull the model from Hugging Face without the Worker returning secrets to nodes. ([REQ-RUN-010](../../sdd/spec/runtime-profiles.md)) <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::MeshLLMEnv -->

## Model runtime tunables

Each model carries runtime-specific tunables, edited from the model's Manage drawer (Advanced runtime) or over `POST /admin/profiles/config` / `POST /api/v1/models/{id}`. MeshLLM values are rendered into the node's per-profile `meshllm-<profileId>.toml` under their MeshLLM subtables; a value left blank (Auto / unset) is omitted so MeshLLM auto-plans it. Direct llama.cpp values are rendered into `llama-server` flags and carry a per-profile context window for cache-local coding sessions. Direct vLLM values are rendered into `vllm serve` flags with unset tunables omitted so the engine's model-derived defaults rule. ([REQ-RUN-015](../../sdd/spec/runtime-profiles.md#req-run-015-direct-llamacpp-launch-rendering)) ([REQ-RUN-019](../../sdd/spec/runtime-profiles.md#req-run-019-direct-projector-control)) ([REQ-RUN-020](../../sdd/spec/runtime-profiles.md#req-run-020-automation-projector-control)) ([REQ-RUN-022](../../sdd/spec/runtime-profiles.md#req-run-022-direct-vllm-launch-rendering))

Runtime binary versions are selected separately from Settings or `PUT /api/v1/runtime-versions`; the router stores desired MeshLLM, llama.cpp, vLLM, and [Strata](#native-strata-profiles) versions and sends them on claim and heartbeat. The applicable restart provisions the selected release when needed; verified managed reuse and supported host selection can avoid a download (vLLM tags are GitHub-shaped, e.g. `v0.27.1`; the agent strips the leading `v` for its pip pin). New custom models are created with the defaults below. ([REQ-RUN-002](../../sdd/spec/runtime-profiles.md#req-run-002-default-model-profiles), [REQ-RUN-003](../../sdd/spec/runtime-profiles.md#req-run-003-managed-meshllm-runtime), [REQ-RUN-011](../../sdd/spec/runtime-profiles.md#req-run-011-custom-model-onboarding), [REQ-ADM-021](../../sdd/spec/setup-admin.md#req-adm-021-model-serving-configuration), [REQ-ADM-033](../../sdd/spec/setup-admin.md#req-adm-033-runtime-binary-version-and-install-visibility))

| Setting | MeshLLM config key | Default | What it is / does |
| --- | --- | --- | --- |
| Context window | `model_fit.ctx_size` | Auto | Max tokens kept in context. Auto lets MeshLLM size it to the GPU and model. Pin a number (for example `262144`) to fix it; larger uses more GPU memory and can leave room for fewer lanes. |
| Parallel lanes | `throughput.parallel` | `4` | Concurrent request slots. `2` or more is required for the shared input cache; `4` is the custom-model default. |
| KV cache type (keys) | `model_fit.cache_type_k` | `q8_0` | Precision of the cached keys. `q8_0` halves memory versus `f16` with negligible quality loss; `q4_0` quarters it to fit very large contexts. |
| KV cache type (values) | `model_fit.cache_type_v` | `q8_0` | Precision of the cached values; same trade-off as the keys. |
| Prefill batch | `model_fit.batch` | `2048` | Tokens processed per prefill step. Higher (for example `8192`) speeds long-prompt ingestion but uses more memory. |
| Micro-batch | `model_fit.ubatch` | `512` | Physical sub-batch of the prefill batch. Higher (for example `4096`) speeds ingestion at higher memory. |
| Flash attention | `model_fit.flash_attention` | On (`enabled`) | Memory-efficient attention; also required for quantized KV. Leave on unless a model is incompatible. |
| Max output tokens | `request_defaults.max_tokens` | `8192` | Cap on tokens generated per response, including reasoning tokens. Bounds runaway generations. Must stay above the reasoning budget so the model has room to answer. |
| Reasoning | `request_defaults.reasoning_*` | On, `deepseek`, budget `4096` | Enables model thinking and caps its token budget. Applies only to reasoning-capable models. |
| Input (prefix) cache | `model_fit.prefix_cache.*` (`enabled`, `payload_mode`, `max_entries`, `shared_stride_tokens`, `shared_record_limit`) | On; family-aware payload mode; `16` entries | Reuses the KV of a shared prompt prefix so follow-up turns prefill only new tokens. |

Parallel lanes are explicit. An omitted value does not auto-plan to four lanes, so MeshLLM may pick a single busy lane and queue long prefills until callers see `Model execution failed`. Lanes share one KV pool, so more lanes cost little extra memory.

Reasoning budget counts against max output tokens; keep it below that cap. Prefix-cache `payload_mode` is load-bearing: recurrent-hybrid families (`qwen35`, `qwen3.6`, `qwen3-next`, `falcon-h1`, `mamba`, `rwkv`) need `kv-recurrent`, while dense families use `resident-kv`. New custom models auto-set it from the model reference; correct an override if the architecture is misdetected. Prefix cache also needs `parallel >= 2` to run, and `max_entries` stays capped at `128` to avoid KV-cell exhaustion.

Context window defaults to Auto so MeshLLM sizes it to the GPU; pinning a small context on a large model collapses the lane count. Parallel lanes and the input cache default on (not Auto): an omitted parallel lets MeshLLM pick a single lane, and an omitted cache defers to family auto-detection that leaves it off for uncertified families, which together is why input caching never engaged.

Direct llama.cpp defaults target high-throughput, cache-local coding sessions: context window Auto (llama-server loads the model's native training context), parallel slots Auto, unified KV on, KV cache types `q4_0`, prefill batch `8192`, micro-batch `2048`, flash attention on, prompt cache on, cache reuse `256`, generation cap `16384`, and reasoning on / `deepseek` / `8192`. Raising context, parallelism, batch, or micro-batch can improve capacity or prompt-loading speed, but it also increases memory pressure; lower those values if requests fail under load. Keep unified KV on: without it llama-server divides the context window evenly across slots, so an explicit slot count silently caps every request at context ÷ slots and long coding-agent requests fail with 400.

Direct llama.cpp profiles use these settings:

| Setting | llama-server flag | Default | What it is / does |
| --- | --- | --- | --- |
| Context window | `--ctx-size` | Auto (`0`) | Auto renders `--ctx-size 0`, loading the model's native training context. Pin a value (`>= 4096`) to cap the KV budget; larger uses more GPU memory. |
| Parallel slots | `--parallel` | Auto (`-1`) | Number of concurrent llama.cpp slots for the node-local runtime. Auto lets llama-server plan the slot count (4) with unified KV; an explicit count keeps the full per-request context only while unified KV stays on. |
| Unified KV | `--kv-unified` / `--no-kv-unified` | On | Shares one KV buffer across all slots so a single request can use the entire context window. Off divides the context evenly per slot (context ÷ slots per request); Off with Auto slots is rejected because llama-server force-enables unified KV under Auto. |
| GPU layers | `-ngl` / `--gpu-layers` / `--n-gpu-layers` | `99` | Max layers stored in VRAM. Higher values usually improve generation speed; `0` is CPU-only; `all` and `auto` follow llama.cpp's documented values. |
| KV cache type (keys) | `--cache-type-k` | `q4_0` | Precision of cached keys. Lower precision uses less KV memory and can fit larger contexts; higher precision uses more memory. |
| KV cache type (values) | `--cache-type-v` | `q4_0` | Precision of cached values. Match the key type unless testing a specific memory/quality tradeoff. |
| Prefill batch | `--batch-size` | `8192` | Logical prefill batch. Higher values can speed prompt ingestion but use more memory during prefill. |
| Micro-batch | `--ubatch-size` | `2048` | Physical prefill sub-batch. Higher values can improve prompt-loading speed but increase peak memory; lower it if requests fail under load. |
| Flash attention | `--flash-attn` | On | Fast/memory-efficient attention for large-context direct serving. |
| Generation cap | `-n` / `--predict` / `--n-predict` | `16384` | Server-side default/max tokens to predict. Requests may still pass `max_tokens`; keep this above the reasoning budget so answers are not cut off. |
| Prompt cache | `--cache-prompt` | On | Keeps prompt/KV reuse enabled; leave on for cache-local coding sessions. |
| Cache reuse | `--cache-reuse` | `256` | Cross-divergence KV reuse optimization. Multimodal models may reject it; ordinary text prefix caching remains available when prompt caching is enabled. |
| Multimodal projector | `--no-mmproj` when off | Auto/on | Keeps llama.cpp projector auto-loading by default. Set off for text workloads that should not reserve projector VRAM. |
| Reasoning | `--reasoning`, `--reasoning-format`, `--reasoning-budget` | On, `deepseek`, budget `8192` | Thinking-mode controls for reasoning-capable chat templates. The reasoning budget is part of the generation cap; higher budgets can delay the final answer. |
| Bind port | `--port` | derived per profile | The node-local llama.cpp API port; reserved mesh/proxy ports are rejected. |

Direct vLLM defaults leave every tunable unset so the engine plans from the model and GPU; the model reference is a bare Hugging Face safetensors repository (no `:quant` file tag — vLLM does not load GGUF files in-tree). The server always binds `127.0.0.1`; only the port is profile-controlled. ([REQ-RUN-021](../../sdd/spec/runtime-profiles.md#req-run-021-direct-vllm-custom-profiles)) ([REQ-SEC-013](../../sdd/spec/security.md#req-sec-013-vllm-api-exposure))

Direct vLLM profiles use these settings:

| Setting | vllm serve flag | Default | What it is / does |
| --- | --- | --- | --- |
| Context window | `--max-model-len` | Auto (`0`) | Auto omits the flag so vLLM derives the length from the model config. Pin a value (`>= 4096`) to cap the KV budget; larger reserves more KV memory. |
| Max concurrent sequences | `--max-num-seqs` | Auto | Cap on requests the continuous batcher runs at once. Auto lets vLLM plan it from available KV memory. |
| GPU memory utilization | `--gpu-memory-utilization` | Auto (flag omitted; vLLM's default applies) | Fraction in (0, 1] of VRAM the engine may claim. Lower it when the GPU is shared with other workloads. |
| Compute dtype | `--dtype` | Auto | Follows the checkpoint. `half` is required on pre-Ampere GPUs (compute capability below 8.0) for bf16 checkpoints. |
| Quantization method | `--quantization` | Auto-detect | Override for the checkpoint's quantization method (`awq`, `gptq`, `fp8`, …); vLLM detects it from the checkpoint when unset. |
| Bind port | `--port` | derived per profile | The node-local vLLM API port; reserved mesh/proxy ports are rejected. The host is always `127.0.0.1`. |

### Native Strata profiles

Select **Strata** in the existing model form, choose single-node serving, and supply a supported model reference. For example, `qwen4-35b-a3b:UD-IQ4_XS` selects an upstream catalog build; `unsloth/Qwen4-35B-A3B-GGUF:UD-IQ4_XS` selects a custom repository for that build. Only custom Strata sources use **Hugging Face revision** in **Add Model**. A full 40-digit hexadecimal commit SHA skips the router’s save-time lookup, regardless of letter case. Otherwise, the router resolves the tag or branch (`main` if blank). The resolved commit is stored in lowercase. A newly added profile stays inactive until enabled. ([REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles))

For a custom source, assigned nodes still fetch any uncached Hugging Face metadata and files from the exact read-only `resolvedRevision` commit. In the model drawer, set repository-relative GGUF shard and companion names when selection is ambiguous. Path segments start with a letter, digit, `_`, or `-`, and the repository-relative path is at most 512 characters. ([REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles))

**Vision for custom GGUF models.** CPU vision needs a projector. Automatic selection stops if the pinned revision has more than one projector candidate. In the model drawer, set **Vision projector GGUF** (`strata.projector` in the API) to the exact path relative to the repository root, not a URL. For [Qwen4-35B-A3B Unbound v1.3](https://huggingface.co/nokeepai/Qwen4-35B-A3B-Unbound-GGUF/tree/v1.3), use `mmproj-BF16.gguf` with **Vision reader → CPU**. For text only, set **Vision reader → Off** and clear **Vision projector GGUF** and **Max image tokens** if set. ([REQ-NODE-018](../../sdd/spec/node-agent.md#req-node-018-strata-native-provisioning))

The model drawer and `/api/v1/models/{id}` share validated settings, except the [API-only joint-prefill experiment](api-reference.md#strata-settings-and-resets). For Qwen4 GGUF, the starting defaults are 327,680 context, one slot, INT8 host-backed KV (32,768 GPU-resident cells), 3,072 MiB reserved VRAM, automatic expert caching, RAM-backed PLE, 1,024-token prefill chunks and 4,096 MiB of parked conversation cache with a 12,288 MiB free-RAM floor. Other supported formats only receive applicable settings. Fixed Strata context settings start at 262,144 tokens, subject to the model format’s upper limit. Readiness requires a [live context observation](api-reference.md#heartbeat-metrics-fields) of at least 262,144 tokens even in Auto, or the configured window if higher. That check does not qualify 262K input throughput, memory use, or desktop responsiveness.

The existing drawer shows settings applicable to the selected format. The same fields go inside the API's `strata` block:

| Setting group | Fields |
| --- | --- |
| Serving | `bindPort`, `contextWindow`, `parallel`, `maxQueue`, `queueTimeoutSeconds` |
| Placement and cache | `gpu`, `kv`, `kvStreaming`, `kvResident`, `vramReserveMib`, `expertCache`, `pleIO`, `prefill`, `conversationCacheMib`, `conversationCacheMinFreeMib` |
| Inference | `drafting`, `vision`, `visionTokens`, `effort`, `loop`; sampling stays in the shared top-level `sampling` block. |
| Custom split GGUF source | `revision`, `shard1`, `shard2`, `projector`, `mtpFile`. Use exact repository-relative names to resolve ambiguities. |

A Qwen4 GGUF profile serves one request at a time per node and offers CPU vision where a matching projector is available. Native Qwen4 packs have a different memory layout and do not accept the GGUF-only host KV, expert-cache, PLE placement, or conversation-cache settings. New Qwen4 profiles and explicit prefill resets use 1,024-token chunks. The tested `nokeepai/Qwen4-35B-A3B-Unbound-GGUF:IQ4_XS` defaults to DFlash2 on creation and drafting reset. DFlash2 requires a supported NVIDIA runtime; on other configurations, choose a supported drafting mode. Omitted edits and explicit overrides preserve operator choices. ([REQ-RUN-032](../../sdd/spec/runtime-profiles.md#req-run-032-qwen4-performance-presets)) An explicit drafting or vision selection must match the runtime's observed state before the profile serves traffic.

Mesh uses the standalone `strata-q4-lite` engine for native Qwen4 packs. Starting with Control 0.1.79, Strata can otherwise convert a native tier for its main engine; Mesh selects the standalone path at setup to retain native parallel slots. The GGUF engine path is unchanged. ([REQ-NODE-018](../../sdd/spec/node-agent.md#req-node-018-strata-native-provisioning))

New native Qwen4 Compact profiles default to `int8` KV. Omitting KV on an edit preserves the existing setting. To reset a saved KV override, select **Default** in the drawer. If a legacy profile already shows **Default**, select **int8** explicitly or send `{"strata":{"kv":null}}`. The [Strata CUDA KV mapping report](https://github.com/Niko1221/Strata/issues/8005) and [related `k8v4` report](https://github.com/Niko1221/Strata/issues/8666) implicate 4-bit KV pages; `int8` avoids that suspected path but can use more memory. It does not qualify four-slot capacity or agent tool use. ([REQ-RUN-029](../../sdd/spec/runtime-profiles.md#req-run-029-compact-kv-defaults))

Native Qwen4 CPU vision requires an active reader reported by the running engine, even if Control describes the model as text-only. Mesh uses the supervised launch’s CPU-only flag only when no device is reported. The flag alone does not establish readiness, and conflicting device telemetry blocks it. ([REQ-RUN-027](../../sdd/spec/runtime-profiles.md#req-run-027-managed-native-strata-lifecycle))

Choose **Strata release** under **Settings → Runtime binaries**, then click **Apply runtime versions**. This changes the native release without changing the model profile or node-agent software version. Use an agent release that supports Strata version selection. The baseline is `v0.2.29`; each eligible tag identifies a signed Control-and-engine bundle. Apply skips stale alternatives, including ones that expire while Settings is open. Other valid changes can still save; Strata stays unchanged unless you select an eligible release. The baseline remains available but is not selected automatically. ([REQ-ADM-033](../../sdd/spec/setup-admin.md#req-adm-033-runtime-binary-version-and-install-visibility))

The standard node agent prepares and serves Strata natively on supported Linux x86-64/NVIDIA CUDA hosts with driver 580.65 or newer. Listing a bundle verifies its metadata, not a particular host. The selected engine can require a newer driver or different GPU capabilities. The agent verifies the packages and stores them locally; it does not install a GPU driver or require Docker. Strata binds only to loopback; clients continue to use the existing authenticated Gateway and node proxy. ([REQ-NODE-018](../../sdd/spec/node-agent.md#req-node-018-strata-native-provisioning)) ([REQ-RUN-027](../../sdd/spec/runtime-profiles.md#req-run-027-managed-native-strata-lifecycle))

Strata uses the resolved `<dataDir>/strata` path unless Control blocks it as a system location, such as `/var/lib`. In that case the agent uses `/srv/inference-mesh-strata/<state-hash>`, a separate root per resolved state path. Setup receives `<root>/models/<model-id>` as `--data-dir`; prepared-cache reuse and serving use the same root. `/srv` must be a real, root-owned directory with no group or other write access. Both `/srv/inference-mesh-strata` and its per-state child must be real directories owned by the service user, with no group or other permissions. The node’s listener and config path do not change. ([REQ-NODE-018](../../sdd/spec/node-agent.md#req-node-018-strata-native-provisioning))

If the service cannot create `/srv/inference-mesh-strata`, an administrator must create that directory with mode `0700` and ownership assigned to the service user. The service creates the per-state child. Do not loosen `/srv` permissions.

Allow space for models and native packages. The agent first checks the archive in the selected root against its pinned byte length and SHA-256. On a cache miss after relocation, it tries to make and verify a private copy of the legacy archive. If that fails, it downloads and verifies the package normally. Legacy files stay untouched. ([REQ-NODE-018](../../sdd/spec/node-agent.md#req-node-018-strata-native-provisioning))

## GitHub secrets

The GitHub Actions secret inventory is maintained in the private operations repository:

https://github.com/nikolanovoselec/codeflare-inference-mesh-private

When required secrets, optional secrets, consumers, or REQ backlinks change, update the private README as the source of truth. This public configuration lane intentionally does not duplicate the operational secret matrix.

## GitHub variables

The GitHub Actions variable inventory is maintained in the private operations repository:

https://github.com/nikolanovoselec/codeflare-inference-mesh-private

When deploy variables, defaults, consumers, or REQ backlinks change, update the private README as the source of truth. This public configuration lane intentionally does not duplicate the operational variable matrix.

## SDD config

`mode: unleashed`, `enforce_tdd: true`, and `transition: false` are intentional for this greenfield bootstrap. Implementation begins with RED tests and source anchors are added when REQs move out of `Planned`. ([REQ-REL-001](../../sdd/spec/release-ci.md))

## Source anchors and specification backlinks

| Surface | Specification | Source |
|---|---|---|
| Worker env vars | [security.md](../../sdd/spec/security.md) | `packages/router-worker/wrangler.toml::MAX_REQUEST_BYTES` <!-- @impl: packages/router-worker/wrangler.toml::MAX_REQUEST_BYTES --> |
| Agent release tag | [release-ci.md](../../sdd/spec/release-ci.md) | `packages/router-worker/wrangler.toml::AGENT_RELEASE_TAG` <!-- @impl: packages/router-worker/wrangler.toml::AGENT_RELEASE_TAG --> |
| Workers VPC Network | [router-worker.md](../../sdd/spec/router-worker.md) | `packages/router-worker/wrangler.toml::cf1:network` <!-- @impl: packages/router-worker/wrangler.toml::cf1:network --> |
| Integration Worker environment | [release-ci.md](../../sdd/spec/release-ci.md) | `packages/router-worker/wrangler.toml::codeflare-inference-mesh-router-integration` <!-- @impl: packages/router-worker/wrangler.toml::codeflare-inference-mesh-router-integration --> |
| Agent config | [node-agent.md](../../sdd/spec/node-agent.md) | `packages/node-agent/internal/agent/config.go::Config` <!-- @impl: packages/node-agent/internal/agent/config.go::Config --> |
| Mesh state key | [security.md](../../sdd/spec/security.md) | `packages/router-worker/src/mesh-state.ts::meshKeyFor` <!-- @impl: packages/router-worker/src/mesh-state.ts::meshKeyFor --> |
| Profiles | [runtime-profiles.md](../../sdd/spec/runtime-profiles.md) | `packages/router-worker/src/profiles.ts::DEFAULT_MODEL_PROFILES` <!-- @impl: packages/router-worker/src/profiles.ts::DEFAULT_MODEL_PROFILES --> |
