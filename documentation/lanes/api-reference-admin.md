# Admin API Reference

## Contents

- [Conventions](#conventions)
- [Endpoints](#endpoints)
- [Source anchors and specification backlinks](#source-anchors-and-specification-backlinks)

## Conventions

Admin routes accept the bootstrap admin bearer token until Cloudflare Access is provisioned; once Access configuration is stored, every human admin request must carry a valid Access JWT, and bearer credentials work only during break-glass recovery. "Admin authentication" below means this guard.

Once Access is configured, each verified caller resolves to a console **role** — `admin` or read-only `user` — from their Access groups and email ([security.md](security.md#role-based-console-access)); "any console role" below means the reader guard both roles pass, while "admin authentication" requires the `admin` role. Admin routes never accept provider tokens, node tokens, setup tokens, or Worker-to-node upstream tokens as admin identity.

Access-backed mutating admin and playground routes require same-origin browser evidence: `Origin` or `Referer` matching the request origin, or `Sec-Fetch-Site: same-origin` / `none`. Bearer bootstrap, recovery, and automation credentials are exempt. ([REQ-ADM-002](../../sdd/spec/setup-admin.md)) ([REQ-SEC-009](../../sdd/spec/security.md)) ([REQ-SEC-010](../../sdd/spec/security.md)) ([REQ-SEC-001](../../sdd/spec/security.md))

Any admin route can also return `500` with body `{ "error": "internal_error", "requestId": string }` when the Worker's top-level handler catches an uncaught exception (commonly a transient D1 cold-start); the per-route Response tables below list only route-specific statuses and omit this shared catch-all. `POST /admin/cloudflare/gateway/sync` is the one admin route that no longer relies on this shared catch-all for Cloudflare-rejection failures — see its own Response table. ([REQ-ADM-019](../../sdd/spec/setup-admin.md#req-adm-019-console-error-affordances))

Admin routes are also rate-limited: `RL_AUTH` covers `/admin/login`, `/admin/setup`, `/admin/recovery/reset`, and `/admin/setup-tokens`; every other admin route falls to `RL_PUBLIC`. An over-limit request receives `429` with body `{ "error": "rate_limited", "requestId": string }` before its handler runs, and the per-route Response tables below omit this shared `429` the same way they omit the shared `500`. ([REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting))

An admin route that reads a JSON body rejects a malformed body with `400` `{ "error": "invalid_json", "requestId": string }`; the per-route Response tables below omit this shared `400`. The optional-body routes — `POST /admin/cloudflare/gateway/sync`, `POST /admin/mesh/rotate`, `POST /admin/playground/chat`, `POST /admin/playground/direct-chat`, and `POST /admin/playground/speed-test` — still accept a request with no body (applying route defaults, or returning that route's own required-field error); only a present, unparseable body is rejected. ([REQ-RTR-005](../../sdd/spec/router-worker.md#req-rtr-005-malformed-request-body-handling))

The dashboard Settings page includes an API reference table for admin action endpoints in this file; each row links to the matching endpoint section. ([REQ-ADM-035](../../sdd/spec/setup-admin.md#req-adm-035-settings-api-reference-listing))

## Endpoints

### GET /

Serves the state-gated Admin UI shell: the setup wizard until setup completes, and the sectioned operator dashboard on the custom domain afterwards. After completion, non-custom-domain hostnames receive a console-moved page instead (or the recovery wizard while break-glass is active).

```http
GET /
```

**Authentication:** none

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Admin UI shell with anti-framing headers, pre-rendered from host and setup phase (wizard until complete, dashboard on the custom domain, moved page elsewhere); the shell loads without a bearer token. `HEAD` returns the same status and headers. | HTML. |

**Implements:** [REQ-ADM-006](../../sdd/spec/setup-admin.md), [REQ-ADM-007](../../sdd/spec/setup-admin.md), [REQ-ADM-011](../../sdd/spec/setup-admin.md), [REQ-ADM-014](../../sdd/spec/setup-admin.md)

**Notes:** During setup, the shell uses the same Codeflare operator-console treatment as the dashboard: `setupHero()` renders the reduced-motion-safe wordmark plus Claim/Domain/Access/Route/Node milestone tiles, and `setupWizardView()` places the stepper in a sticky `setup-rail` before the wizard panels. ([REQ-ADM-011](../../sdd/spec/setup-admin.md#req-adm-011-guided-first-run-setup)) <!-- @impl: packages/router-worker/src/admin-ui-views.ts::setupWizardView --> <!-- @impl: packages/router-worker/src/admin-ui-css.ts::adminUiCss -->

### GET /admin

Serves the same state-gated Admin UI shell as `/`.

```http
GET /admin
```

**Authentication:** none

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Same state-gated Admin UI shell and anti-framing headers as `/`. | HTML. |

**Implements:** [REQ-ADM-006](../../sdd/spec/setup-admin.md), [REQ-ADM-007](../../sdd/spec/setup-admin.md), [REQ-ADM-011](../../sdd/spec/setup-admin.md)

### POST /admin/setup

Performs first-run setup and returns one-time-visible credentials.

```http
POST /admin/setup
```

**Authentication:** none until first setup; admin bearer token after setup

**Origin check:** n/a (bearer/bootstrap or recovery credential path; Access-backed mutation guard does not apply).

**Request body:** No required body fields in the current implementation.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | Credentials are generated once; durable storage keeps verifiers/config only. | Generated admin, provider, setup, and upstream credentials. |
| `401` | Setup has completed and admin auth is missing or invalid. | Error object. |

**Implements:** [REQ-ADM-001](../../sdd/spec/setup-admin.md)

**Notes:** After setup completes, the console renders the `401` as inline recovery guidance (setup already complete, sign in with the existing admin token) rather than raw JSON. ([REQ-ADM-019](../../sdd/spec/setup-admin.md#req-adm-019-console-error-affordances))

### POST /admin/login

Validates an admin credential and returns the admin session contract.

```http
POST /admin/login
```

**Authentication:** admin bearer token

**Origin check:** n/a (bearer/bootstrap or recovery credential path; Access-backed mutation guard does not apply).

**Request body:** No required body fields in the current implementation.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Presented admin credential is valid. | Admin session contract. |
| `401` | Admin credential is missing or invalid. | Error object. |

**Implements:** [REQ-ADM-002](../../sdd/spec/setup-admin.md)

### POST /admin/recovery/reset

Replaces a lost admin token when the configured recovery secret is presented.

```http
POST /admin/recovery/reset
```

**Authentication:** recovery token in `Authorization: Bearer <ADMIN_RECOVERY_TOKEN>`

**Origin check:** n/a (bearer/bootstrap or recovery credential path; Access-backed mutation guard does not apply).

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | New admin token is displayed once and only its verifier is stored. | `{ "adminToken": string }` |
| `401` | Recovery token is missing or invalid. | `{ "error": "unauthorized" }` |

**Implements:** [REQ-ADM-002](../../sdd/spec/setup-admin.md)

### GET /admin/status

Returns the admin dashboard status contract with secrets redacted.

```http
GET /admin/status
```

**Authentication:** any console role (admin or read-only user)

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Router state is returned with credentials redacted. | Nodes (each with its reported `agentVersion` and `meshId`), profiles, profile readiness counts, `meshes` entries, `meshHealth` entries, optional `lastSpeedTest` and per-model `lastSpeedTests`, setup/gateway/domain state, recent audit entries, the caller's `viewerRole` (`"admin"` or `"user"`), optional `desiredAgentVersion`, and generated timestamp. |
| `401` | No valid console role resolved for the caller. | Error object. |

**Implements:** [REQ-OBS-002](../../sdd/spec/observability.md), [REQ-OBS-007](../../sdd/spec/observability.md), [REQ-ADM-008](../../sdd/spec/setup-admin.md), [REQ-ADM-017](../../sdd/spec/setup-admin.md), [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership)

**Notes:** each `nodes[]` entry carries `displayStatus` — the router-derived operator status vocabulary (`Serving`/`Preparing`/`Disconnected`/`Offline`/`Error` plus `Deactivated`/`Removed`/`Draining`) the console renders verbatim ([REQ-ADM-020](../../sdd/spec/setup-admin.md#req-adm-020-node-status-clarity-and-filtering)). `meshes` is returned to both console roles and carries one entry per machine group: `[{ id, name, alias, machineCount, modelCount }]`, where `alias` is the mesh's stable route (`codeflare-mesh` for the default mesh, `codeflare-mesh-<id>` otherwise). `viewerRole` lets the console tailor its surface — the read-only user role sees only the overview and playground, and configuration-mutating endpoints reject it server-side regardless of the surface ([REQ-ADM-017](../../sdd/spec/setup-admin.md)).

`lastSpeedTest`, when present, carries `{ at, requestId, model, nodeId?, requestedPromptTokens, requestedMaxTokens, promptTokens, completionTokens, promptTokensEstimated, completionTokensEstimated, promptTokensPerSecond, generationTokensPerSecond, timeToFirstTokenMs, generationMs, totalMs, cacheTokens? }`; `lastSpeedTests` maps each resolved profile id to its own latest summary of the same shape (the Overview mesh cards read it), and `lastSpeedTest` is the newest entry.

`meshHealth` carries one entry per MeshLLM profile: `{ profileId, meshId?, rotation, seedNodeId?, coordinatorNodeId?, peerNodeIds, stageAssignments?, splitReadiness?, tokenCount, secretAgeMs?, lastError?, readyModels, failedNodeIds }`. `stageAssignments` describes the MeshLLM layer owners reported by nodes (`stageIndex`, `nodeId`, `layerStart`, `layerEnd`, state, and reporter). `splitReadiness`, when present, carries MeshLLM planner diagnostics such as capacity advice, participants, blockers, and recommendations; aggregated status adds `routerNodeId`/`displayName` to participants when MeshLLM's node id matches an enrolled machine. Mesh secrets appear only as presence, age, and count (`tokenCount`, `secretAgeMs`); invite-token values are never included in any admin response. When the `MESH_STATE_KEY` Worker secret is not configured, each entry reports `lastError: "mesh_state_key_missing"`. ([REQ-OBS-007](../../sdd/spec/observability.md)) ([REQ-SEC-007](../../sdd/spec/security.md))

### GET /admin/whoami

Returns the caller's resolved console role and actor identity.

```http
GET /admin/whoami
```

**Authentication:** any console role (admin or read-only user)

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Role resolved. | `{ "role": "admin" \| "user", "actor": string }` |
| `401` | No valid console role resolved for the caller. | Error object. |

**Implements:** [REQ-ADM-017](../../sdd/spec/setup-admin.md), [REQ-SEC-010](../../sdd/spec/security.md)

### POST /admin/playground/chat

Proxies a chat completion through the selected AI Gateway's dynamic route (sent as `dynamic/<route>`) so operators can verify inference end to end. The custom provider accepts either `codeflare-mesh` or `dynamic/codeflare-mesh`; the router normalizes the dynamic-route prefix before profile selection, and direct llama.cpp falls back to provider-scoped session affinity when Gateway does not forward user metadata. The request never carries a provider key: the Worker attaches the AI Gateway credential server-side and streams the upstream response back.

```http
POST /admin/playground/chat
```

**Authentication:** any console role (admin or read-only user)

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `gatewayId` (the target gateway) and `route` (the dynamic route to forward as `dynamic/<route>`), plus `messages` (chat message array) and, for direct-runtime-backed routes (llama.cpp or vLLM), `user` in the grammar `user:<id>|session:<id>`. The Admin console supplies a stable browser-session `user` automatically.

Optional `tools` (an OpenAI-format tool-definitions array) and `maxTokens` (a positive integer generation cap) are forwarded to the upstream route as `tools` and `max_tokens` when supplied, so an agentic (tool-calling) request can be reproduced and a runaway response bounded; when absent, neither is sent. The body is optional — absent fields fall back to the resolved gateway defaults — but a present, malformed body is rejected with the shared `400` `invalid_json`. A non-admin (read-only user) caller's `gatewayId` and `route` are ignored and forced to the default gateway and route, so a viewer cannot target an arbitrary gateway.

The console Playground's **Stop** button aborts an in-flight stream client-side (no additional request is sent), and starting a new prompt supersedes any stream still running. This applies to both playground endpoints.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Upstream response streamed back to the caller. | Event-stream / JSON pass-through from the AI Gateway route. |
| `401` | No valid console role resolved for the caller. | Error object. |
| `409` | No account or gateway resolved to send through. | `{ "error": "gateway_not_configured", "requestId": string }` |
| `503` | The AI Gateway Run token is not configured. | `{ "error": "gateway_auth_token_missing", "requestId": string }` |

**Implements:** [REQ-ADM-016](../../sdd/spec/setup-admin.md#req-adm-016-operator-playground), [REQ-ADM-029](../../sdd/spec/setup-admin.md#req-adm-029-playground-inference-endpoints), [REQ-ADM-031](../../sdd/spec/setup-admin.md#req-adm-031-operator-playground-target-selection), [REQ-ADM-017](../../sdd/spec/setup-admin.md)

### POST /admin/playground/direct-chat

Runs a chat completion straight through the router's scheduler to a serving node, bypassing the AI Gateway, so operators can verify inference even when no gateway is reachable. Direct llama.cpp models use the same session-affinity contract as public OpenAI-compatible calls.

```http
POST /admin/playground/direct-chat
```

**Authentication:** any console role (admin or read-only user)

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `model` (an internal callable model), `messages`, and — for direct profiles (llama.cpp or vLLM) — `user` in the grammar `user:<id>|session:<id>`. The Admin console supplies a stable browser-session value automatically. Optional `tools` (an OpenAI-format tool-definitions array) and `maxTokens` (a positive integer cap, forwarded as `max_tokens`) are passed through when supplied. `model` is required; a present, malformed body is rejected with the shared `400` `invalid_json`.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Node response streamed back to the caller. | Event-stream / JSON pass-through from the serving node. |
| `400` | The request omitted a model or called a direct llama.cpp model without a valid session user. | `{ "error": "model_required" \| "invalid_user", "requestId": string }` |
| `401` | No valid console role resolved for the caller. | Error object. |
| `404` | No profile matched the model. | `{ "error": "no-profile", "requestId": string }` |
| `502` | The selected node could not be reached over Mesh transport. | `{ "error": "node_unreachable", "requestId": string }` |
| `503` | No eligible node is ready to serve, or the node upstream token is not configured. | `{ "error": "no_healthy_node" \| "upstream_token_missing", "requestId": string }` |

**Implements:** [REQ-ADM-016](../../sdd/spec/setup-admin.md#req-adm-016-operator-playground), [REQ-ADM-029](../../sdd/spec/setup-admin.md#req-adm-029-playground-inference-endpoints), [REQ-ADM-031](../../sdd/spec/setup-admin.md#req-adm-031-operator-playground-target-selection), [REQ-ADM-017](../../sdd/spec/setup-admin.md), [REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity)

### POST /admin/playground/speed-test

An ordinary Speed Test runs a bounded synthetic prompt through the router's direct scheduling path and returns timing measurements for prompt ingestion and generation. When the caller holds the admin role, or calls the automation-keyed `POST /api/v1/speed-test` variant, the result is stored keyed by the resolved profile id so each model keeps its own latest Speed Test summary (rendered on its Overview mesh card); a read-only viewer receives the same measurement without updating the stored summary. A result with `timedOut: true` is partial and is never stored. This bypasses AI Gateway so the result isolates Worker → node-agent → runtime behavior. The synthetic prompt starts with a per-request nonce so raw ingestion is not dominated by prompt-cache reuse.

```http
POST /admin/playground/speed-test
```

**Authentication:** any console role (admin or read-only user)

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** Without `longContext`, the ordinary test accepts an optional JSON body. `model` selects the callable model and defaults to `codeflare-mesh`. `promptTokens` bounds the synthetic prompt size from `64` to `8192` tokens and defaults to `2048`. `maxTokens` bounds generated output from `16` to `512` tokens and defaults to `160`.

The Playground’s **Long-context test** uses the [shared long-context options, admission rules and response format](api-reference.md#long-context-speed-test), without updating ordinary history. Calibrate with one stream before selecting four. This console route uses console credentials, not an automation key: an invalid console session or failed origin check returns `401`, and a verified read-only viewer requesting long-context mode receives `403 forbidden`. Viewers can still run the ordinary Speed Test.

**Response**

Ordinary Speed Test:

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Speed test result, partial if the deadline elapsed. | `{ model, nodeId?, cacheTokens?, promptChars, requestedPromptTokens, requestedMaxTokens, timingsMs, tokens, throughput, chunks, outputChars, usage, upstreamTimings, timedOut }`. `timingsMs` is end-to-end wall-clock; Each `throughput` rate uses the reported upstream rate (`prompt_per_second` or `predicted_per_second`), then derives from the corresponding positive upstream duration (`prompt_ms` or `predicted_ms`), then falls back to router wall-clock timing. |
| `401` | No valid console role resolved for the caller. | Error object. |
| `404` | No profile matched the model. | `{ "error": "no-profile", "requestId": string }` |
| `502` | The selected node could not be reached over Mesh transport. | `{ "error": "node_unreachable", "requestId": string }` |
| `503` | No eligible node is ready to serve, or the node upstream token is not configured. | `{ "error": "no_healthy_node" \| "upstream_token_missing", "requestId": string }` |

**Implements:** [REQ-ADM-034](../../sdd/spec/setup-admin.md#req-adm-034-direct-router-speed-test), [REQ-SCH-002](../../sdd/spec/state-scheduling.md#req-sch-002-stateless-entry-node-forwarding)

### POST /admin/setup-tokens

Creates a new one-time setup token for node enrollment.

```http
POST /admin/setup-tokens
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | Setup token is displayed once, stored as a verifier, and expires after 24h. | `{ "setupToken": string, "expiresAt": number }` |
| `401` | Admin credential is missing or invalid; the response is identical whether or not setup has completed. | Error object. |

**Implements:** [REQ-ADM-002](../../sdd/spec/setup-admin.md), [REQ-ADM-003](../../sdd/spec/setup-admin.md)

### GET /admin/installers/:platform

Returns a one-line installer command for a supported node-agent platform. Fetching does not mint a setup token; the command carries a placeholder that the console fills with a token created via `POST /admin/setup-tokens`, so one token backs each enrollment.

```http
GET /admin/installers/{platform}
```

**Authentication:** admin bearer token

**Origin check:** n/a

**Path parameters:** `platform` must be `linux`, `macos`, or `windows`.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Installer command fetches the platform installer and passes only the router URL and a setup-token placeholder; no token is minted on fetch. | One-line install command. |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `404` | Unsupported platform. | `{ "error": "unknown_platform" }` |

**Implements:** [REQ-ADM-003](../../sdd/spec/setup-admin.md#req-adm-003-setup-token-lifecycle), [REQ-ADM-004](../../sdd/spec/setup-admin.md)

### POST /admin/nodes/:nodeId/revoke

Removes a node: revokes its node and mesh tokens and deletes the node record so it disappears from the console at once and must re-enroll.

```http
POST /admin/nodes/{nodeId}/revoke
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Path parameters:** `nodeId` is the URL-encoded node identifier to revoke.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The node's node and mesh tokens are revoked, its mesh invite-token entry is removed from every active MeshLLM profile's mesh state (`mesh_token_removed` audit event), and the node record is deleted (`node_revoked` audit event), so it disappears from the console at once and later heartbeats/unregister calls are rejected. | `{ "ok": true }` |
| `401` | Admin credential is missing or invalid. | Error object. |

**Implements:** [REQ-SEC-002](../../sdd/spec/security.md), [REQ-SEC-007](../../sdd/spec/security.md)

### POST /admin/nodes/:nodeId/config

Sets a persistent node display name and/or sets or clears a per-node VRAM override from the node detail drawer, capping that node's inference VRAM below the model's global budget.

```http
POST /admin/nodes/{nodeId}/config
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Path parameters:** `nodeId` is the URL-encoded node identifier to reconfigure.

**Request body:** `{ "displayName"?: string, "maxVramGbOverride"?: number | null, "meshId"?: string }` — a non-blank `displayName` renames the node and is stored in the D1 node JSON so future heartbeats do not revert it; a number `≥ 0` caps this node (0 = uncapped on this node); a blank/`null` override clears the override so the node follows the model's global budget; `meshId` must name an existing mesh and moves the node to that machine group.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The node name, VRAM override, and/or mesh assignment was updated. | `{ "ok": true, "id": string, "displayName": string, "maxVramGbOverride": number \| null, "meshId": string }` |
| `400` | The display name was blank/non-string, the override was a negative or non-numeric value, or `meshId` named no existing mesh. | `{ "error": "invalid_display_name" \| "invalid_max_vram" \| "unknown_mesh", "requestId": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `404` | No node with that id exists, or the node is revoked. | `{ "error": "unknown_node", "requestId": string }` |

**Implements:** [REQ-ADM-023](../../sdd/spec/setup-admin.md#req-adm-023-per-node-settings), [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership)

**Notes:** A mesh change records `node_mesh_assigned` with `{ "from": string, "to": string }` and withdraws the departed membership. The node receives its new mesh’s profiles on its next heartbeat. See [retrying departure cleanup](api-reference.md#retrying-departure-cleanup). ([REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership))

### POST /admin/nodes/:nodeId/deactivate

Deactivates a node from the node detail drawer: it stays enrolled and keeps heartbeating, but its membership is withdrawn and it is excluded from inference selection. Reversible with `activate`; unlike `revoke` it takes no destructive confirm because it is fully reversible.

```http
POST /admin/nodes/{nodeId}/deactivate
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Path parameters:** `nodeId` is the URL-encoded node identifier to deactivate.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The node is marked `deactivated` (`node_deactivated` audit event); its next heartbeat receives an empty desired-profile set and the `deactivated` signal, so the agent stops its managed runtime and does not relaunch while deactivated; heartbeats continue. | `{ "ok": true, "deactivated": true }` |
| `401` | Admin credential is missing or invalid. | Error object. |
| `404` | No node with that id exists, or the node is revoked. | `{ "error": "unknown_node", "requestId": string }` |

**Implements:** [REQ-ADM-030](../../sdd/spec/setup-admin.md#req-adm-030-node-deactivation-and-activation), [REQ-NODE-011](../../sdd/spec/node-agent.md#req-node-011-deactivated-nodes-run-no-model)

**Notes:** A cleanup failure does not roll back deactivation. See [retrying departure cleanup](api-reference.md#retrying-departure-cleanup).

### POST /admin/nodes/:nodeId/activate

Clears a node's deactivation from the node detail drawer. Its next heartbeat carries the desired profiles again, so the agent can start the selected managed runtime.

```http
POST /admin/nodes/{nodeId}/activate
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Path parameters:** `nodeId` is the URL-encoded node identifier to activate.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The `deactivated` flag is cleared (`node_activated` audit event) but the response does not confirm runtime readiness. | `{ "ok": true, "deactivated": false }` |
| `401` | Admin credential is missing or invalid. | Error object. |
| `404` | No node with that id exists, or the node is revoked. | `{ "error": "unknown_node", "requestId": string }` |

**Implements:** [REQ-ADM-030](../../sdd/spec/setup-admin.md#req-adm-030-node-deactivation-and-activation), [REQ-NODE-011](../../sdd/spec/node-agent.md#req-node-011-deactivated-nodes-run-no-model)

### POST /admin/nodes/:nodeId/reload

Records a one-shot request to restart the node's selected managed runtime without SSH. The automation twin is `POST /api/v1/nodes/{nodeId}/reload`.

```
POST /admin/nodes/{nodeId}/reload
```

**Authentication:** admin authentication

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Path parameters:** `nodeId` is the URL-encoded node identifier to reload.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | A one-shot reload request is recorded (`node_reload_requested` audit event). This does not confirm a relaunch or readiness. | `{ "ok": true, "reloadNonce": "<nonce>" }` |
| `401` | The caller is not an admin (or, for the API twin, lacks a valid automation key). | `{ "error": "unauthorized" }` |
| `404` | No such node. | `{ "error": "unknown_node" }` |

**Implements:** [REQ-ADM-032](../../sdd/spec/setup-admin.md#req-adm-032-node-force-reload), [REQ-NODE-012](../../sdd/spec/node-agent.md#req-node-012-on-demand-runtime-reload)

The router sends the current nonce until the agent accepts and echoes it or a newer request replaces it. Delivery pauses while the node is deactivated and resumes for any outstanding request on reactivation. Repeated delivery does not schedule another restart. Withdrawal, replacement, or deactivation may supersede an accepted Strata restart. ([REQ-NODE-012](../../sdd/spec/node-agent.md#req-node-012-on-demand-runtime-reload))

### GET /admin/meshes

Lists the machine groups (meshes) with their route aliases and membership counts. The automation twin is `GET /api/v1/meshes`.

```http
GET /admin/meshes
```

**Authentication:** any console role (admin or read-only user)

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Meshes listed, the implicit default mesh first. | `{ "meshes": [{ "id": string, "name": string, "alias": string, "machineCount": number, "modelCount": number, "createdAt"?: number }] }` — `alias` is the mesh's stable route (`codeflare-mesh` for the default mesh, `codeflare-mesh-<id>` otherwise); `createdAt` is absent on the implicit default mesh. |
| `401` | No valid console role resolved for the caller. | `{ "error": "unauthorized" }` |

**Implements:** [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-001](../../sdd/spec/runtime-profiles.md#req-run-001-stable-public-model), [REQ-ADM-037](../../sdd/spec/setup-admin.md#req-adm-037-console-mesh-management)

### POST /admin/meshes

Creates a new mesh (machine group) whose active model will answer `codeflare-mesh-<id>`. The automation twin is `POST /api/v1/meshes`.

```http
POST /admin/meshes
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `name` — letters only, up to 32 characters (`^[A-Za-z]{1,32}$`), normalized to a capitalized display name (for example `Development`) and a lowercase id.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | The mesh is created and a `mesh_created` audit event records its name and alias. | `{ "ok": true, "mesh": { "id": string, "name": string, "alias": string } }` |
| `400` | The name is missing, blank, or not letters-only up to 32 characters. | `{ "error": "invalid_mesh_name", "requestId": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `409` | A mesh with that id already exists, or an existing model already owns `codeflare-mesh-<id>` as a callable name (the alias would gain two owners on first activation). | `{ "error": "mesh_exists" \| "mesh_alias_conflict", "requestId": string }` |

**Implements:** [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-001](../../sdd/spec/runtime-profiles.md#req-run-001-stable-public-model), [REQ-ADM-037](../../sdd/spec/setup-admin.md#req-adm-037-console-mesh-management)

### DELETE /admin/meshes/:id

Deletes an empty mesh. The default mesh is undeletable. The automation twin is `DELETE /api/v1/meshes/{id}`.

```http
DELETE /admin/meshes/{id}
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Path parameters:** `id` is the URL-encoded mesh id to delete.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The mesh is removed from the registry and a `mesh_deleted` audit event records the orphaned gateway `routeName` in its detail. | `{ "ok": true }` |
| `400` | The id names the default mesh, which cannot be deleted. | `{ "error": "mesh_undeletable", "requestId": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `404` | No mesh with that id exists. | `{ "error": "unknown_mesh", "requestId": string }` |
| `409` | The mesh still has a machine or model assigned; nothing was removed. | `{ "error": "mesh_not_empty", "requestId": string }` |

**Implements:** [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-ADM-037](../../sdd/spec/setup-admin.md#req-adm-037-console-mesh-management)

**Notes:** The mesh's AI Gateway dynamic route is intentionally left in place — deletion never depends on gateway availability, and the orphaned route answers `404 no-profile` at the router. Remove it in the Cloudflare dashboard, or leave it. ([REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership))

### POST /admin/cloudflare/gateway/sync

Creates or reuses the AI Gateway custom provider and its dynamic routes for the selected Worker origin — the default `codeflare-mesh` route plus one route per non-default mesh, named by that mesh's alias.

```http
POST /admin/cloudflare/gateway/sync
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** Optional JSON with `accountId`, `gatewayId`, and `providerName` — all optional. The default route's name and forwarded model are fixed to the stable public model `codeflare-mesh`, the per-mesh routes derive their names from the mesh registry (`codeflare-mesh-<id>`), and none of them are read from the body. For `accountId`, `gatewayId`, and `providerName`, request body values override stored settings, then the environment defaults documented in [configuration.md](configuration.md) apply (`providerName` falls back to `AI_GATEWAY_PROVIDER_NAME`, else the hardcoded `Codeflare Inference Mesh`); the Setup wizard and Routing form additionally prefill the provider-name field with `Codeflare Inference Mesh` as a friendlier starting value. The Worker URL is resolved from the provisioned custom domain (or a stored explicit override) and is not a request input.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Cloudflare AI Gateway metadata and selected sync settings are stored in D1; one dynamic route is ensured per mesh. | Provider, route, route version, deployment identifiers, selected settings, and `routes: [{ "routeName": string, "publicModel": string, "routeId": string }]` — one entry per ensured route (default first). |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `409` | No provisioned custom domain exists for Gateway sync, or the stored custom domain is not provisioned and no `workerUrl` override was supplied. | `{ "error": "custom_domain_required" }` or `{ "error": "custom_domain_not_provisioned", "hostname": string }` |
| `424` | Cloudflare rejected the sync call itself (bad token, missing gateway, route conflict). The raw cause is recorded to the audit log as a `gateway_sync_failed` event and never returned to the caller. | `{ "error": "The AI Gateway sync could not be completed. Confirm the gateway exists and the router Cloudflare token has AI Gateway access, then re-sync." }` |
| `503` | Required runtime Cloudflare configuration is missing. | `{ "error": "cloudflare_runtime_config_missing" }` |

**Implements:** [REQ-GWY-003](../../sdd/spec/gateway.md), [REQ-ADM-005](../../sdd/spec/setup-admin.md), [REQ-ADM-010](../../sdd/spec/setup-admin.md), [REQ-ADM-019](../../sdd/spec/setup-admin.md#req-adm-019-console-error-affordances), [REQ-GWY-009](../../sdd/spec/gateway.md#req-gwy-009-per-mesh-dynamic-routes)

**Notes:** The custom-provider slug is derived from the provider name alone (not the Worker origin), so re-running sync from a different Worker URL reconciles the same provider instead of creating a duplicate. After upgrading to this behavior the first sync may create a new stable-slug provider — paste the returned `providerToken` into that provider's BYOK key field as the response's `byokInstruction` directs. ([REQ-GWY-007](../../sdd/spec/gateway.md#req-gwy-007-provider-identity-stability-across-worker-origins)) ([REQ-GWY-003](../../sdd/spec/gateway.md#req-gwy-003-dynamic-route-automation))

### POST /admin/custom-domain/validate

Provisions DNS and Worker routing for a custom-domain hostname; a zone ID may be supplied by an advanced caller.

```http
POST /admin/custom-domain/validate
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `hostname`; optional `zoneId` must be a 32-character hexadecimal Cloudflare zone ID when present.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | DNS and Worker route provisioning succeeded, and the hostname is stored for later Gateway operations. | `{ "valid": true, "hostname": string, "status": "provisioned", "dnsRecordId": string, "routeId": string }` |
| `400` | Hostname is missing/invalid, or supplied zone ID is invalid. | `{ "valid": false, "hostname"?: string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `409` | Existing DNS records conflict with the Worker route target. | `{ "error": "dns_record_conflict", "hostname": string }` |
| `503` | Runtime Cloudflare account, Worker URL, or token configuration is missing. | `{ "error": "cloudflare_runtime_config_missing" }` |

**Implements:** [REQ-ADM-005](../../sdd/spec/setup-admin.md), [REQ-ADM-010](../../sdd/spec/setup-admin.md)

### POST /admin/setup/domain

Provisions DNS and Worker routing for the wizard's domain step and advances the setup phase to `domain_ready`. Same request/response contract as `POST /admin/custom-domain/validate`.

```http
POST /admin/setup/domain
```

**Authentication:** admin authentication

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `hostname`; optional `zoneId`.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Domain provisioned and stored; setup phase advances to `domain_ready`. | Same shape as `POST /admin/custom-domain/validate`. |
| `400` | Hostname is missing/invalid, or supplied zone ID is invalid. | `{ "valid": false, "hostname"?: string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `409` | Existing DNS records conflict with the Worker route target. | `{ "error": "dns_record_conflict", "hostname": string }` |
| `503` | Runtime Cloudflare account, Worker URL, or token configuration is missing. | `{ "error": "cloudflare_runtime_config_missing" }` |

**Implements:** [REQ-ADM-005](../../sdd/spec/setup-admin.md), [REQ-ADM-012](../../sdd/spec/setup-admin.md)

### POST /admin/setup/access

Provisions the Access application and role allow policy for the provisioned custom domain, plus machine-path bypass coverage, and advances the setup phase to `access_ready`. The captured admin and user sets become the console's admin and read-only user roles (see [security.md](security.md#role-based-console-access)).

```http
POST /admin/setup/access
```

**Authentication:** admin authentication

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `adminEmails`, `adminGroups`, `userEmails`, and `userGroups` (arrays of strings; emails are trimmed, lowercased, deduplicated, and validated; group names are trimmed and deduplicated). A legacy `emails` field is accepted as an alias for `adminEmails`. At least one admin email or admin group is required. When both user fields are empty the allow policy opens to everyone and any Access-authenticated caller becomes a read-only user (`usersOpen: true`).

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Access application, role allow policy, and machine-path bypass provisioned; config stored; phase advances to `access_ready`. | `{ "ok": true, "teamDomain": string, "hostname": string, "consoleUrl": string, "usersOpen": boolean }` |
| `400` | No admin email or admin group supplied. | `{ "error": "admin_required", "requestId": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `409` | Custom domain step has not completed yet. | `{ "error": "custom_domain_required", "requestId": string }` |
| `503` | Runtime Cloudflare account or token configuration is missing. | `{ "error": "cloudflare_runtime_config_missing" }` |

**Implements:** [REQ-ADM-012](../../sdd/spec/setup-admin.md), [REQ-ADM-011](../../sdd/spec/setup-admin.md), [REQ-SEC-010](../../sdd/spec/security.md)

### POST /admin/setup/complete

Finishes setup: locks the bootstrap origin, records break-glass consumption when recovery was active, and audits completion.

```http
POST /admin/setup/complete
```

**Authentication:** admin authentication

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Setup phase becomes `complete`; the bootstrap origin locks to the console-moved page. | `{ "ok": true, "customDomain"?: string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `409` | Access provisioning has not completed yet. | `{ "error": "setup_incomplete", "phase": string, "requestId": string }` |

**Implements:** [REQ-ADM-013](../../sdd/spec/setup-admin.md), [REQ-ADM-014](../../sdd/spec/setup-admin.md)

### GET /admin/cloudflare/zones

Lists the account's zones for the wizard's domain-step selection.

```http
GET /admin/cloudflare/zones
```

**Authentication:** admin authentication

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Zones listed. | `{ "zones": [{ "id": string, "name": string }] }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `503` | Runtime Cloudflare account or token configuration is missing. | `{ "error": "cloudflare_runtime_config_missing" }` |

**Implements:** [REQ-ADM-005](../../sdd/spec/setup-admin.md)

### GET /admin/cloudflare/gateway/options

Lists the account's AI Gateways and the selected gateway's dynamic routes, alongside resolved provisioning defaults, for the wizard's gateway dropdowns.

```http
GET /admin/cloudflare/gateway/options?gateway=<id>
```

**Authentication:** admin authentication

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Gateways and routes listed. | `{ "gateways": [...], "routes": [...], "defaults": { "accountId": string, "gatewayId": string, "providerName": string, "routeName": string, "publicModel": string } }` — `routeName` and `publicModel` are always the fixed stable public model `codeflare-mesh` (not configurable), matching the sibling `POST /admin/cloudflare/gateway/sync`; only `accountId`, `gatewayId`, and `providerName` reflect resolved, request-overridable settings. |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `503` | Runtime Cloudflare account or token configuration is missing. | `{ "error": "cloudflare_runtime_config_missing" }` |

**Implements:** [REQ-GWY-005](../../sdd/spec/gateway.md)

### GET /admin/cloudflare/gateway/provision-status

Live-verifies whether the selected gateway carries the mesh route and canonical provider, so the Routing chip reflects that gateway's true state rather than the last-synced one.

```http
GET /admin/cloudflare/gateway/provision-status?gateway=<id>
```

**Authentication:** admin authentication

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Live provision status for the selected gateway. | `{ "gatewayId": string, "provisioned": boolean, "routeEnabled": boolean, "routeId"?: string, "providerId"?: string }` — `provisioned` is `true` only when the `codeflare-mesh` route is enabled and the name-derived canonical provider exists. |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `503` | Runtime Cloudflare account or token configuration is missing. | `{ "error": "cloudflare_runtime_config_missing" }` |

**Implements:** [REQ-GWY-008](../../sdd/spec/gateway.md), [REQ-ADM-024](../../sdd/spec/setup-admin.md)

### POST /admin/profiles/rollout

Stores a versioned profile rollout percentage.

```http
POST /admin/profiles/rollout
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `profileId` and numeric `rolloutPercent`.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Versioned profile rollout update is stored. | `{ "ok": true }` |
| `400` | Profile ID or rollout percentage is invalid. | Error object. |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |

**Implements:** [REQ-RUN-004](../../sdd/spec/runtime-profiles.md)

**Notes:** A rollout percentage above zero applies the per-mesh single-active invariant: the other active profiles in the target's mesh, plus any alias-overlapping active profile anywhere, are deactivated first, so each mesh serves one model and no alias ever has two active owners. ([REQ-RUN-009](../../sdd/spec/runtime-profiles.md#req-run-009-profile-seeding-and-activation-exclusivity))

### POST /admin/profiles/activate

Activates a profile and atomically deactivates the other active profiles in its mesh plus any active profile anywhere sharing one of its public aliases.

```http
POST /admin/profiles/activate
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `profileId`.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Target profile is activated, same-mesh and alias-overlapping active profiles are deactivated in the same operation, and a `profile_activated` audit event records the deactivated ids. | `{ "ok": true, "activated": string, "deactivated": string[] }` |
| `400` | `profileId` is missing or not a string. | `{ "error": "invalid_activation", "requestId": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `404` | Profile does not exist. | `{ "error": "unknown_profile", "requestId": string }` |

**Implements:** [REQ-RUN-009](../../sdd/spec/runtime-profiles.md), [REQ-ADM-009](../../sdd/spec/setup-admin.md)

### POST /admin/profiles/add

Creates a new inactive model profile from an operator-supplied model reference, serving mode, and runtime, so a model beyond the seeded set joins the catalog for rollout and activation without redeploying the Worker.

```http
POST /admin/profiles/add
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `modelRef` (required, trimmed, non-empty), `mode` (`single` or `split`, default `single`), `runtime` (`meshllm`, `llamacpp`, `vllm`, or `strata`, default `meshllm`), optional `name` (display name; defaults to the model-file segment), and optional `meshId` (an existing mesh id; absent means the default mesh).

Mode `split` builds a MeshLLM layer-package profile and forces `runtime: "meshllm"`; `runtime: "llamacpp"`, `runtime: "vllm"`, and `runtime: "strata"` are single-machine only and create direct profiles. A vLLM reference is a bare Hugging Face safetensors repository — a llama-style `:quant` file tag is rejected because vLLM does not load GGUF files in-tree. For Strata, the optional `strata` block follows the [same settings and defaults as the automation API](api-reference.md#strata-settings-and-resets). The profile id and own callable alias are derived from the reference.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | A new inactive profile is created in its mesh carrying that mesh's stable alias (`codeflare-mesh` for the default mesh) with `rolloutPercent` zero, `split` set per mode for MeshLLM, `runtime` set to the selected runtime, and a `profile_added` audit event records the reference and mesh. | `{ "ok": true, "profileId": string, "displayName": string, "split": boolean, "runtime": "meshllm" \| "llamacpp" \| "vllm" \| "strata", "model": ModelProjection }` |
| `400` | `modelRef` is missing/blank or carries a `:quant` tag with `runtime: "vllm"`, `runtime` is invalid, a direct runtime was requested with `mode: "split"`, or `meshId` named no existing mesh. | `{ "error": "invalid_model_ref" \| "invalid_runtime" \| "split_requires_meshllm" \| "unknown_mesh", "requestId": string }` See [Strata validation errors](api-reference.md#strata-validation-errors). |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `409` | The reference's derived profile id already exists, or a bind-port or callable-name claim conflicts at commit. | `{ "error": "duplicate_profile", "profileId": string, "requestId": string }`; commit-time claim conflict: `profile_changed`. |
| `502` | Could not resolve the immutable revision for a custom Strata source. Nothing was saved. | `strata_revision_unavailable` error body. |

For Strata field defaults and resets, see [Strata settings](api-reference.md#strata-settings-and-resets).

**Implements:** [REQ-RUN-011](../../sdd/spec/runtime-profiles.md), [REQ-RUN-013](../../sdd/spec/runtime-profiles.md#req-run-013-direct-llamacpp-custom-profiles), [REQ-RUN-021](../../sdd/spec/runtime-profiles.md#req-run-021-direct-vllm-custom-profiles), [REQ-ADM-025](../../sdd/spec/setup-admin.md), [REQ-ADM-027](../../sdd/spec/setup-admin.md#req-adm-027-model-naming-and-rename), [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles)

### POST /admin/profiles/config

Updates a model's serving settings — context window, model reference, VRAM budget, display name, callable name, sampling defaults, and runtime-specific tunables — through the same validated store path the automation API uses, bumping the profile version so a later default re-seed does not overwrite the edit.

```http
POST /admin/profiles/config
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `profileId` (required) plus any of `runtime` (`meshllm`, `llamacpp`, `vllm`, or `strata`), `contextWindow`, `modelRef` (non-empty string), `maxVramGb` (MeshLLM-only number `≥ 0`, `0` = no cap), `name` (display name; non-blank), `callName` (slugified callable alias; non-empty, not a reserved mesh stable alias — neither `codeflare-mesh` nor any name starting with `codeflare-mesh-` — and not a collision), `sampling` (profile-level sampling overrides; see below), `strata` (native runtime settings; [same validation and reset semantics as the automation API](api-reference.md#post-apiv1modelsid)), and `meshId` (an existing mesh id; moves the model to that machine group).

A changed call name keeps the profile's mesh stable alias. A changed `meshId` swaps in the new mesh's stable alias, deactivates the model (rollout zero) so it arrives switched off in its new mesh, bumps the profile version, and appends a `model_mesh_assigned` audit event with `{ "from": string, "to": string }`. Each field besides `profileId` is optional; an omitted field is left unchanged. For MeshLLM, llama.cpp and vLLM, top-level `contextWindow: null` acts as omission and `0` means Auto. For Strata, `null` restores the applicable format default unless the [top-level and nested values conflict](api-reference.md#strata-validation-errors). A fixed context starts at 262,144 tokens, subject to the chosen format’s upper limit.

MeshLLM profiles accept the per-model runtime tunables: `parallel`, `batch`, `ubatch`, `maxOutputTokens` (positive integers), `cacheTypeK` / `cacheTypeV` (`f16` \| `q8_0` \| `q4_0`), `flashAttn` (boolean), `toolEmulation` (boolean; `true` forces mesh-llm's server-side tool-call emulation for models whose template advertises a native tool grammar mesh-llm cannot parse; `null`/`false` restores native), `wireDtype` (`f16` \| `f32` \| `q8`; stage-lane activation precision), `prefillChunking` (`fixed` \| `adaptive-ramp`; prefill burst pacing), and `prefillChunkSize` (positive integer for fixed pacing).

The same request accepts `reasoning` (`{ enabled?, format?, budget? }`, layered onto the existing block) and `prefixCache` (`{ enabled?, payloadMode?, maxEntries?, sharedStrideTokens?, sharedRecordLimit? }`, layered; `payloadMode` is `resident-kv` \| `kv-recurrent` \| `full-state`, `maxEntries` is `1`-`128`). A positive integer / allowed string / boolean sets a tunable; `null` / `0` / `""` clears it back to Auto (the field is removed, so MeshLLM auto-plans it). Cleared staged-transport values resolve to the WARP-optimized defaults on split models: `q8` wire precision and `adaptive-ramp` prefill pacing keep the WARP stage lane responsive under load.

Direct llama.cpp profiles accept a `llamacpp` block. `parallel` is `-1` (Auto) or `>= 1`. `kvUnified` is boolean; `null` restores on, while off with Auto parallel is rejected. `gpuLayers` accepts `0`, a positive integer, `"auto"`, or `"all"`; `null` or `""` clears it. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings -->

`cachePrompt` is boolean and `cacheReuse` is an integer `>= 0`. `cacheTypeK` and `cacheTypeV` accept `f32`, `f16`, `bf16`, `q8_0`, `q4_0`, `q4_1`, `iq4_nl`, `q5_0`, or `q5_1`. `batch`, `ubatch`, and `maxOutputTokens` are positive integers; `null` or `0` clears these optional values. `flashAttn` is boolean and `null` clears it. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings -->

`mmproj` is boolean; `false` disables projector auto-load and `null` restores the default. `reasoning` accepts `{ enabled?, format?, budget? }`, while `null` clears the block. `bindPort` is optional and reserved ports are rejected. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveLlamaCppSettings -->

The launch source comprises `hfRepo`, `quant`, and optional `hfFile`. The model reference is authoritative: changing it re-derives repository and quantization and drops a stale file override. A source that does not reconstruct from the reference is refused with `model_source_mismatch`; a quant tag ending in `.` or containing whitespace is refused with `invalid_quant_tag`.

New direct llama.cpp profiles apply the proven direct defaults: context Auto (`0`), parallel Auto (`-1`), unified KV on, GPU layers `99`, `q4_0` KV cache, batch `8192`, micro-batch `2048`, flash attention on, prompt cache on with reuse `256`, generation cap `16384`, and `deepseek` reasoning. ([REQ-RUN-013](../../sdd/spec/runtime-profiles.md#req-run-013-direct-llamacpp-custom-profiles))

Direct vLLM profiles accept a `vllm` block: `maxNumSeqs` (integer `>= 1`; `null`/`0` clears to Auto), `gpuMemoryUtilization` (number in `(0, 1]`; `null`/`0` clears), `dtype` (`auto` \| `half` \| `float16` \| `bfloat16` \| `float` \| `float32`; `null`/`""` clears), `quantization` (non-empty method string, e.g. `awq`, `gptq`, `fp8`; `null`/`""` clears to checkpoint auto-detect), `contextWindow` (`0` = Auto or `>= 4096`), and optional `bindPort` (reserved agent ports are rejected with `bind_port_conflict`). The model reference stays a bare Hugging Face repository; a `:quant` tag or a stored launch source that no longer reconstructs from the reference is refused. New vLLM profiles leave every tunable unset so vLLM's model-derived defaults rule. <!-- @impl: packages/router-worker/src/profile-config.ts::resolveVllmSettings --> ([REQ-RUN-021](../../sdd/spec/runtime-profiles.md#req-run-021-direct-vllm-custom-profiles))

An invalid `vllm` block answers `400` with `invalid_vllm`, `invalid_maxNumSeqs`, `invalid_gpuMemoryUtilization`, `invalid_dtype`, or `invalid_quantization`; the shared `invalid_contextWindow`, `invalid_bindPort`, and `invalid_hfRepo` tokens cover its numeric and source fields. Naming a `runtime` converts a direct profile between `llamacpp` and `vllm` (the stale source block is dropped); converting a direct profile back to `meshllm` is not supported and answers `invalid_model_config`. <!-- @impl: packages/router-worker/src/profile-config.ts::configureVllmProfile --> ([REQ-RUN-021](../../sdd/spec/runtime-profiles.md#req-run-021-direct-vllm-custom-profiles))

Every runtime accepts the profile-level `sampling` block — `mode` (`thinking` \| `instruct`; `null`/`""` restores the reasoning-derived Auto), `temperature` (`0`–`2`), `topP` (above `0` up to `1`), `topK` (integer `>= 0`), `minP` (`0`–`1`), `presencePenalty` (`-2` to `2`), and `repetitionPenalty` (above `0` up to `2`). A `null` value clears one parameter back to the mode preset, a `null` block clears every override, and an invalid value answers `400` with `invalid_sampling`, `invalid_sampling_mode`, or the parameter's `invalid_sampling_<field>` token; unset parameters resolve from the mode preset and are injected per forwarded request at the data plane. <!-- @impl: packages/router-worker/src/sampling.ts::resolveSampling --> ([REQ-RUN-023](../../sdd/spec/runtime-profiles.md#req-run-023-sampling-parameter-defaults))

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The updated profile's settings (`displayName`/`callableNames` reflect a changed name or call name, `meshId` the profile's mesh); a `profile_configured` audit event records the context window, model reference, and runtime-relevant settings. | `{ "ok": true, "profileId": string, "contextWindow": number, "modelRef": string, "maxVramGb"?: number, "displayName": string, "callableNames": string[], "runtime"?: "meshllm" \| "llamacpp" \| "vllm", "meshId"?: string }` Strata: `{ "ok": true, "profileId": string, "model": ModelProjection }` (see [ModelProjection](api-reference.md#get-apiv1models)). |
| `400` | `profileId` is missing, the mesh id named no existing mesh, or the context window, model reference, VRAM budget, display name, call name, runtime, or runtime tunable was invalid — including a launch source that no longer reconstructs from the reference or a quant tag that resolves no file. | One token from the `400` list below the table. See [Strata validation errors](api-reference.md#strata-validation-errors). |
| `401` | Admin credential is missing or invalid. | Error object. |
| `404` | No profile with that id exists. | `unknown_profile` error body. |
| `409` | The call name fails validation, or the edit conflicts at commit. | `call_name_conflict` for a reserved mesh alias or a name already in use at validation. `profile_changed` for a stale snapshot or a competing bind-port or callable-name claim at commit. |
| `502` | Could not resolve the immutable revision for a custom Strata source. Nothing was saved. | `strata_revision_unavailable` error body. |

On `profile_changed`, fetch the current profile and retry only if it is still the intended profile.

The `400` token is one of `invalid_profile_config`, `unknown_mesh`, `invalid_context_window`, `invalid_model_ref`, `invalid_max_vram`, `invalid_display_name`, `invalid_call_name`, `invalid_runtime`, `invalid_parallel`, `invalid_batch`, `invalid_ubatch`, `invalid_maxOutputTokens`, `invalid_cacheTypeK`, `invalid_cacheTypeV`, `invalid_flash_attn`, `invalid_mmproj`, `invalid_kv_unified`, `kv_unified_auto_conflict`, `invalid_reasoning`, `invalid_prefix_cache`, `invalid_llamacpp`, `invalid_contextWindow`, `invalid_bindPort`, `invalid_hfRepo`, `invalid_cachePrompt`, `bind_port_conflict`, `invalid_quant_tag`, `model_source_mismatch`, `invalid_sampling`, `invalid_sampling_mode`, or the failing parameter's `invalid_sampling_<field>`.

For Strata field defaults and resets, see [Strata settings](api-reference.md#strata-settings-and-resets).

**Implements:** [REQ-ADM-021](../../sdd/spec/setup-admin.md#req-adm-021-model-serving-configuration), [REQ-ADM-027](../../sdd/spec/setup-admin.md#req-adm-027-model-naming-and-rename), [REQ-RUN-018](../../sdd/spec/runtime-profiles.md#req-run-018-direct-launch-source-integrity), [REQ-RUN-019](../../sdd/spec/runtime-profiles.md#req-run-019-direct-projector-control), [REQ-RUN-021](../../sdd/spec/runtime-profiles.md#req-run-021-direct-vllm-custom-profiles), [REQ-SCH-006](../../sdd/spec/state-scheduling.md#req-sch-006-mesh-registry-and-membership), [REQ-RUN-026](../../sdd/spec/runtime-profiles.md#req-run-026-direct-strata-profiles)

### POST /admin/profiles/delete

Permanently removes any switched-off model profile from the catalog, including the seed-once starter (a deleted starter never re-seeds); only the active model is refused.

```http
POST /admin/profiles/delete
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `profileId`.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The model is removed and a `profile_deleted` audit event records it. | `{ "ok": true, "profileId": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `404` | No profile with that id exists. | `{ "error": "unknown_profile", "requestId": string }` |
| `409` | The profile is active — deleting it would leave its mesh's stable route without a target; nothing was removed. | `{ "error": "model_active", "requestId": string }` |

**Implements:** [REQ-RUN-012](../../sdd/spec/runtime-profiles.md), [REQ-ADM-026](../../sdd/spec/setup-admin.md)

### POST /admin/profiles/duplicate

Clones a model profile into a switched-off copy in the same mesh — same model reference, runtime, context, and tunables — with display name `<source name> (copy)`, a derived unique call name (`<alias>-copy`, then `-copy-2`, …), its own profile id and bind port, version `1`, and rollout zero. The copy is an ordinary profile afterwards: editable, reassignable, activatable, and deletable. The automation twin is `POST /api/v1/models/{id}/duplicate`.

```http
POST /admin/profiles/duplicate
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `profileId` (the source model).

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `201` | The copy is created switched off in the source's mesh and a `model_duplicated` audit event targets the copy with `{ "from": string }` naming the source. | `{ "ok": true, "profileId": string, "model": Model }` |
| `400` | `profileId` is missing or not a string. | `{ "error": "invalid_profile_config", "requestId": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `404` | No profile with that id exists. | `{ "error": "unknown_profile", "requestId": string }` |
| `409` | The copy was not created due to a conflict. | `duplicate_profile` with `profileId` if that sibling already exists, `profile_changed` for a competing bind port or callable name, or `bind_port_conflict` if no Strata port is available. |

**Implements:** [REQ-RUN-017](../../sdd/spec/runtime-profiles.md#req-run-017-profile-duplication)

### POST /admin/mesh/rotate

Rotates a profile's mesh: increments the rotation counter and clears the stored mesh id, seed, and invite-token set so the fleet reforms a new mesh. The automation twin is `POST /api/v1/mesh/rotate`.

```http
POST /admin/mesh/rotate
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `profileId`.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Rotation counter is incremented, mesh state is cleared, and a `mesh_token_rotated` audit event is recorded; subsequent heartbeats re-elect a seed and reform the mesh under the new `--mesh-name codeflare-<profileId>-r<N>` identity. | `{ "ok": true, "profileId": string, "rotation": number }` |
| `400` | `profileId` is missing or empty. | `{ "error": "invalid_rotate" }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |
| `404` | Profile does not exist. | `{ "error": "unknown_profile" }` |
| `500` | The `MESH_STATE_KEY` Worker secret is not configured. | `{ "error": "mesh_state_key_missing" }` |

**Implements:** [REQ-SEC-006](../../sdd/spec/security.md), [REQ-ADM-009](../../sdd/spec/setup-admin.md)

**Notes:** The audit event carries profile id, rotation, and the previous mesh id — never token material. Invite-token values are never returned by this or any other admin endpoint. ([REQ-SEC-006](../../sdd/spec/security.md))

### GET /admin/agent-versions

Lists node-agent release tags from the repository's GitHub releases API together with the current desired version.

```http
GET /admin/agent-versions
```

**Authentication:** admin bearer token

**Origin check:** n/a

**Query parameters:** `refresh=1` rechecks GitHub even if the cached list is still fresh. It does not change the fleet version.

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Normal reads use a 10-minute cache. A failed refresh returns the last list as stale, or `releases_fetch_failed` if no list is cached. The deployed installer’s published tag remains listed either way. | `{ "tags": string[], "fetchedAt"?: number, "stale": boolean, "desired"?: string, "error"?: string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |

**Implements:** [REQ-ADM-008](../../sdd/spec/setup-admin.md)

### POST /admin/agent-version

Selects the fleet-wide desired node-agent version from the release list or the deployed installer’s published tag. Other missing tags trigger a refresh before rejection.

```http
POST /admin/agent-version
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `version`.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The validated version becomes the fleet’s desired version and records an `agent_version_selected` audit event. A subsequent successful heartbeat includes `desiredAgentVersion`. | `{ "ok": true, "desired": string }` |
| `400` | `invalid_version` means `version` is missing, empty, or not a string. `unknown_version` means it is neither the deployed installer tag nor present in the release list after refresh. | `{ "error": "invalid_version" }` or `{ "error": "unknown_version", "version": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |

**Implements:** [REQ-ADM-008](../../sdd/spec/setup-admin.md)

### GET /admin/runtime-versions

Lists compatible runtime releases and the fleet’s desired version for MeshLLM, llama.cpp, vLLM, and Strata. Strata tags refer to signed publisher bundles.

```http
GET /admin/runtime-versions
```

**Authentication:** admin bearer token

**Origin check:** n/a

**Request body:** None.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | Available versions and desired selections. Failed refreshes can return a stale list. | [Runtime version list](#runtime-version-list). |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |

**Implements:** [REQ-ADM-033](../../sdd/spec/setup-admin.md#req-adm-033-runtime-binary-version-and-install-visibility), [REQ-NODE-014](../../sdd/spec/node-agent.md#req-node-014-configurable-runtime-release-source)

#### Runtime version list

The response contains `meshllm`, `llamacpp`, `vllm`, and `strata`. Each entry has `tags: string[]`, `desired: string`, `stale: boolean`, optional `fetchedAt: number`, and optional `error: string`. Stale Strata alternatives are for display only. The embedded `v0.2.29` baseline remains selectable. The `strata` entry also includes `freshForMs: number`, the remaining freshness at response generation, or zero when stale. <!-- @impl: packages/router-worker/src/runtime-versions.ts::handleRuntimeVersionsList -->

`meshllm` also includes `source` (`official` or `fork`), `officialRepository`, and `forkRepository` when a fork is configured. vLLM tags come from `vllm-project/vllm` (for example `v0.27.1`).

### POST /admin/runtime-versions

Sets desired fleet runtime versions. Nodes receive the choices on claim or heartbeat and reconcile the applicable selected runtime. Omitted runtimes keep their selection.

```http
POST /admin/runtime-versions
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with any of `meshllm`, `llamacpp`, `vllm`, and `strata`; or `{ "meshllmSource": "official" | "fork" }` to switch the mesh-llm binary source (posted on its own — source and version selection are separate operations). The built-in Strata baseline `v0.2.29` is accepted directly. Alternatives require a fresh verified list.

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | All versions are validated before the desired values and `runtime_versions_selected` audit event commit together. | `{ "ok": true, "desired": { "meshllm": string, "llamacpp": string, "vllm": string, "strata": string } }` |
| `200` | A `meshllmSource` change is stored and recorded as a `runtime_source_selected` audit event. | `{ "ok": true, "source": "official" \| "fork" }` |
| `400` | One or more selections are invalid or unavailable. | [Runtime selection errors](#runtime-selection-errors). |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |

**Implements:** [REQ-ADM-033](../../sdd/spec/setup-admin.md#req-adm-033-runtime-binary-version-and-install-visibility), [REQ-NODE-014](../../sdd/spec/node-agent.md#req-node-014-configurable-runtime-release-source)

#### Runtime selection errors

- Missing versions or a mixed source/version write: `invalid_runtime_versions`.
- Malformed version: `invalid_meshllm_version`, `invalid_llamacpp_version`, `invalid_vllm_version`, or `invalid_strata_version`.
- Unavailable version: `unknown_meshllm_version`, `unknown_llamacpp_version`, `unknown_vllm_version`, or `unknown_strata_version`; the response also includes the requested `version`.
- Bad MeshLLM source or unavailable fork: `invalid_meshllm_source` or `meshllm_fork_unavailable`.

### POST /admin/settings

Persists operator-tunable fleet settings. Currently accepts the offline-machine prune window. The automation twins are `GET /api/v1/settings` (read) and `PUT /api/v1/settings` (write).

```http
POST /admin/settings
```

**Authentication:** admin bearer token

**Origin check:** Conditional for Access-backed mutations; requires same-origin `Origin`/`Referer` or `Sec-Fetch-Site: same-origin` / `none`. Bearer paths are exempt.

**Request body:** JSON body with `offlinePruneSeconds` (non-negative integer; `0` disables pruning). A machine offline longer than this window is removed on the next admin status read and must re-enroll; the default when unset is 2592000 (30 days).

**Response**

| Status | Outcome | Body |
| --- | --- | --- |
| `200` | The window is stored and recorded as a `settings_updated` audit event. | `{ "ok": true, "offlinePruneSeconds": number }` |
| `400` | `offlinePruneSeconds` is missing, non-integer, or negative. | `{ "error": "invalid_settings", "requestId": string }` |
| `401` | Admin credential is missing or invalid. | `{ "error": "unauthorized" }` |

**Implements:** [REQ-ADM-020](../../sdd/spec/setup-admin.md)

## Source anchors and specification backlinks

| Surface | Specification | Source |
|---|---|---|
| Admin UI | [setup-admin.md](../../sdd/spec/setup-admin.md) | `packages/router-worker/src/admin-ui.ts::ADMIN_UI_ANCHORS` <!-- @impl: packages/router-worker/src/admin-ui.ts::ADMIN_UI_ANCHORS --> |
| Admin routes | [setup-admin.md](../../sdd/spec/setup-admin.md) | `packages/router-worker/src/router.ts::ROUTER_ANCHORS` <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> |
| Installer routes | [setup-admin.md](../../sdd/spec/setup-admin.md) | `packages/router-worker/src/installers.ts::INSTALLER_ANCHORS` <!-- @impl: packages/router-worker/src/installers.ts::INSTALLER_ANCHORS --> |
| Gateway sync | [gateway.md](../../sdd/spec/gateway.md) | `packages/router-worker/src/cloudflare-api.ts::CLOUDFLARE_API_ANCHORS` <!-- @impl: packages/router-worker/src/cloudflare-api.ts::CLOUDFLARE_API_ANCHORS --> |
| Access verification | [security.md](../../sdd/spec/security.md) | `packages/router-worker/src/access.ts::ACCESS_ANCHORS` <!-- @impl: packages/router-worker/src/access.ts::ACCESS_ANCHORS --> |
| Access provisioning | [setup-admin.md](../../sdd/spec/setup-admin.md) | `packages/router-worker/src/access-provisioning.ts::ACCESS_PROVISIONING_ANCHORS` <!-- @impl: packages/router-worker/src/access-provisioning.ts::ACCESS_PROVISIONING_ANCHORS --> |
| Setup phases | [setup-admin.md](../../sdd/spec/setup-admin.md) | `packages/router-worker/src/setup-state.ts::SETUP_STATE_ANCHORS` <!-- @impl: packages/router-worker/src/setup-state.ts::SETUP_STATE_ANCHORS --> |
| Mesh rotation | [security.md](../../sdd/spec/security.md) | `packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS` <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> |
| Mesh registry | [state-scheduling.md](../../sdd/spec/state-scheduling.md) | `packages/router-worker/src/meshes.ts::MESHES_ANCHORS`, `packages/router-worker/src/handlers/meshes.ts::meshListCore` <!-- @impl: packages/router-worker/src/meshes.ts::MESHES_ANCHORS --> <!-- @impl: packages/router-worker/src/handlers/meshes.ts::meshListCore --> |
| Agent versions | [setup-admin.md](../../sdd/spec/setup-admin.md) | `packages/router-worker/src/agent-versions.ts::AGENT_VERSIONS_ANCHORS` <!-- @impl: packages/router-worker/src/agent-versions.ts::AGENT_VERSIONS_ANCHORS --> |
