# API Reference

## Contents

- [Conventions](#conventions)
- [Endpoints](#endpoints)
- [Control-plane API (`/api/v1`)](#control-plane-api-apiv1)
- [Source anchors and specification backlinks](#source-anchors-and-specification-backlinks)

## Conventions

All API responses that represent errors use an OpenAI-style `error` object when they are visible to AI Gateway or OpenAI-compatible clients. Provider routes require the provider token; node routes require setup or node credentials; installer routes contain no permanent secrets. ([REQ-RTR-001](../../sdd/spec/router-worker.md)) ([REQ-SEC-001](../../sdd/spec/security.md))

Public endpoints are rate-limited per route class. A request over its bucket's limit receives `429` with body `{ "error": "rate_limited", "requestId": string }` and a `Retry-After` header, returned before the route handler runs; the per-route Response tables below omit this shared rate-limit `429`. A scheduler miss on `POST /v1/chat/completions` is never a `429`; no eligible node returns `503 no_healthy_node`. ([REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting))

An endpoint that reads a JSON request body rejects a malformed body with `400` `{ "error": "invalid_json", "requestId": string }`; the per-route Response tables below omit this shared `400`. This covers the `/node` and `/api/v1` routes documented here; `POST /v1/chat/completions` performs the same rejection through its own validation (see its Response table). ([REQ-RTR-005](../../sdd/spec/router-worker.md#req-rtr-005-malformed-request-body-handling))

## Endpoints

### GET /health

Returns Worker health for routing and deploy verification.

```http
GET /health
```

**Authentication:** none

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Worker route family is reachable. | JSON health object. |

**Implements:** [REQ-RTR-001](../../sdd/spec/router-worker.md)

### GET /v1/models

Lists public OpenAI-compatible model aliases exposed through the mesh.

```http
GET /v1/models
```

**Authentication:** provider bearer token

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Public aliases of active profiles are listed without exposing internal runtime names; aliases of inactive or retired profiles are excluded. | OpenAI-compatible model list. |
| `401` | Provider token is missing or invalid. | Error object. |

**Implements:** [REQ-GWY-001](../../sdd/spec/gateway.md), [REQ-RUN-001](../../sdd/spec/runtime-profiles.md)

### POST /v1/chat/completions

Forwards an OpenAI-compatible chat completion request to an eligible node.

```http
POST /v1/chat/completions
```

**Authentication:** provider bearer token

**Origin check:** n/a

**Request body:** JSON chat completion body with a public model alias. AI Gateway dynamic-route calls may arrive as `model: "dynamic/codeflare-mesh"`; the router strips the `dynamic/` prefix before profile selection and forwards the active profile's upstream model to the node. MeshLLM profiles need only `model` and messages. Direct profiles (llama.cpp, vLLM, and Strata) also use a session identity so the router can pin the coding session to one cache-local node without storing raw ids: callers may send OpenAI `user` in the grammar `user:<id>|session:<id>`, include metadata visible to the router (`cf-aig-metadata` if forwarded, or a JSON `metadata` body object) with `user` and optional `session` values, or rely on the provider-scoped fallback `ai-gateway/provider-default` when AI Gateway REST dynamic-route log metadata is observability-only and not forwarded.

Sampling parameters the caller leaves unset (`temperature`, `top_p`, `top_k`, `min_p`, `presence_penalty`, and the repetition penalty) are filled from the profile's sampling defaults before forwarding; a caller-supplied value is never overridden. The repetition penalty is forwarded under the serving runtime's name — `repeat_penalty` to llama.cpp nodes, `repetition_penalty` to mesh-llm, vLLM, and Strata — and either caller spelling suppresses the injection. <!-- @impl: packages/router-worker/src/sampling.ts::withSamplingDefaults --> ([REQ-RUN-023](../../sdd/spec/runtime-profiles.md#req-run-023-sampling-parameter-defaults))

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Selected node response is returned; streaming responses stay streamed. | Node response body. |
| `400` | JSON is invalid or `model` is missing. | `{ "error": "invalid_json", "requestId": string }` |
| `401` | Provider token is missing or invalid. | `{ "error": "unauthorized" }` |
| `404` | Public model alias has no configured profile. | `{ "error": "no-profile", "requestId": string }` |
| `413` | Request body exceeds `MAX_REQUEST_BYTES`. | `{ "error": "request_too_large", "requestId": string }` |
| `502` | The selected node could not be reached over Mesh transport. | `{ "error": "node_unreachable", "requestId": string }` |
| `503` | No eligible node is ready to serve, or no upstream token is available. | `{ "error": "no_healthy_node" \| "upstream_token_missing", "requestId": string }` |

**Implements:** [REQ-RTR-002](../../sdd/spec/router-worker.md), [REQ-RTR-003](../../sdd/spec/router-worker.md), [REQ-GWY-003](../../sdd/spec/gateway.md#req-gwy-003-dynamic-route-automation), [REQ-SCH-003](../../sdd/spec/state-scheduling.md), [REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity), [REQ-SCH-005](../../sdd/spec/state-scheduling.md)

### POST /node/claim

Claims a node with a one-time setup token and returns node credentials.

```http
POST /node/claim
```

**Authentication:** setup bearer token

**Origin check:** n/a

**Request body:** JSON node claim body with display name, Mesh IP, inference port, capacity, public models, and active profiles.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | Setup token is consumed and node credentials are created. | Node credentials, desired profile state, optional `meshBootstrap`, optional `desiredAgentVersion`, and `desiredRuntimeVersions`. |
| `400` | Claim body is missing required node fields or has invalid capacity. | `{ "error": "invalid_claim", "fields": string[] }` |
| `401` | Setup token is expired, claimed, missing, or invalid. | Error object. |

**Implements:** [REQ-ADM-003](../../sdd/spec/setup-admin.md), [REQ-NODE-002](../../sdd/spec/node-agent.md), [REQ-NODE-007](../../sdd/spec/node-agent.md), [REQ-RUN-008](../../sdd/spec/runtime-profiles.md)

**Notes:** `desiredAgentVersion` and `desiredRuntimeVersions` follow the [heartbeat contract](#post-nodeheartbeat). ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap)) A claim may return a non-secret `meshBootstrap` directive (`create` or `wait`), but never peer invite credentials. Join material requires a subsequent node-token-authenticated heartbeat. ([REQ-SEC-006](../../sdd/spec/security.md))

### POST /node/heartbeat

Renews the node lease and returns current desired state. Only eligible, current MeshLLM reports can update the mesh invite set.

```http
POST /node/heartbeat
```

**Authentication:** node bearer token

**Origin check:** n/a

**Request body:** JSON heartbeat body with node status, Mesh address, capacity, active profiles, `runtime` (`"meshllm"`, `"llamacpp"`, `"vllm"`, or `"strata"`), `agentVersion`, the node's current `meshId` and `meshToken` (its own invite token, resent on every heartbeat), metrics, and optional `reloadNonce` (echo of an accepted restart).

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The lease is renewed and the report is applied, except that an old-membership or deactivated Strata heartbeat leaves the current report unchanged and cannot shorten the lease. | `ok`, `desiredProfiles`, optional `meshBootstrap`, optional `desiredAgentVersion`, `desiredRuntimeVersions`, optional `reloadNonce` (current reload directive), and `deactivated: true` when deactivated. |
| `400` | A heartbeat field is missing or invalid. | `{ "error": "invalid_heartbeat", "fields": string[] }`. |
| `401` | Node credential is invalid or no longer current, including a legacy credential that expires before the write executes. | `{ "error": "unauthorized" }` |
| `403` | Node is revoked and cannot restore eligibility. | `{ "error": "node_revoked" }` |
| `404` | Node record does not exist. | `{ "error": "unknown_node" }` |

**Implements:** [REQ-NODE-002](../../sdd/spec/node-agent.md), [REQ-NODE-007](../../sdd/spec/node-agent.md), [REQ-NODE-016](../../sdd/spec/node-agent.md#req-node-016-direct-runtime-backend-identity), [REQ-OBS-003](../../sdd/spec/observability.md), [REQ-OBS-013](../../sdd/spec/observability.md#req-obs-013-direct-runtime-capability-reporting), [REQ-RUN-008](../../sdd/spec/runtime-profiles.md), [REQ-SEC-006](../../sdd/spec/security.md), [REQ-ADM-008](../../sdd/spec/setup-admin.md)

**Notes:** Invite-token values (`meshToken`, `joinTokens`) are stored encrypted, never logged, and never surfaced through any admin or status response. ([REQ-SEC-006](../../sdd/spec/security.md)) The `metrics` and `meshBootstrap` shapes are detailed below.

After a membership change, Strata needs a fresh ready heartbeat before routing. ([REQ-ADM-030](../../sdd/spec/setup-admin.md#req-adm-030-node-deactivation-and-activation))

A `reloadNonce` echo acknowledges acceptance, not runtime readiness. An accepted write retires only an exact current match, even if it skips the Strata report. If the legacy credential expires at write time, the Worker rejects the write and leaves the report, lease, and acknowledgement unchanged. Responses to deactivated nodes omit the reload directive. ([REQ-NODE-012](../../sdd/spec/node-agent.md#req-node-012-on-demand-runtime-reload)) `desiredRuntimeVersions` carries selections, not observed versions. It may include `meshllm`, `llamacpp`, `vllm`, `strata`, and `meshllmRepository`. ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap), [REQ-NODE-014](../../sdd/spec/node-agent.md#req-node-014-configurable-runtime-release-source))

#### Heartbeat `metrics` fields

`metrics` carries the MeshLLM status fields alongside the existing runtime-state and throughput fields:

- `meshNodeId` — MeshLLM's own non-secret node id, used only to correlate split-readiness participants with enrolled Codeflare nodes.
- `meshRole` — `coordinator` when the node owns stage 0, `serving-peer` when it owns another stage or MeshLLM reports serving/loading, else `api-client`.
- `readyModels` — the model ids from the node's own `/v1/models` (the mesh-wide union).
- `gpuName`, `gpuMemoryUsedMiB`, and `gpuMemoryTotalMiB` from trusted GPU telemetry. MeshLLM may report rated capacity without used memory; the node agent fills missing used memory from the host GPU tool when available so node projections can render used/total VRAM without using split planner capacity.
- `peerCount`, `splitEnabled`, `stageCount`, `stageAssignments[]` (`stageId`, `stageIndex`, `nodeId`, `layerStart`, `layerEnd`, `state`, optional backend/device fields), `apiReady`, `consoleReady`, and `meshMaxVramGb` (the launched MeshLLM `--max-vram` budget).
- `meshllmVersion` and `llamacppVersion` — installed release backed by runtime or installer evidence, when known. These are separate from `desiredRuntimeVersions`. ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap))
- `llamacppBackend` — verified managed backend family; `unknown` for a custom or host binary whose build is not verified by the installer.
- `vllmVersion` — the installed vLLM version (read from the node's completion marker, so it can disagree with the desired selection mid-upgrade) when the node runs a direct vLLM profile.
- `strataReleaseVersion`, `strataControlVersion`, and `strataEngineVersion` report the verified bundle and components. `strataContextWindow`, `strataDrafting`, and `strataVision` report effective settings. Readiness requires 262,144 observed context tokens or the higher configured window, even in Auto. ([REQ-RUN-027](../../sdd/spec/runtime-profiles.md#req-run-027-managed-native-strata-lifecycle))
- [`strataPlacement`](#native-strata-placement) — optional typed startup observations for a ready native Strata launch. See the shared placement contract for heartbeat validation.
- [`strataDecodeSamples`](#native-strata-decode-samples) — optional, recent native Strata generation observations. Unsupported readings remain absent. ([REQ-OBS-017](../../sdd/spec/observability.md#req-obs-017-native-strata-decode-observations))
- `strataFailedProfileId` and `strataFailedProfileVersion`, when present together, identify the Strata profile generation that reported `lastError`. They do not indicate readiness. Older agents may omit both. ([REQ-OBS-012](../../sdd/spec/observability.md#req-obs-012-runtime-status-detail-surface))
- `platform` and `cudaAvailable` — observed host OS and NVIDIA CUDA probe results; absent when the agent has not probed. ([REQ-NODE-016](../../sdd/spec/node-agent.md#req-node-016-direct-runtime-backend-identity))
- The scheduler's vLLM capability gate fails closed on absent capabilities, so an observed `false` is a real answer distinct from "not reported". ([REQ-SCH-003](../../sdd/spec/state-scheduling.md#req-sch-003-node-eligibility-and-scheduler-miss-responses))
- `multimodal` — true when the current direct model cannot use llama.cpp's cross-divergence reuse optimization; ordinary text prefix caching remains separate.
- `splitReadiness` for split profiles when MeshLLM reports diagnostics: `verdict`, `capacityAdvice` (`requiredBytes`, `aggregateCapacityBytes`, `shortfallBytes`, `eligibleNodeCount`), `participants[]`, `blockers[]`, and `recommendations[]`. Aggregated status adds `routerNodeId`/`displayName` to participants when `meshNodeId` can be matched, so operators see machine names instead of MeshLLM hashes. This distinguishes peer/download problems from planner capacity shortfalls.

#### `meshBootstrap` envelope

When a bootstrap decision is still current and authorized at response time, the router returns `{ "action": "create" | "join" | "wait", "rotation": number, "meshId"?: string, "joinTokens"?: string[] }`. A stale or unauthorized decision is omitted, not converted to `wait`:

- The elected seed receives `create`. An eligible node’s sole self-token does not block election when there is no live seed.
- An authorized non-seed heartbeat receives `join` only when there is an eligible peer invite. It never receives its own invite as a join target.
- A non-seed without a join target receives `wait` if no election gives it `create`. A setup-token claim never returns join credentials. ([REQ-RUN-008](../../sdd/spec/runtime-profiles.md#req-run-008-router-mesh-membership-authority), [REQ-SEC-006](../../sdd/spec/security.md#req-sec-006-mesh-token-lifecycle))

### POST /node/unregister

Lets an authenticated node remove itself from scheduling before shutdown.

```http
POST /node/unregister
```

**Authentication:** node bearer token

**Origin check:** n/a

**Request body:** JSON body with `nodeId`.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Node is marked offline and live eligibility is cleared. | `{ "ok": true }` |
| `400` | `nodeId` is missing. | `{ "error": "invalid_unregister" }` |
| `401` | Node token is invalid. | `{ "error": "unauthorized" }` |
| `403` | Node is revoked and cannot overwrite terminal revocation. | `{ "error": "node_revoked" }` |
| `404` | Node record does not exist. | `{ "error": "unknown_node" }` |

**Implements:** [REQ-OBS-005](../../sdd/spec/observability.md)

### GET /install.sh

Returns a Unix installer for Linux or macOS node agents.

```http
GET /install.sh
```

**Authentication:** none

**Origin check:** n/a

**Query parameters:** Optional `platform=linux|macos`; defaults to `linux`.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Installer downloads from the configured `AGENT_RELEASE_TAG` release and verifies checksums. | Unix shell installer. |

**Implements:** [REQ-ADM-004](../../sdd/spec/setup-admin.md)

### GET /install.ps1

Returns a Windows installer for node agents.

```http
GET /install.ps1
```

**Authentication:** none

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Installer downloads from the configured `AGENT_RELEASE_TAG` release and verifies checksums. | Windows PowerShell installer. |

**Implements:** [REQ-ADM-004](../../sdd/spec/setup-admin.md)

### GET /api/status

Returns redacted localhost dashboard status for the node agent.

```http
GET /api/status
```

**Authentication:** none

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Dashboard status is returned with sensitive config fields redacted. | Dashboard status JSON. |

**Implements:** [REQ-NODE-004](../../sdd/spec/node-agent.md)

**Notes:** This is the node agent's own localhost dashboard status (default port `17777`). It is distinct from the `mesh-llm` console `GET /api/status` (default `127.0.0.1:3131`), which is served by the managed `mesh-llm` process, stays localhost-only on the node, and is never exposed through the router or the mesh. ([REQ-SEC-004](../../sdd/spec/security.md))

### POST /api/runtime/start

Starts the managed local runtime from the node dashboard.

```http
POST /api/runtime/start
```

**Authentication:** dashboard token

**Origin check:** applies

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The start request was acknowledged. After withdrawal or while another replacement owns Strata, the action can be a no-op. This response does not confirm launch or readiness. | `{ "ok": true }`. |
| `403` | Dashboard token is missing/invalid, or browser Origin does not match the dashboard origin. | `forbidden` error body. |
| `409` | Runtime control was requested when no managed runtime controller is available. | `runtime controller unavailable` error body. |
| `502` | Runtime controller returned an error. | Controller error body. |

**Implements:** [REQ-NODE-004](../../sdd/spec/node-agent.md), [REQ-SEC-008](../../sdd/spec/security.md), [REQ-RUN-027](../../sdd/spec/runtime-profiles.md#req-run-027-managed-native-strata-lifecycle)

**Notes:** Browser runtime-control requests with an `Origin` header must match the localhost dashboard origin; no-Origin localhost clients are allowed. ([REQ-SEC-008](../../sdd/spec/security.md)) <!-- @impl: packages/node-agent/internal/agent/dashboard.go::dashboardControlAllowed -->

### POST /api/runtime/stop

Stops the managed local runtime from the node dashboard.

```http
POST /api/runtime/stop
```

**Authentication:** dashboard token

**Origin check:** applies

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Managed runtime stop succeeded. | `{ "ok": true }`. |
| `403` | Dashboard token is missing/invalid, or browser Origin does not match the dashboard origin. | `forbidden` error body. |
| `409` | Runtime control was requested when no managed runtime controller is available. | `runtime controller unavailable` error body. |
| `502` | Runtime controller returned an error. | Controller error body. |

**Implements:** [REQ-NODE-004](../../sdd/spec/node-agent.md), [REQ-SEC-008](../../sdd/spec/security.md)

**Notes:** Browser runtime-control requests with an `Origin` header must match the localhost dashboard origin; no-Origin localhost clients are allowed. ([REQ-SEC-008](../../sdd/spec/security.md)) <!-- @impl: packages/node-agent/internal/agent/dashboard.go::dashboardControlAllowed -->

### POST /api/runtime/restart

Restarts the managed local runtime from the node dashboard.

```http
POST /api/runtime/restart
```

**Authentication:** dashboard token

**Origin check:** applies

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The restart request was acknowledged. After withdrawal or while another replacement owns Strata, the action can be a no-op. This response does not confirm launch or readiness. | `{ "ok": true }`. |
| `403` | Dashboard token is missing/invalid, or browser Origin does not match the dashboard origin. | `forbidden` error body. |
| `409` | Runtime control was requested when no managed runtime controller is available. | `runtime controller unavailable` error body. |
| `502` | Runtime controller returned an error. | Controller error body. |

**Implements:** [REQ-NODE-004](../../sdd/spec/node-agent.md), [REQ-SEC-008](../../sdd/spec/security.md), [REQ-RUN-027](../../sdd/spec/runtime-profiles.md#req-run-027-managed-native-strata-lifecycle)

**Notes:** Browser runtime-control requests with an `Origin` header must match the localhost dashboard origin; no-Origin localhost clients are allowed. ([REQ-SEC-008](../../sdd/spec/security.md)) <!-- @impl: packages/node-agent/internal/agent/dashboard.go::dashboardControlAllowed -->

Disconnecting does not cancel an accepted Strata restart. Withdrawal, replacement, or node deactivation invalidates the pending restart, even if the same assignment later returns. ([REQ-RUN-027](../../sdd/spec/runtime-profiles.md#req-run-027-managed-native-strata-lifecycle))

## Control-plane API (`/api/v1`)

The `/api/v1` surface lets fleet managers and MDM systems orchestrate the mesh programmatically. It authenticates with a scoped, revocable **automation key** presented as a bearer token — no Cloudflare Access session — and the `/api/v1/*` paths are covered by the machine Access-bypass, so automation reaches them from anywhere. Every `/api/v1` request is metered by a dedicated `api` rate-limit bucket keyed by a hash of the automation key, so one caller's burst cannot spend another's budget. Over-limit requests receive the shared `429`, and a malformed JSON body the shared `400` `invalid_json`, both described in [Conventions](#conventions). ([REQ-API-001](../../sdd/spec/control-plane-api.md#req-api-001-automation-credentials), [REQ-API-002](../../sdd/spec/control-plane-api.md#req-api-002-control-plane-access-and-status))

An admin mints automation keys with `POST /api/v1/keys` (which itself requires an admin credential). The key-management API accepts either the admin's Access session or the admin bearer credential, so operators can clean up machine keys from automation even after Access is provisioned; other human admin routes still require Access outside break-glass recovery. The secret is returned once at creation — store it securely, because it is never retrievable again.

List active keys with `GET /api/v1/keys`, revoke one with `DELETE /api/v1/keys/{id}` (a revoked key stops authenticating immediately), or rotate one with `POST /api/v1/keys/{id}/rotate` (issues a fresh secret and retires the old key). Admins can also create, rotate, and revoke keys from the console **Settings → API keys** panel under their Access session, rather than calling the API by hand. ([REQ-ADM-022](../../sdd/spec/setup-admin.md#req-adm-022-api-key-management-console))

The full fleet lifecycle is drivable from these endpoints alone. First, bootstrap a fleet — mint a key, read status, enroll machines, and list nodes:

```bash
BASE=https://mesh.example.com

# 1. Mint an automation key (admin credential required); capture the one-time secret.
KEY=$(curl -s -X POST "$BASE/api/v1/keys" \
  -H "authorization: Bearer $ADMIN_TOKEN" | jq -r .token)
AUTH="authorization: Bearer $KEY"

# 2. Read a fleet snapshot.
curl -s "$BASE/api/v1/status" -H "$AUTH"

# 3. Mint an enrollment token and run the installer on each machine (see the installer routes).
SETUP=$(curl -s -X POST "$BASE/api/v1/enrollment-tokens" -H "$AUTH" | jq -r .setupToken)

# 4. List nodes, filtering and paginating a large fleet.
curl -s "$BASE/api/v1/nodes?status=online&limit=100" -H "$AUTH"
```

Then operate and retire — configure and switch on a model, pin the agent version, poll events, and decommission nodes:

```bash
# 5. Configure a model (context window + VRAM budget), switch it on, and pin the fleet's node-agent version.
curl -s -X POST "$BASE/api/v1/models/mesh-smoke-qwen25-1.5b" \
  -H "$AUTH" -H "content-type: application/json" -d '{"contextWindow":8192,"maxVramGb":20}'
curl -s -X POST "$BASE/api/v1/models/mesh-smoke-qwen25-1.5b/enable" -H "$AUTH"
curl -s -X PUT "$BASE/api/v1/agent-version" \
  -H "$AUTH" -H "content-type: application/json" -d '{"version":"v1.2.0"}'

# 6. Poll operational events for monitoring; advance with the returned cursor.
curl -s "$BASE/api/v1/events?since=0&limit=100" -H "$AUTH"

# 7. Decommission a node so it must re-enroll.
curl -s -X DELETE "$BASE/api/v1/nodes/{nodeId}" -H "$AUTH"

# 8. Revoke the automation key when the automation is retired.
curl -s -X DELETE "$BASE/api/v1/keys/{keyId}" -H "authorization: Bearer $ADMIN_TOKEN"
```

### POST /api/v1/keys

Mints a new automation key. Requires an admin credential; the secret is returned once.

```http
POST /api/v1/keys
```

**Authentication:** admin Access session or admin bearer credential

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | A new automation key was minted. | `{ "id": string, "token": string, "createdAt": number }` — `token` is shown only here. |
| `401` | No valid admin credential was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-001](../../sdd/spec/control-plane-api.md#req-api-001-automation-credentials)

### GET /api/v1/keys

Lists the active automation keys. Requires an admin credential; secrets are never returned.

```http
GET /api/v1/keys
```

**Authentication:** admin Access session or admin bearer credential

**Origin check:** n/a (read-only admin-key listing; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The active automation keys. | `{ "keys": [{ "id": string, "createdAt": number }] }`. |
| `401` | No valid admin credential was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-001](../../sdd/spec/control-plane-api.md#req-api-001-automation-credentials)

### DELETE /api/v1/keys/{id}

Revokes an automation key by id. Requires an admin credential; the key stops authenticating immediately.

```http
DELETE /api/v1/keys/{id}
```

**Authentication:** admin Access session or admin bearer credential

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The key was revoked. | `{ "ok": true, "id": string }`. |
| `401` | No valid admin credential was presented. | `unauthorized` error body. |
| `404` | No automation key with that id exists. | `not_found` error body. |

**Implements:** [REQ-API-001](../../sdd/spec/control-plane-api.md#req-api-001-automation-credentials)

### POST /api/v1/keys/{id}/rotate

Rotates an automation key: retires the named key and issues a replacement in one step, so the previous secret stops authenticating immediately. Requires an admin credential. The new secret is returned exactly once.

```http
POST /api/v1/keys/{id}/rotate
```

**Authentication:** admin Access session or admin bearer credential

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | The key was rotated. | `{ "id": string, "token": string, "createdAt": number, "rotatedFrom": string }` — `token` is the new secret, shown once. |
| `401` | No valid admin credential was presented. | `unauthorized` error body. |
| `404` | No automation key with that id exists. | `not_found` error body. |

**Implements:** [REQ-API-001](../../sdd/spec/control-plane-api.md#req-api-001-automation-credentials)

### GET /api/v1/status

Returns a fleet status snapshot to an authenticated automation caller.

```http
GET /api/v1/status
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Fleet snapshot. | `{ "generatedAt": number, "nodes": { "total": number, "online": number }, "models": { "total": number, "active": number }, "runtimeVersions": { "meshllm": string, "llamacpp": string, "vllm": string, "strata": string }, "runtimeInstalls": RuntimeInstallStatus[], "lastSpeedTest"?: LastSpeedTestSummary, "lastSpeedTests"?: Record<string, LastSpeedTestSummary>, "agentVersion"?: string, "details"?: { "nodes": ApiNode[], "profiles": ApiModel[], "profileReadiness": ProfileReadiness[], "meshHealth": MeshHealthEntry[] } }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

`nodes.online` counts online heartbeat records. In detailed status, `profileReadiness.ready` requires both the router’s `Serving` verdict and readiness for that profile. Pending and failed checks do not count as ready.

**Notes:** `lastSpeedTest`, when present, carries `{ at, requestId, model, nodeId?, requestedPromptTokens, requestedMaxTokens, promptTokens, completionTokens, promptTokensEstimated, completionTokensEstimated, promptTokensPerSecond, generationTokensPerSecond, timeToFirstTokenMs, generationMs, totalMs, cacheTokens? }`; `lastSpeedTests` maps each resolved profile id to its own latest summary of the same shape, and `lastSpeedTest` is the newest entry (a record stored before the per-model map existed surfaces as the seed entry). Add `?detail=full` or `?include=details` to include redacted operational details for automation: per-node runtime installs/metrics, profile readiness, profile metadata, mesh health, and stage/layer ownership. The detailed shape still excludes secrets.

Detailed status may include [native Strata placement](#native-strata-placement) and [decode observations](#native-strata-decode-samples) in `details.nodes[].metrics`.

Detailed status includes `details.nodes[].metrics.strataRecovery` when reported, with the [same values as the node list](#get-apiv1nodes).

**Implements:** [REQ-API-002](../../sdd/spec/control-plane-api.md#req-api-002-control-plane-access-and-status)

### POST /api/v1/speed-test

An ordinary Speed Test runs a bounded synthetic prompt through the router's direct scheduling path, returns prompt-ingestion and generation throughput for automation, and stores non-timeout results keyed by the resolved profile id in the per-model Speed Test map returned by status endpoints. This bypasses AI Gateway and measures the Worker → node-agent → runtime leg. The synthetic prompt starts with a per-request nonce so raw ingestion is not dominated by prompt-cache reuse.

```http
POST /api/v1/speed-test
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** Without `longContext`, the ordinary test accepts an optional JSON body. `model` selects the callable model and defaults to `codeflare-mesh`. `promptTokens` is clamped from `64` to `8192` and defaults to `2048`; `maxTokens` is clamped from `16` to `512` and defaults to `160`.

**Response**

Ordinary Speed Test:

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Speed test result, partial if the deadline elapsed. | `{ model, nodeId?, cacheTokens?, promptChars, requestedPromptTokens, requestedMaxTokens, timingsMs, tokens, throughput, chunks, outputChars, usage, upstreamTimings, timedOut }`. `timingsMs` is end-to-end wall-clock; Each `throughput` rate uses the reported upstream rate (`prompt_per_second` or `predicted_per_second`), then derives from the corresponding positive upstream duration (`prompt_ms` or `predicted_ms`), then falls back to router wall-clock timing. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No profile matched the model. | `no-profile` error body. |
| `502` | The selected node could not be reached over Mesh transport. | `node_unreachable` error body. |
| `503` | No eligible node is ready to serve, or the node upstream token is not configured. | `no_healthy_node` or `upstream_token_missing` error body. |

For both modes, `tokens.promptEstimated` and `tokens.completionEstimated` are set independently. Each is `true` when neither upstream usage nor timing metadata supplies its corresponding count. Estimated counts cannot qualify a long-context batch.

**Implements:** [REQ-API-009](../../sdd/spec/control-plane-api.md#req-api-009-programmatic-speed-test), [REQ-ADM-034](../../sdd/spec/setup-admin.md#req-adm-034-direct-router-speed-test)

<a id="long-context-speed-test"></a>

**Long-context request.** Send an explicit model alias with `longContext: { "promptChars": 131072, "streams": 1 }`. `promptChars` accepts integers from 8,192 to 1,850,000; `streams` accepts `1` for calibration or `4` for qualification. Each stream has its own synthetic prompt, a 512-token output cap, a 1 MiB incoming SSE byte ceiling and a cumulative 32,768-character ceiling for decoded content and reasoning text combined. Character count is exact; token count depends on the runtime. Inference has a deadline of at most 15 minutes. This mode does not update ordinary Speed Test history. <!-- @impl: packages/router-worker/src/long-context-test.ts::runLongContextTest -->

**Admission.** The selected four-slot native Strata INT8 profile requires at least 262,657 configured context positions: 262,144 input tokens, 512 output tokens, and one additional position. The router requires exactly one eligible candidate with both heartbeat request counts at zero. It does not try alternate nodes. The compatible proxy must acknowledge the matching reservation after verifying the current Strata assignment and idle state. If admission does not answer or replies `204` without matching acknowledgment, the router does not dispatch inference and attempts to release the reservation. <!-- @impl: packages/router-worker/src/long-context-test.ts::runLongContextTest -->

**Lease lifecycle.** A release request does not certify that the runtime drained. Readiness loss revokes benchmark forwarding, but a started batch still excludes ordinary traffic on that runtime until verified idle, confirmed replacement, or lease expiry. The 15-minute lease also bounds reserved response writes through HTTP finalization. ([REQ-NODE-003](../../sdd/spec/node-agent.md#req-node-003-upstream-proxy)) <!-- @impl: packages/node-agent/internal/agent/proxy_batch.go::pruneBatchLocked -->

| Status | Long-context outcome |
| --- | --- |
| `200` | Batch admitted; the response sends JSON whitespace while running and ends with the result object. Check each stream and `qualified`; the HTTP status alone does not mean inference succeeded. |
| `400` | Missing model or invalid `longContext` options (`invalid_long_context_test`). |
| `401` | No valid automation key. |
| `404` | No matching callable profile (`no-profile`). |
| `409` | The profile cannot serve this test (`long_context_profile_ineligible`), or the unique-candidate, heartbeat idle, or live admission check rejects the batch (`long_context_requires_one_idle_node`). |
| `503` | Live admission is unavailable, including on an older node agent (`long_context_admission_unavailable`). |

**Measurement.** The result includes `requestId`, `model`, `nodeId`, `profileId`, `profileVersion` (the revision verified at admission), `promptChars`, `streams`, `targetPromptTokens`, `maxTokens`, `overlapMs`, `qualified`, and `results`. Each stream reports `requestId`, `status`, `complete`, `timedOut`, and `elapsedMs`, including on failure. A stream is `complete` only with an in-budget `[DONE]`, finish reason `stop` or `length`, and no timeout or output-limit exit. HTTP 200 confirms admission, not completion. When parsing returns a measurement, the row includes `tokens`, plus router wall-clock `timingsMs` if output text was observed. The wall-clock `timingsMs.generation` is the positive span between the first and last observed text events, including reasoning-only events, excluding any delay before the final usage or `[DONE]` frame. It is omitted without a positive span. <!-- @impl: packages/router-worker/src/long-context-test.ts::runLongContextTest -->

The optional `throughput.promptTokensPerSecond` and `throughput.generationTokensPerSecond` each retain the latest finite positive rate from accepted frames, even if its token count is estimated. Without a reported rate, derivation requires the corresponding measured count and positive timing: upstream duration if available, otherwise router TTFT for prompt throughput or the observed text span, including reasoning-only events, for generation. Rates with insufficient evidence or non-finite derived values are omitted. <!-- @impl: packages/router-worker/src/long-context-test.ts::measuredRates -->

Counts marked with `tokens.promptEstimated` or `tokens.completionEstimated` are diagnostic estimates only. `limitExceeded: true` marks an incomplete stream stopped by the incoming SSE byte ceiling or the combined decoded content and reasoning text ceiling. A frame exceeding that text ceiling contributes no measurements. `cacheTokens`, `finishReason`, `firstContentMs` and `lastContentMs` appear only when observed; text offsets are relative to batch start at the router and include reasoning-only events. A missing, invalid or conflicting cache measurement is not a verified zero. Bytes after an in-budget `[DONE]` do not affect measurements or the byte ceiling, even in the same read. A terminator beyond the byte ceiling cannot complete the stream. <!-- @impl: packages/router-worker/src/speed-test.ts::measureSpeedStream -->

**Strata timings.** The result may include `strataTiming.requests` with up to the number of submitted streams. `order` is the one-based order of observed Strata queue events in the lease, not native queue position or Mesh stream number. `queuedMs`, optional `readingMs` (prompt-read start), and optional `firstTokenMs` (runtime first token, not router-visible output) are offsets from the node’s pre-dispatch baseline. Optional `slot` is a zero-based native slot number; different requests can reuse a slot. ([REQ-OBS-018](../../sdd/spec/observability.md#req-obs-018-strata-long-context-slot-timing))

The node collects timing from readiness samples under the verified lease. It can return captured timing briefly after normal drain without extending the reservation. Missing or conflicting `readingMs`, `firstTokenMs`, or `slot` values are omitted without discarding independent measurements. Prompt-read and first-token timestamps are checked for order before conversion to milliseconds; inconsistent pairs are omitted. Invalid required queue evidence, malformed or discontinuous sequences, or uncertain instance, request, or lease attribution suppresses the entire timeline. <!-- @impl: packages/node-agent/internal/agent/strata_batch_timing.go::observe -->

A gap between events in a verified sample is a sample-level failure. Sample-level failures are detected before caching and invalidate timing for the affected lease even if a later poll succeeds. <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::pollStrataLive --> The lease reader allows valid replay of previously seen events in rolling samples, but rejects a gap between the last observed event and the first new one. <!-- @impl: packages/node-agent/internal/agent/strata_batch_timing.go::observe -->

Short runs may have no sample. An unavailable sample alone does not invalidate timing already captured for the lease. <!-- @impl: packages/node-agent/internal/agent/strata_batch_timing.go::timingRows --> Timing does not affect admission or qualification, and the result includes no raw runtime IDs or logs. <!-- @impl: packages/node-agent/internal/agent/strata_batch_timing.go::serveProxyBatchTiming -->

**Qualification.** A passing batch has four complete streams, at least 262,144 measured input tokens each, an observed `cacheTokens: 0` and positive measured output in every stream. `overlapMs` is the interval common to all router-observed text spans, or zero when absent. A pass requires positive overlap. `aggregateTokensPerSecond` is returned on a pass and divides total output by the first-to-last text span across the batch; it is not a solo decode rate. ([REQ-API-009](../../sdd/spec/control-plane-api.md#req-api-009-programmatic-speed-test))

### POST /api/v1/enrollment-tokens

Mints a node enrollment (setup) token for programmatic provisioning at scale. Accepts an automation key or an admin credential.

```http
POST /api/v1/enrollment-tokens
```

**Authentication:** automation key or admin

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | A setup token was minted. | `{ "setupToken": string, "expiresAt": number }` — the token expires 24 hours after issue. |
| `401` | Neither an automation key nor an admin credential was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-003](../../sdd/spec/control-plane-api.md#req-api-003-programmatic-enrollment)

### GET /api/v1/nodes

Lists the fleet as machine-facing node projections. Supports filtering, search, and id-cursor pagination. Token verifiers and internal ports are never returned. Revoked nodes are never listed — a revoked node is on its way out of the fleet.

```http
GET /api/v1/nodes?status={status}&q={search}&limit={n}&cursor={id}
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Query parameters:** `status` (exact node status: `online`, `offline`, `draining` — revoked nodes are excluded from every listing, so `revoked` never matches even if a tombstone row survives a mid-revoke failure), `q` (case-insensitive match on node id or display name), `limit` (page size, default 100, max 1000), `cursor` (return nodes with id greater than this value).

Each response uses the same final heartbeat snapshot for the raw `status` filter, page and `nextCursor` selection, returned `status`, and heartbeat-based part of `displayStatus`.

`NodeProjection.metrics`, when present, includes the node's runtime metrics. GPU fields use MiB units: `gpuMemoryUsedMiB` is current trusted GPU memory in use when known, and `gpuMemoryTotalMiB` is trusted card/system GPU memory capacity when known. MeshLLM split-readiness participant capacity is never substituted for these fields.

`NodeProjection.runtimeInstall` reports the node runtime binary state for automation and UI parity: `{ "runtime": "meshllm" | "llamacpp" | "vllm" | "strata", "desiredVersion"?: string, "installedVersion": string | null, "state": "pending" | "installing" | "installed" | "failed", "error": string | null }`. For Strata, `desiredVersion` and `installedVersion` are bundle tags; the installed tag is unknown until reported by the agent. `metrics` keeps the separately observed Control and engine versions.

When reported, `metrics.strataRecovery` distinguishes `unloaded` (Control reported no loaded engine at the last observation), `restarting`, `recovered` (last recovery succeeded), and `failed`. These are last-reported observations, not live health checks or evidence of a CUDA or OOM cause. ([REQ-OBS-015](../../sdd/spec/observability.md#req-obs-015-strata-recovery-diagnostics))

`NodeProjection.meshId` is the machine group the node serves; a newly claimed node joins the default mesh, and reassignment goes through `POST /api/v1/nodes/{id}/reconfigure`. ([REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership))

`NodeProjection.displayStatus` is shared by the console and automation: `Serving` requires reported runtime readiness and confirmed router reachability over the private inference path. A bounded, credential-free check verifies the path, not successful generation. An otherwise ready node with a failed check or rejected mesh destination shows `Disconnected`; one without fresh reachability evidence shows `Preparing`. A fresh successful check restores `Serving` while readiness still qualifies. `Disconnected` also covers a checking-in machine without a ready runtime. `Offline` means the node is not checking in; `Error`, `Deactivated`, `Removed`, and `Draining` retain their existing meanings. The raw heartbeat `status` is separate. ([REQ-ADM-020](../../sdd/spec/setup-admin.md#req-adm-020-node-status-clarity-and-filtering), [REQ-API-004](../../sdd/spec/control-plane-api.md#req-api-004-programmatic-node-management))

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | A page of node projections. | `{ "nodes": NodeProjection[], "nextCursor": string \| null }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-004](../../sdd/spec/control-plane-api.md#req-api-004-programmatic-node-management), [REQ-API-012](../../sdd/spec/control-plane-api.md#req-api-012-node-list-querying), [REQ-SEC-002](../../sdd/spec/security.md)

<a id="native-strata-placement"></a>

**Native Strata placement.** Node projections may include `metrics.strataPlacement` while Mesh considers the reported native launch current and serving. The diagnostic is omitted after heartbeat expiry or when the loaded profile revision no longer qualifies for serving, even if other last-reported metrics remain visible.

| Optional field | Meaning |
| --- | --- |
| `vramExperts` | Startup count of experts in GPU VRAM. |
| `nonVramExperts` | Startup count outside VRAM, including any SSD-staged experts. |
| `ssdExperts` | Experts reported as staged from SSD. The generic no-drive message supplies zero only if there is no explicit SSD reading. |
| `pinnedRamExperts` | Non-VRAM experts minus SSD experts. Returned only when both inputs are known. |
| `effectiveReserveMib` | Observed startup VRAM floor in MiB, not the requested profile setting. |

An omitted field means its value was not verified for this report, not that it was zero. Disagreeing explicit readings cause the affected value and any fields derived from it to be omitted. Older agents may omit the entire diagnostic. Raw logs are not included. ([REQ-OBS-016](../../sdd/spec/observability.md#req-obs-016-native-strata-expert-placement-diagnostics))

Log-derived reserve and RAM/SSD placement are reported only when the agent can attribute them to the initial ready engine from a complete, single-attempt startup log. If a retry, restart, or incomplete capture makes that uncertain, those fields are omitted. Independently verified expert counts can still be reported whenever log-derived fields are withheld. Later heartbeats may add verified fields without a relaunch.

**Heartbeat validation:** Send `strataPlacement` only with `runtimeKind: "strata"`, `runtimeState: "ready"`, `apiReady: true`, a nonempty `loadedProfileId`, and a positive safe-integer `loadedProfileVersion`. The object must contain at least one field from the table, no unknown fields, and only non-negative safe integers (up to 9,007,199,254,740,991).

If both `ssdExperts` and `nonVramExperts` are present, `ssdExperts` must not exceed `nonVramExperts`. If `pinnedRamExperts` is present, both inputs are required and it must equal `nonVramExperts - ssdExperts`. Invalid reports receive HTTP `400` with `error: "invalid_heartbeat"` and `metrics` in `fields`.

<a id="native-strata-decode-samples"></a>

**Native Strata decode observations.** Authenticated automation responses that return a `NodeProjection`, such as node list, node detail, and full status, may include `metrics.strataDecodeSamples` for a serving native Strata assignment. Each observation pairs Strata's latest hardware snapshot with a probe that reported generation in progress. The router console and node-local dashboard omit this field. ([REQ-OBS-017](../../sdd/spec/observability.md#req-obs-017-native-strata-decode-observations))

| Field | Meaning |
| --- | --- |
| `observedAt` | Agent's probe time in Unix milliseconds, not a sensor timestamp or request identifier. |
| `gpuUtilPercent` | GPU utilization, 0 to 100. |
| `gpuPcieRxMiBPerSecond` | Traffic received by the GPU over PCIe, in MiB/s. |
| `hostDiskReadMiBPerSecond` | Host-wide disk read rate in MiB/s, not a measure of Strata's own SSD reads. |

Each observation contains one or more supported readings. Omitted readings are unavailable, not zero; an observed zero is retained. Device and host rates include other workloads. Mesh omits observations older than 45 seconds or ahead of the router clock, and hides the field when nothing fresh remains, the stored value is incompatible, or the assignment is no longer serving. Agent heartbeats may carry observations after a request ends; compare `observedAt` with the benchmark's generation window. ([REQ-OBS-017](../../sdd/spec/observability.md#req-obs-017-native-strata-decode-observations))

**Heartbeat validation:** Send the field only with the same ready Strata identity fields as [placement](#native-strata-placement). The array must contain 1–12 observations with strictly increasing positive safe-integer `observedAt` values and at least one finite, non-negative reading per observation. Omit the field when no observations are available, including on older agents; do not send an empty array. Invalid reports, including unknown fields or out-of-range readings, receive HTTP `400` with `error: "invalid_heartbeat"` and `metrics` in `fields`. ([REQ-OBS-017](../../sdd/spec/observability.md#req-obs-017-native-strata-decode-observations))

### GET /api/v1/nodes/{id}

Returns a single node projection with [native Strata placement](#native-strata-placement) and [decode observations](#native-strata-decode-samples) when available.

```http
GET /api/v1/nodes/{id}
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The node projection. | `{ "node": NodeProjection }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No node with that id exists, or the node is revoked (treated as gone here; only `DELETE` can still reach a tombstone to reap it). | `not_found` error body. |

**Implements:** [REQ-API-004](../../sdd/spec/control-plane-api.md#req-api-004-programmatic-node-management)

### DELETE /api/v1/nodes/{id}

Decommissions a node: deletes its record and revokes its node and mesh tokens so it disappears from the fleet at once, must re-enroll, and can no longer authenticate. It reaches even a revoked tombstone row, so a node left behind by a mid-revoke failure can still be reaped.

```http
DELETE /api/v1/nodes/{id}
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The node's node and mesh tokens are revoked and the node record is deleted (`node_revoked` audit event), so it disappears from the fleet and can no longer authenticate. | `{ "ok": true, "id": string }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No node with that id exists. | `not_found` error body. |

**Implements:** [REQ-API-004](../../sdd/spec/control-plane-api.md#req-api-004-programmatic-node-management)

### POST /api/v1/nodes/{id}/reconfigure

Sets a persistent node display name, a per-node VRAM override (capping that node's inference VRAM below the model's global budget), and/or the node's mesh assignment. Requires an automation key. The display name is stored in D1 and survives heartbeats; the override and mesh assignment apply to the desired profiles the node receives on its next heartbeat.

```http
POST /api/v1/nodes/{id}/reconfigure
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** `{ "displayName"?: string, "maxVramGbOverride"?: number | null, "meshId"?: string }` — a non-blank `displayName` renames the node; a number `≥ 0` caps this node (0 = uncapped on this node); `null` clears the override so the node follows the model's global budget; `meshId` must name an existing mesh and moves the node to that machine group. A mesh change records `node_mesh_assigned` with `{ "from": string, "to": string }` and withdraws the departed membership. See [retrying departure cleanup](#retrying-departure-cleanup).

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The node was reconfigured. | `{ "ok": true, "node": NodeProjection }` — the projection includes `displayName`, `maxVramGbOverride` (`null` when unset), and `meshId`. |
| `400` | The display name was blank/non-string, the override was a negative or non-numeric value, or `meshId` named no existing mesh. | `invalid_display_name` / `invalid_max_vram` / `unknown_mesh` error body. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No node with that id exists, or the node is revoked (a revoked tombstone is treated as gone). | `unknown_node` error body. |

**Implements:** [REQ-ADM-023](../../sdd/spec/setup-admin.md#req-adm-023-per-node-settings), [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership)

### POST /api/v1/nodes/{id}/deactivate

Deactivates a node: it stays enrolled and keeps heartbeating, but its membership is withdrawn and it is excluded from inference selection. Reversible with `activate`. Requires an automation key.

```http
POST /api/v1/nodes/{id}/deactivate
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The node is marked `deactivated`; its next heartbeat receives an empty desired-profile set and the `deactivated` signal, so the agent stops its managed runtime and does not relaunch while deactivated. | `{ "ok": true, "node": NodeProjection }` (the projection includes `deactivated: true`). |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No node with that id exists, or the node is revoked. | `unknown_node` error body. |

**Implements:** [REQ-ADM-030](../../sdd/spec/setup-admin.md#req-adm-030-node-deactivation-and-activation), [REQ-NODE-011](../../sdd/spec/node-agent.md#req-node-011-deactivated-nodes-run-no-model)

#### Retrying departure cleanup

Reassignment and deactivation commit the change and its audit before cleaning up stored invites. A cleanup error does not roll back either. If the key is unavailable, the request can succeed while cleanup remains pending. Restore the key that encrypted the stored state before retrying. ([REQ-ADM-023](../../sdd/spec/setup-admin.md#req-adm-023-per-node-settings), [REQ-ADM-030](../../sdd/spec/setup-admin.md#req-adm-030-node-deactivation-and-activation))

To retry reassignment cleanup, verify the current assignment and send an authorized config or reconfigure request containing only `meshId`, for example `{"meshId":"default"}` for a node in the default mesh. Saving an unchanged selection in the console omits `meshId` and does not retry cleanup. To retry deactivation cleanup, repeat the authorized deactivation request if the node should stay deactivated.

A retry skips the membership transition and its audit only if the requested state still matches when the router applies it. Otherwise, it starts a new transition. A successful reconfigure still records `node_reconfigured`; any other supplied settings also apply. Coordinate with other operators before retrying. Cleanup affects only recorded departures and preserves newer invites and seeds. ([REQ-ADM-023](../../sdd/spec/setup-admin.md#req-adm-023-per-node-settings), [REQ-ADM-030](../../sdd/spec/setup-admin.md#req-adm-030-node-deactivation-and-activation))

### POST /api/v1/nodes/{id}/activate

Clears a node's deactivation. Its next heartbeat carries the desired profiles again, so the agent can start the selected managed runtime. Requires an automation key.

```http
POST /api/v1/nodes/{id}/activate
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The `deactivated` flag is cleared but the response does not confirm runtime readiness. | `{ "ok": true, "node": NodeProjection }` (the projection includes `deactivated: false`). |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No node with that id exists, or the node is revoked. | `unknown_node` error body. |

**Implements:** [REQ-ADM-030](../../sdd/spec/setup-admin.md#req-adm-030-node-deactivation-and-activation), [REQ-NODE-011](../../sdd/spec/node-agent.md#req-node-011-deactivated-nodes-run-no-model)

### POST /api/v1/nodes/{id}/reload

Records a one-shot request to restart the node's selected managed runtime without SSH or decommissioning the node. This is the automation twin of the console's Force Reload control. Requires an automation key.

```http
POST /api/v1/nodes/{id}/reload
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | A one-shot reload request is recorded. This does not confirm a relaunch or readiness. | `{ "ok": true, "reloadNonce": string }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No node with that id exists, or the node is revoked. | `unknown_node` error body. |

**Implements:** [REQ-ADM-032](../../sdd/spec/setup-admin.md#req-adm-032-node-force-reload), [REQ-NODE-012](../../sdd/spec/node-agent.md#req-node-012-on-demand-runtime-reload)

The router sends the current nonce until the agent accepts and echoes it or a newer request replaces it. Delivery pauses while the node is deactivated and resumes for any outstanding request on reactivation. Repeated delivery does not schedule another restart. Withdrawal, replacement, or deactivation may supersede an accepted Strata restart. ([REQ-NODE-012](../../sdd/spec/node-agent.md#req-node-012-on-demand-runtime-reload))

### GET /api/v1/meshes

Lists the machine groups (meshes) with their route aliases and membership counts. The automation twin of `GET /admin/meshes`, with the identical response shape.

```http
GET /api/v1/meshes
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Meshes listed, the implicit default mesh first. | `{ "meshes": [{ "id": string, "name": string, "alias": string, "machineCount": number, "modelCount": number, "createdAt"?: number }] }` — `alias` is the mesh's stable route (`codeflare-mesh` for the default mesh, `codeflare-mesh-<id>` otherwise); `createdAt` is absent on the implicit default mesh. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-001](../../sdd/spec/runtime-profiles.md#req-run-001-stable-public-model), [REQ-API-011](../../sdd/spec/control-plane-api.md#req-api-011-programmatic-mesh-management)

### POST /api/v1/meshes

Creates a new mesh (machine group) whose active model will answer `codeflare-mesh-<id>`. The automation twin of `POST /admin/meshes`, with the identical body, response, and error shapes.

```http
POST /api/v1/meshes
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** `{ "name": string }` — letters only, up to 32 characters (`^[A-Za-z]{1,32}$`), normalized to a capitalized display name (for example `Development`) and a lowercase id.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | The mesh is created and a `mesh_created` audit event records its name and alias. | `{ "ok": true, "mesh": { "id": string, "name": string, "alias": string } }`. |
| `400` | The name is missing, blank, or not letters-only up to 32 characters. | `invalid_mesh_name` error body. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `409` | A mesh with that id already exists, or an existing model already owns `codeflare-mesh-<id>` as a callable name. | `mesh_exists` or `mesh_alias_conflict` error body. |

**Implements:** [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-001](../../sdd/spec/runtime-profiles.md#req-run-001-stable-public-model), [REQ-API-011](../../sdd/spec/control-plane-api.md#req-api-011-programmatic-mesh-management)

### DELETE /api/v1/meshes/{id}

Deletes an empty mesh; the default mesh is undeletable. The automation twin of `DELETE /admin/meshes/{id}`, with the identical response and error shapes.

```http
DELETE /api/v1/meshes/{id}
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The mesh is removed from the registry and a `mesh_deleted` audit event records the orphaned gateway `routeName` in its detail; the mesh's AI Gateway dynamic route is intentionally left in place (it answers `404 no-profile` at the router), so deletion never depends on gateway availability. | `{ "ok": true }`. |
| `400` | The id names the default mesh, which cannot be deleted. | `mesh_undeletable` error body. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No mesh with that id exists. | `unknown_mesh` error body. |
| `409` | The mesh still has a machine or model assigned; nothing was removed. | `mesh_not_empty` error body. |

**Implements:** [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-API-011](../../sdd/spec/control-plane-api.md#req-api-011-programmatic-mesh-management)

### GET /api/v1/models

Lists the models as machine-facing projections.

```http
GET /api/v1/models
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The models. | `{ "models": [ModelProjection] }` (schema below). |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

A `ModelProjection` is `{ "id": string, "displayName": string, "callableNames": string[], "active": boolean, "rolloutPercent": number, "contextWindow": number, "runtime": "meshllm" | "llamacpp" | "vllm" | "strata", "modelRef": string, "split": boolean, "meshId": string, "maxVramGb": number, "tunables": { "parallel": number|null, "cacheTypeK": string|null, "cacheTypeV": string|null, "batch": number|null, "ubatch": number|null, "flashAttn": boolean|null, "maxOutputTokens": number|null, "reasoning": object|null, "prefixCache": object|null, "toolEmulation": boolean|null, "wireDtype": string|null, "prefillChunking": string|null, "prefillChunkSize": number|null } | null, "llamacpp"?: object, "strata"?: object, "vllm"?: object, "sampling"?: object }`. `split` is `true` when the model serves as a layer package across several machines. `meshId` is the machine group the model is assigned to; the leading callable name is that mesh's stable alias. `contextWindow` `0` means Auto. `maxVramGb` is the per-model GB VRAM budget (`0` = no cap). Each `tunables` field is `null` when Auto (unset, MeshLLM auto-plans it). Direct profiles carry their stored `llamacpp`, `vllm`, or `strata` settings block, and `sampling` is present when the model stores sampling overrides ([REQ-RUN-023](../../sdd/spec/runtime-profiles.md#req-run-023-sampling-parameter-defaults)).

**Implements:** [REQ-API-005](../../sdd/spec/control-plane-api.md#req-api-005-programmatic-model-management)

### POST /api/v1/models

Adds a new model to the catalog from a model reference, serving mode, and runtime (the automation twin of the console add-model form).

```http
POST /api/v1/models
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** `{ "modelRef": string, "mode"?: "single" | "split", "runtime"?: "meshllm" | "llamacpp" | "vllm" | "strata", "name"?: string, "meshId"?: string, "strata"?: object | null }`.

`modelRef` is required, trimmed, and non-empty; `mode` defaults to `single` (`split` builds a layer-package profile); `runtime` defaults to `meshllm`. Direct `llamacpp` profiles are single-machine only and ship with prompt caching/cache reuse enabled for coding-session affinity. Direct `vllm` profiles are single-machine only, take a bare Hugging Face safetensors repository (`:quant` tags are rejected), and run only on Linux + NVIDIA CUDA nodes. Strata uses a catalog build or compatible split GGUF reference in single-node mode (see the settings below). `name` is an optional display name (defaults to the model-file segment). `meshId` is an optional existing mesh id (absent means the default mesh). The model id and own callable alias are derived from the reference.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | A new inactive model is created in its mesh carrying that mesh's stable callable name (`codeflare-mesh` for the default mesh); it reaches production only through `POST /api/v1/models/{id}/enable`. | `{ "ok": true, "model": ModelProjection }`. |
| `400` | `modelRef` is missing/blank or carries a `:quant` tag with `runtime: "vllm"`, `runtime` is invalid, a direct runtime was requested with `mode: "split"`, or `meshId` named no existing mesh. | `invalid_model_ref` / `invalid_runtime` / `split_requires_meshllm` / `unknown_mesh` error body. See [Strata validation errors](#strata-validation-errors). |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `409` | The reference's derived id already exists, or a bind-port or callable-name claim conflicts at commit. | `duplicate_profile` error body; commit-time claim conflict: `profile_changed`. |
| `502` | Could not resolve the immutable revision for a custom Strata source. Nothing was saved. | `strata_revision_unavailable` error body. |

**Implements:** [REQ-API-007](../../sdd/spec/control-plane-api.md#req-api-007-programmatic-model-onboarding), [REQ-ADM-027](../../sdd/spec/setup-admin.md#req-adm-027-model-naming-and-rename), [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles)

### POST /api/v1/models/{id}

Updates a model's context window, model reference, VRAM budget, display name, callable name, mesh assignment, sampling defaults, and runtime-specific tunables.

```http
POST /api/v1/models/{id}
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** `{ "contextWindow"?: number | null, "modelRef"?: string, "maxVramGb"?: number, "name"?: string, "callName"?: string, "meshId"?: string, "runtime"?: "meshllm" | "llamacpp" | "vllm" | "strata", "sampling"?: { "mode"?: "thinking" | "instruct" | null, "temperature"?: number | null, "topP"?: number | null, "topK"?: number | null, "minP"?: number | null, "presencePenalty"?: number | null, "repetitionPenalty"?: number | null } | null, "strata"?: object | null, "vllm"?: { "maxNumSeqs"?: number | null, "gpuMemoryUtilization"?: number | null, "dtype"?: string | null, "quantization"?: string | null, "contextWindow"?: number, "bindPort"?: number }, "llamacpp"?: { "parallel"?: number, "kvUnified"?: boolean | null, "gpuLayers"?: number | string | null, "cachePrompt"?: boolean, "cacheReuse"?: number, "cacheTypeK"?: string, "cacheTypeV"?: string, "batch"?: number | null, "ubatch"?: number | null, "flashAttn"?: boolean | null, "mmproj"?: boolean | null, "maxOutputTokens"?: number | null, "reasoning"?: object | null, "bindPort"?: number, "hfRepo"?: string | null, "hfFile"?: string | null, "quant"?: string | null }, "parallel"?: number, "cacheTypeK"?: string, "cacheTypeV"?: string, "batch"?: number, "ubatch"?: number, "flashAttn"?: boolean, "maxOutputTokens"?: number, "toolEmulation"?: boolean | null, "wireDtype"?: string | null, "prefillChunking"?: string | null, "prefillChunkSize"?: number | null, "reasoning"?: object }`.

Every field is optional; an omitted field is left unchanged.

Top-level `contextWindow: null` resets Strata to its format default [unless it conflicts with a nested value](#strata-validation-errors). It acts as omission for MeshLLM, llama.cpp, and vLLM. MeshLLM context window must be a non-negative integer (`0` = Auto); a fixed direct llama.cpp context window must be at least `4096` (`0` = Auto); model reference must be non-empty; VRAM budget is MeshLLM-only and must be a number `≥ 0` (`0` = no cap); `name` sets the display name (non-blank); `callName` sets the model's own callable alias (slugified, non-empty, not a reserved mesh stable alias — neither `codeflare-mesh` nor any name starting with `codeflare-mesh-` — and not a collision) while keeping the model's mesh stable alias.

`meshId` must name an existing mesh; a changed `meshId` moves the model to that machine group, swapping in the new mesh's stable alias, deactivating the model (rollout zero) so it arrives switched off there, bumping the version, and appending a `model_mesh_assigned` audit event with `{ "from": string, "to": string }`.

For MeshLLM profiles, the tunables mirror `POST /admin/profiles/config`: `parallel`/`batch`/`ubatch`/`maxOutputTokens` are positive integers, `cacheTypeK`/`cacheTypeV` one of `f16`/`q8_0`/`q4_0`, `flashAttn` a boolean, `toolEmulation` a boolean forcing mesh-llm's server-side tool-call emulation (for templates whose native tool grammar mesh-llm cannot parse), `wireDtype`/`prefillChunking`/`prefillChunkSize` the staged-transport tunables (unset resolves to the WARP-optimized `q8` + `adaptive-ramp` defaults on split models), and `reasoning` a `{ enabled?, format?, budget? }` object (layered onto the existing block). A `null` / `0` / `""` value clears a tunable back to Auto.

For direct llama.cpp profiles, send `runtime: "llamacpp"` and a `llamacpp` block. `parallel` is `-1` (Auto) or `>= 1`. `kvUnified` is boolean; `null` restores on, while `false` with Auto parallel is rejected. `gpuLayers` accepts `0`, a positive integer, `"auto"`, or `"all"`; `null` or `""` clears it. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings -->

For direct vLLM profiles, send `runtime: "vllm"` and a `vllm` block: `maxNumSeqs` (integer `>= 1`; `null`/`0` clears to Auto), `gpuMemoryUtilization` (number in `(0, 1]`; `null`/`0` clears), `dtype` (`auto` \| `half` \| `float16` \| `bfloat16` \| `float` \| `float32`; `null`/`""` clears), `quantization` (non-empty method string; `null`/`""` clears to checkpoint auto-detect), `contextWindow` (`0` = Auto or `>= 4096`), and optional `bindPort` (reserved agent ports are rejected). The model reference is a bare Hugging Face repository and stays authoritative for the launch source. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveVllmSettings --> ([REQ-RUN-021](../../sdd/spec/runtime-profiles.md#req-run-021-direct-vllm-custom-profiles))

An invalid `vllm` block answers `400` with `invalid_vllm`, `invalid_maxNumSeqs`, `invalid_gpuMemoryUtilization`, `invalid_dtype`, or `invalid_quantization`; the shared `invalid_contextWindow`, `invalid_bindPort`, and `invalid_hfRepo` tokens cover its numeric and source fields. Naming a `runtime` converts a direct profile between `llamacpp` and `vllm` (the stale source block is dropped); converting a direct profile back to `meshllm` is not supported and answers `invalid_model_config`. <!-- @impl: packages/router-worker/src/profile-config.ts::configureVllmProfile --> ([REQ-RUN-021](../../sdd/spec/runtime-profiles.md#req-run-021-direct-vllm-custom-profiles))

The profile-level `sampling` block applies to every runtime: `mode` (`thinking` \| `instruct`; `null`/`""` restores the reasoning-derived Auto), `temperature` (`0`–`2`), `topP` (above `0` up to `1`), `topK` (integer `>= 0`), `minP` (`0`–`1`), `presencePenalty` (`-2` to `2`), and `repetitionPenalty` (above `0` up to `2`). A `null` value clears one parameter back to the mode preset, a `null` block clears every override, and an invalid value answers `400` with `invalid_sampling`, `invalid_sampling_mode`, or the parameter's `invalid_sampling_<field>` token; unset parameters resolve from the mode preset and take effect per request at the data plane. <!-- @impl: packages/router-worker/src/sampling.ts::resolveSampling --> ([REQ-RUN-023](../../sdd/spec/runtime-profiles.md#req-run-023-sampling-parameter-defaults))

`cachePrompt` is boolean and `cacheReuse` is an integer `>= 0`. `cacheTypeK` and `cacheTypeV` accept `f32`, `f16`, `bf16`, `q8_0`, `q4_0`, `q4_1`, `iq4_nl`, `q5_0`, or `q5_1`. `batch`, `ubatch`, and `maxOutputTokens` are positive integers; `null` or `0` clears these optional values. `flashAttn` is boolean and `null` clears it. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings -->

`mmproj` is boolean; `false` renders `--no-mmproj` and `null` restores projector auto-load. `reasoning` accepts `{ enabled?, format?, budget? }`, while `null` clears the block. `bindPort` is optional and reserved ports are rejected. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings -->

The launch source is carried by the `llamacpp` block's `hfRepo`, `quant`, and optional `hfFile` (a per-file override inside the repo). The node agent reads **only** `hfRepo`/`quant`/`hfFile` — never `modelRef` — to build its `--hf-repo` argument, so the model reference is the single source of truth: posting a `modelRef` different from the stored one re-derives `hfRepo`/`quant` from it (dropping any stale `hfFile`), and a save whose `hfRepo`/`quant` no longer reconstruct from the reference is refused with `model_source_mismatch`. A `quant` tag ending in `.` or containing whitespace resolves no Hugging Face file and is refused with `invalid_quant_tag`, at creation and on every save.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The updated model projection (`callableNames` reflects a changed call name). | `{ "ok": true, "model": ModelProjection }`. Strata: `{ "ok": true, "profileId": string, "model": ModelProjection }` (see [ModelProjection](#get-apiv1models)). |
| `400` | The context window, model reference, VRAM budget, display name, call name, mesh id, runtime, or runtime tunable was invalid — including a launch source that no longer reconstructs from the reference or a quant tag that resolves no file. | One token from the `400` list below the table. See [Strata validation errors](#strata-validation-errors). |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No model with that id exists. | `unknown_profile` error body. |
| `409` | The call name fails validation, or the edit conflicts at commit. | `call_name_conflict` for a reserved mesh alias or a name already in use at validation. `profile_changed` for a stale snapshot or a competing bind-port or callable-name claim at commit. |
| `502` | Could not resolve the immutable revision for a custom Strata source. Nothing was saved. | `strata_revision_unavailable` error body. |

On `profile_changed`, fetch the current profile and retry only if it is still the intended profile.

The `400` token is one of `invalid_context_window`, `invalid_model_ref`, `invalid_max_vram`, `invalid_display_name`, `invalid_call_name`, `unknown_mesh`, `invalid_runtime`, `invalid_parallel`, `invalid_batch`, `invalid_ubatch`, `invalid_maxOutputTokens`, `invalid_cacheTypeK`, `invalid_cacheTypeV`, `invalid_flash_attn`, `invalid_mmproj`, `invalid_kv_unified`, `kv_unified_auto_conflict`, `invalid_reasoning`, `invalid_llamacpp`, `invalid_contextWindow`, `invalid_bindPort`, `invalid_hfRepo`, `invalid_cachePrompt`, `bind_port_conflict`, `invalid_quant_tag`, `model_source_mismatch`, `invalid_model_config`, `invalid_sampling`, `invalid_sampling_mode`, or the failing parameter's `invalid_sampling_<field>`.

**Implements:** [REQ-API-005](../../sdd/spec/control-plane-api.md#req-api-005-programmatic-model-management), [REQ-ADM-027](../../sdd/spec/setup-admin.md#req-adm-027-model-naming-and-rename), [REQ-RUN-018](../../sdd/spec/runtime-profiles.md#req-run-018-direct-launch-source-integrity), [REQ-RUN-020](../../sdd/spec/runtime-profiles.md#req-run-020-automation-projector-control), [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles)

#### Strata settings and resets

For Strata, the existing add and edit routes accept `runtime: "strata"` and a `strata` settings object. The model reference explicitly selects an upstream catalog build or a compatible Hugging Face split GGUF build. Omitted create values resolve to the applicable [Strata defaults](configuration.md#native-strata-profiles). Edits preserve omitted settings unless source-change rules apply; see the joint-prefill exception below. `null` resets a setting or the entire block. Explicit `false`, `0`, or `"off"` are retained where valid. Fixed Strata context settings must be at least 262,144 tokens. The response includes the resolved `strata` settings and effective profile context. See [Strata validation errors](#strata-validation-errors). ([REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles))

New Qwen4 Strata profiles and explicit prefill resets default to 1,024-token chunks. Drafting defaults to `auto`; the tested Unbound IQ4_XS setup used explicit `drafting: "dflash2"` on compatible NVIDIA hardware. Edits that keep the source preserve omitted settings, including an absent native `prefill`. A move to a source without prefill support drops a saved 1,024-token value. An incompatible non-default returns `400 invalid_prefill` unless cleared in the same request. ([REQ-RUN-032](../../sdd/spec/runtime-profiles.md#req-run-032-qwen4-performance-presets))

Custom model responses include the read-only `strata.resolvedRevision` commit. On create, omitting `revision` selects `main`; on edit, omission preserves the saved selection for an unchanged model reference. When changing a model reference with a saved revision override, explicitly supply or reset `revision`; otherwise the edit returns `model_source_mismatch`. Sending `main` or resetting `revision` to `null` selects `main` and can change the pin if a different label was saved. If the effective label and model reference are unchanged, the existing commit is retained even if the upstream label moves. ([REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles))

**Experimental native Compact joint prefill (API only).** The experiment is off when omitted on create. `strata.experimentalJointPrefill: true` opts a four-slot INT8 Compact profile into Strata Control’s experimental joint ingestion. On supported sources, `false` saves the setting as disabled, `null` clears it, and omission preserves the saved value. An otherwise compatible move to a source that does not support the field drops `false`, whether sent explicitly or inherited from the saved profile. Incompatible activation or a value other than a boolean or `null` returns `400 invalid_experimentalJointPrefill`. Activation follows the existing profile revision and node reload flow. Use an agent that supports the field. <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings -->

Use a Strata Control build that reads the coalescing options and a standalone native engine that supports the `BCO`/`BCOK` protocol. Mesh requests up to four prompts, a 1,050,000-token combined limit, and a 250 ms burst wait at launch. A saved setting or delivery of these options does not prove that prompts were grouped or that output overlapped. This does not change `strata.prefill` chunk size, the configured context, or the long-context qualification rules. ([REQ-RUN-031](../../sdd/spec/runtime-profiles.md#req-run-031-experimental-compact-joint-prefill)) <!-- @impl: packages/node-agent/internal/agent/strata_manager.go::serveStrata -->

#### Strata validation errors

If both `contextWindow` and `strata.contextWindow` are supplied, they must match; otherwise the request returns `400 invalid_contextWindow`. To reset with top-level `contextWindow: null`, omit `strata.contextWindow` or set it to `null` too. ([REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles)) <!-- @impl: packages/router-worker/src/strata-profile.ts::resolveStrataSettings -->

On Strata add or configure, invalid references return `invalid_model_ref`; a conflicting reference or carried artifact override returns `model_source_mismatch`. Split mode returns `split_requires_meshllm`; incompatible runtime settings blocks or fields return `invalid_model_config`. Invalid settings return `invalid_strata`, `invalid_strata_shards`, `invalid_strata_artifacts`, or `invalid_<field>`; Strata port conflicts detected during validation return `400 bind_port_conflict`. A new competing claim at commit returns `409 profile_changed`. Duplicate operations report port exhaustion separately. ([REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles)) A custom source whose immutable revision cannot be resolved returns `strata_revision_unavailable`; no profile change is saved.

### POST /api/v1/models/{id}/enable

Switches a model on, switching off the other switched-on models in its mesh plus any model anywhere that answers to one of the same callable names.

```http
POST /api/v1/models/{id}/enable
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The model was switched on; each mesh keeps at most one switched-on model. | `{ "ok": true, "activated": string, "deactivated": string[] }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No model with that id exists. | `unknown_profile` error body. |

**Implements:** [REQ-API-005](../../sdd/spec/control-plane-api.md#req-api-005-programmatic-model-management)

### POST /api/v1/models/{id}/disable

Drops a model's traffic to zero.

```http
POST /api/v1/models/{id}/disable
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The model's traffic was dropped to zero. | `{ "ok": true, "id": string }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No model with that id exists. | `unknown_profile` error body. |

**Implements:** [REQ-API-005](../../sdd/spec/control-plane-api.md#req-api-005-programmatic-model-management)

### POST /api/v1/models/{id}/duplicate

Clones a model into a switched-off copy in the same mesh — same model reference, runtime, context, and tunables — with display name `<source name> (copy)`, a derived unique call name (`<alias>-copy`, then `-copy-2`, …), its own profile id and bind port, version `1`, and rollout zero. Shares the duplication core with the console's `POST /admin/profiles/duplicate`.

```http
POST /api/v1/models/{id}/duplicate
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | The copy was created switched off in the source's mesh and a `model_duplicated` audit event targets the copy with `{ "from": string }` naming the source. | `{ "ok": true, "profileId": string, "model": Model }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No model with that id exists. | `unknown_profile` error body. |
| `409` | The copy was not created due to a conflict. | `duplicate_profile` with `profileId` if that sibling already exists, `profile_changed` for a competing bind port or callable name, or `bind_port_conflict` if no Strata port is available. |

**Implements:** [REQ-API-005](../../sdd/spec/control-plane-api.md#req-api-005-programmatic-model-management), [REQ-RUN-017](../../sdd/spec/runtime-profiles.md#req-run-017-profile-duplication)

### DELETE /api/v1/models/{id}

Permanently removes any switched-off model from the catalog, including the seed-once starter (a deleted starter never re-seeds).

```http
DELETE /api/v1/models/{id}
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The model was removed. | `{ "ok": true, "id": string }`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No model with that id exists. | `unknown_profile` error body. |
| `409` | The model is active — deleting it would leave its mesh's stable route without a target; nothing was removed. | `model_active` error body. |

**Implements:** [REQ-API-008](../../sdd/spec/control-plane-api.md#req-api-008-programmatic-model-deletion)

### GET /api/v1/agent-versions

Lists the available node-agent versions.

```http
GET /api/v1/agent-versions
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Query parameters:** `refresh=1` rechecks GitHub even if the cached list is still fresh. It does not change the fleet version.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Available versions, including the deployed installer’s published tag if GitHub’s list is stale or unavailable. | [Shared agent version list](api-reference-admin.md#get-adminagent-versions), including optional `fetchedAt` and `error`. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-010](../../sdd/spec/control-plane-api.md#req-api-010-programmatic-version-and-gateway-management)

### PUT /api/v1/agent-version

Sets the fleet-wide desired node-agent version from the release list or the deployed installer’s published tag. Nodes converge through heartbeats.

```http
PUT /api/v1/agent-version
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** `{ "version": string }` — accepts the deployed installer’s published tag or a tag in the release list. For other tags missing from the warm cache, the router refreshes once before rejecting.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The validated fleet version was stored and audited. | `{ "ok": true, "desired": string }`. |
| `400` | The version was missing or was neither the deployed installer tag nor present after refresh. | `invalid_version` / `unknown_version` error body. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-010](../../sdd/spec/control-plane-api.md#req-api-010-programmatic-version-and-gateway-management)

### POST /api/v1/gateway/sync

Runs the same Gateway sync as the console and rotates the router provider token, returning the new provider token once to the automation caller. The token is shown only in this response; stored state keeps only its verifier and audit entries never include the secret.

```http
POST /api/v1/gateway/sync
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** Optional JSON with `accountId`, `gatewayId`, and `providerName`; omitted values fall back to stored settings and environment defaults. The default route's name and public model stay pinned to `codeflare-mesh`, and one additional dynamic route is ensured per non-default mesh, named by that mesh's alias (`codeflare-mesh-<id>`); none of the route names are read from the body.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Gateway resources were reconciled — one dynamic route per mesh — prior provider tokens were retired, and a fresh provider token was created for the public `/v1/chat/completions` route. | Gateway sync metadata plus `{ "routes": [{ "routeName": string, "publicModel": string, "routeId": string }], "providerToken": string, "byokInstruction": string }` — `routes` carries one entry per ensured route, default first. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `409` | A custom-domain or Worker URL prerequisite is missing. | `custom_domain_required` / `custom_domain_not_provisioned` error body. |
| `424` | Cloudflare rejected the sync; the raw cause is recorded to audit only. | Actionable sync failure error body. |
| `503` | Cloudflare runtime configuration is missing. | `cloudflare_runtime_config_missing` error body. |

**Implements:** [REQ-API-010](../../sdd/spec/control-plane-api.md#req-api-010-programmatic-version-and-gateway-management), [REQ-GWY-003](../../sdd/spec/gateway.md#req-gwy-003-dynamic-route-automation), [REQ-GWY-009](../../sdd/spec/gateway.md#req-gwy-009-per-mesh-dynamic-routes)

### GET /api/v1/runtime-versions

Lists compatible runtime releases and the fleet’s desired version for MeshLLM, llama.cpp, vLLM, and Strata. Strata tags refer to signed publisher bundles.

```http
GET /api/v1/runtime-versions
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Available versions and desired selections. Failed refreshes can return a stale list. | [Runtime version list](api-reference-admin.md#runtime-version-list). |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-010](../../sdd/spec/control-plane-api.md#req-api-010-programmatic-version-and-gateway-management)

### PUT /api/v1/runtime-versions

Sets desired fleet runtime versions. Nodes receive the choices on claim or heartbeat and reconcile the applicable selected runtime. Omitted runtimes keep their selection.

```http
PUT /api/v1/runtime-versions
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** `{ "meshllm"?: string, "llamacpp"?: string, "vllm"?: string, "strata"?: string }`; or `{ "meshllmSource": "official" | "fork" }` to switch the mesh-llm binary source (posted on its own). The built-in Strata baseline `v0.2.29` is accepted directly. Alternatives require a fresh verified list.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | All versions are validated before the desired values and `runtime_versions_selected` audit event commit together. | `{ "ok": true, "desired": { "meshllm": string, "llamacpp": string, "vllm": string, "strata": string } }`. |
| `200` | A `meshllmSource` change was stored and audited as `runtime_source_selected`. | `{ "ok": true, "source": "official" \| "fork" }`. |
| `400` | One or more selections are invalid or unavailable. | [Runtime selection errors](api-reference-admin.md#runtime-selection-errors). |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-010](../../sdd/spec/control-plane-api.md#req-api-010-programmatic-version-and-gateway-management), [REQ-NODE-014](../../sdd/spec/node-agent.md#req-node-014-configurable-runtime-release-source)

### GET /api/v1/events

Polls operational events oldest-first for monitoring and alerting. Internal per-heartbeat bookkeeping (mesh state stored/cleared, mesh token rotated/removed) is excluded.

```http
GET /api/v1/events?since={ms}&type={t1,t2}&limit={n}
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Query parameters:** `since` (opaque cursor `"<at>:<id>"` — return events keyset-ordered strictly after that `(at, id)`; a bare millisecond `<ms>` is still accepted and stays exclusive of events at that millisecond; default `0`), `type` (comma-separated event types to include), `limit` (page size, default 100, max 1000).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | A page of events oldest-first. | `{ "events": AuditEvent[], "nextCursor": string \| null }` — `nextCursor` is the opaque `"<at>:<id>"` cursor of the last event; poll again with `since=nextCursor` while it is non-null. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-API-006](../../sdd/spec/control-plane-api.md#req-api-006-operational-events-polling)

### POST /api/v1/mesh/rotate

Rotates a model's mesh join secret: increments the profile's rotation counter and clears stored mesh state so peers re-form under a fresh secret. The automation twin of the console's "Reset sharing key". Requires an automation key.

```http
POST /api/v1/mesh/rotate
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** `{ "profileId": string }` — the model profile whose mesh secret to rotate.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The profile's rotation counter is incremented and its mesh state cleared; the rotation is audited to the automation caller. | `{ "ok": true, "profileId": string, "rotation": number }`. |
| `400` | No `profileId` was supplied. | `invalid_rotate` error body. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |
| `404` | No model profile with that id exists. | `unknown_profile` error body. |
| `500` | The `MESH_STATE_KEY` Worker secret is absent, so mesh state cannot be sealed. | `mesh_state_key_missing` error body. |

**Implements:** [REQ-SEC-006](../../sdd/spec/security.md#req-sec-006-mesh-token-lifecycle)

### GET /api/v1/settings

Reads the fleet-tunable operator settings. The automation twin of the console Settings section. Requires an automation key.

```http
GET /api/v1/settings
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The current settings. | `{ "offlinePruneSeconds": number }` — a machine offline longer than this is pruned (`0` disables). |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-ADM-020](../../sdd/spec/setup-admin.md#req-adm-020-node-status-clarity-and-filtering)

### PUT /api/v1/settings

Writes the fleet-tunable operator settings through the same validation core as the console. Requires an automation key.

```http
PUT /api/v1/settings
```

**Authentication:** automation key

**Origin check:** n/a (automation-key bearer path; Access-backed mutation guard does not apply).

**Request body:** `{ "offlinePruneSeconds": number }` — a non-negative integer number of seconds (`0` disables offline-node pruning).

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The setting is persisted; the write is audited to the automation caller. | `{ "ok": true, "offlinePruneSeconds": number }`. |
| `400` | The value was negative or not an integer. | `invalid_settings` error body. |
| `401` | No valid automation key was presented. | `unauthorized` error body. |

**Implements:** [REQ-ADM-020](../../sdd/spec/setup-admin.md#req-adm-020-node-status-clarity-and-filtering)

## Source anchors and specification backlinks

| Surface | Specification | Source |
|---|---|---|
| Provider routes | [gateway.md](../../sdd/spec/gateway.md) | `packages/router-worker/src/router.ts::ROUTER_ANCHORS` <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> |
| Forwarding routes | [router-worker.md](../../sdd/spec/router-worker.md) | `packages/router-worker/src/router.ts::ROUTER_ANCHORS` <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> |
| Node proxy | [node-agent.md](../../sdd/spec/node-agent.md) | `packages/node-agent/internal/agent/proxy.go::ProxyAnchors` <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyAnchors --> |
| Mesh bootstrap | [runtime-profiles.md](../../sdd/spec/runtime-profiles.md) | `packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS` <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> |
| Mesh registry | [state-scheduling.md](../../sdd/spec/state-scheduling.md) | `packages/router-worker/src/meshes.ts::MESHES_ANCHORS`, `packages/router-worker/src/handlers/meshes.ts::meshListCore` <!-- @impl: packages/router-worker/src/meshes.ts::MESHES_ANCHORS --> <!-- @impl: packages/router-worker/src/handlers/meshes.ts::meshListCore --> |
| Dashboard controls | [security.md](../../sdd/spec/security.md) | `packages/node-agent/internal/agent/dashboard.go::DashboardAnchors` <!-- @impl: packages/node-agent/internal/agent/dashboard.go::DashboardAnchors --> |
