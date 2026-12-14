# Router Worker

This domain covers the public Worker that receives provider calls, protects route families, rewrites requests, and forwards inference traffic through Workers VPC.

---

### REQ-RTR-001: Route family separation

**Intent:** The Worker must apply the right authentication policy to each route family. Provider credentials must not block setup, node, installer, or admin routes that use different credentials.

**Applies To:** Client

**Acceptance Criteria:**

1. Health, installer, and Admin UI shell routes are evaluated before provider authentication. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-admin-console.test.ts (REQ-ADM-006 REQ-ADM-035 serves a responsive browser admin UI for every admin-facing function) -->
2. Node claim, heartbeat, and unregister routes use setup or node credentials rather than provider credentials. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-GWY-001 REQ-RTR-001 separates health, provider, node, and admin route families) -->
3. Authenticated admin action routes use admin session or admin token credentials rather than provider credentials. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-GWY-001 REQ-RTR-001 separates health, provider, node, and admin route families) -->
4. Provider authentication applies only to provider model-listing and chat-completion route families. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-GWY-001 REQ-RTR-001 separates health, provider, node, and admin route families) -->
5. Unknown routes return a not-found response after all known route families are checked. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-GWY-001 REQ-RTR-001 separates health, provider, node, and admin route families) -->

**Constraints:** [CON-CF-002](constraints.md#con-cf-002-worker-runtime-compatibility), [CON-SEC-001](constraints.md#con-sec-001-separate-credential-classes)

**Priority:** P0

**Dependencies:** [REQ-GWY-002](gateway.md#req-gwy-002-provider-token-contract)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RTR-002: Chat completion forwarding

**Intent:** The Worker must accept OpenAI-compatible chat requests, choose a node, rewrite the public model alias, and forward the request to the selected node through the private Mesh path.

**Applies To:** Client

**Acceptance Criteria:**

1. The Worker validates that the chat request body is JSON and within the configured maximum size. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-002 REQ-SCH-002 REQ-OBS-001 forwards the rewritten chat request to the selected node and streams the response) -->
2. The Worker maps the inbound `model` value to the active model profile before reserving a node, including normalizing AI Gateway dynamic-route names such as `dynamic/codeflare-mesh` to the stable public alias. <!-- @impl: packages/router-worker/src/inference.ts::routablePublicModel --> <!-- @impl: packages/router-worker/src/inference.ts::runInference --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-002 REQ-SCH-002 REQ-OBS-001 forwards the rewritten chat request to the selected node and streams the response) --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-GWY-003 REQ-RTR-002 accepts AI Gateway dynamic route model names for MeshLLM profiles) -->
3. The Worker selects an eligible node before forwarding the request and holds no reservation state. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-002 REQ-SCH-002 REQ-OBS-001 forwards the rewritten chat request to the selected node and streams the response) -->
4. The forwarded request replaces the public alias or dynamic-route alias with the selected node's upstream runtime model name — for a direct vLLM profile, its Hugging Face repository. <!-- @impl: packages/router-worker/src/inference.ts::forwardInference --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-002 REQ-SCH-002 REQ-OBS-001 forwards the rewritten chat request to the selected node and streams the response) --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-GWY-003 REQ-RTR-002 accepts AI Gateway dynamic route model names for MeshLLM profiles) --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RUN-021 dispatches a vllm profile direct with session affinity and the node credential boundary) -->
5. The forwarded request is sent with Worker-to-Mesh transport to the selected Mesh IP and port, and the node's response streams straight back. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-002 REQ-SCH-002 REQ-OBS-001 forwards the rewritten chat request to the selected node and streams the response) -->

**Constraints:** [CON-CF-002](constraints.md#con-cf-002-worker-runtime-compatibility), [CON-NET-001](constraints.md#con-net-001-mesh-destination-validation)

**Priority:** P0

**Dependencies:** [REQ-RTR-001](#req-rtr-001-route-family-separation), [REQ-SCH-002](state-scheduling.md#req-sch-002-stateless-entry-node-forwarding), [REQ-RUN-001](runtime-profiles.md#req-run-001-stable-public-model)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RTR-003: Streaming pass-through

**Intent:** Streaming responses must preserve OpenAI-compatible Server-Sent Events so coding agents can receive tokens as soon as the local runtime emits them.

**Applies To:** Client

**Acceptance Criteria:**

1. When the upstream node returns a stream, the Worker returns the same response body stream to AI Gateway. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-003 streams upstream bodies without buffering them first) -->
2. The Worker does not buffer a full streaming response before returning it. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-003 streams upstream bodies without buffering them first) -->
3. The Worker does not retry after upstream generation has started. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-003 streams upstream bodies without buffering them first) -->

**Constraints:** [CON-CF-002](constraints.md#con-cf-002-worker-runtime-compatibility)

**Priority:** P0

**Dependencies:** [REQ-RTR-002](#req-rtr-002-chat-completion-forwarding)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RTR-004: Mesh destination safety

**Intent:** Nodes must be reachable by private Mesh address without letting a compromised node register arbitrary URLs or force the Worker to fetch public endpoints.

**Applies To:** Admin

**Acceptance Criteria:**

1. Node records store Mesh IP and port as separate fields. <!-- @impl: packages/router-worker/src/scheduler.ts::SCHEDULER_ANCHORS --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-004 accepts only configured Mesh IP destinations and proxy ports) -->
2. The router accepts only canonical dotted-decimal IPv4 Mesh IPs within configured private CIDRs. <!-- @impl: packages/router-worker/src/scheduler.ts::isSafeMeshTarget --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-004 accepts only configured Mesh IP destinations and proxy ports) --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-ADM-020 reports a ready node as Disconnected when the router cannot reach it and restores Serving on recovery) -->
3. The router accepts node ports only when they match the allowed port set. <!-- @impl: packages/router-worker/src/scheduler.ts::isSafeMeshTarget --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-004 accepts only configured Mesh IP destinations and proxy ports) -->
4. The Worker constructs target URLs itself from validated Mesh IP and port fields. <!-- @impl: packages/router-worker/src/scheduler.ts::meshUrl --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-004 accepts only configured Mesh IP destinations and proxy ports) -->
5. The Worker rejects node records that contain a full upstream URL. <!-- @impl: packages/router-worker/src/scheduler.ts::isSafeMeshTarget --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-004 accepts only configured Mesh IP destinations and proxy ports) -->
6. The Worker uses manual redirect handling for Mesh forwarding and rejects node redirects instead of following an unvalidated destination. <!-- @impl: packages/router-worker/src/inference.ts::forwardInference --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-004 rejects node redirects instead of following a new destination) -->

**Constraints:** [CON-NET-001](constraints.md#con-net-001-mesh-destination-validation), [CON-SEC-001](constraints.md#con-sec-001-separate-credential-classes)

**Priority:** P0

**Dependencies:** [REQ-NODE-002](node-agent.md#req-node-002-node-claim-and-heartbeat)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RTR-005: Malformed request body handling

**Intent:** A client that sends a body that is not valid JSON is making a client error, so every endpoint that reads a JSON body must answer with a clear `400`, never an ambiguous `500` and never a silent fallback to defaults. The guard is a typed request-body parse error, so a server-side parse fault (a stored record or a decrypted payload) is never mistaken for client error and still surfaces as an audited `500`. A route whose body is optional still accepts an absent body and applies its defaults; only a present, malformed body is rejected.

**Applies To:** Node Agent, Admin, Automation

**Acceptance Criteria:**

1. A request whose body fails to parse as JSON is rejected with `400` `invalid_json` on every endpoint that reads a JSON request body — across the `/api/v1`, `/admin`, and `/node` surfaces, including routes whose body is otherwise optional. <!-- @impl: packages/router-worker/src/router.ts::createRouter --> <!-- @impl: packages/router-worker/src/errors.ts::InvalidJsonBodyError --> <!-- @impl: packages/router-worker/src/http.ts::readOptionalObject --> <!-- @test: packages/router-worker/src/router-api-fleet.test.ts (REQ-RTR-005 rejects a malformed JSON body with 400 invalid_json on an api endpoint) --> <!-- @test: packages/router-worker/src/router-api-fleet.test.ts (REQ-RTR-005 rejects a malformed JSON body with 400 invalid_json on a node endpoint) --> <!-- @test: packages/router-worker/src/router-api-fleet.test.ts (REQ-RTR-005 rejects a malformed JSON body with 400 invalid_json on an admin endpoint) --> <!-- @test: packages/router-worker/src/router-api-fleet.test.ts (REQ-RTR-005 rejects a malformed body but accepts an absent one on an optional-body route) -->
2. A route whose JSON body is optional still accepts a request with no body and applies its defaults, rather than returning `400`. <!-- @impl: packages/router-worker/src/http.ts::readOptionalObject --> <!-- @test: packages/router-worker/src/router-api-fleet.test.ts (REQ-RTR-005 rejects a malformed body but accepts an absent one on an optional-body route) -->

**Constraints:** [CON-CF-002](constraints.md#con-cf-002-worker-runtime-compatibility)

**Priority:** P2

**Dependencies:** [REQ-RTR-002](#req-rtr-002-chat-completion-forwarding)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-RTR-006: Declared credential gates

**Intent:** Which credential opens a route must be readable in one place and enforced from that same place. When each handler performed its own check, the declaration and the enforcement could drift apart silently, and an operation reachable from both the console and the automation API had to be written twice because the two copies differed only in the check at the top. Declaring the credential on the route and enforcing it before dispatch makes the table the authority: a handler cannot under-gate its route by omitting a check, and one handler can serve two routes that admit different callers.

**Applies To:** Node Agent, Admin, Automation, Client

**Acceptance Criteria:**

1. Every route declares its required credential class in one ordered table, and each declaration names a class its route family permits. <!-- @impl: packages/router-worker/src/routes.ts::RouteGate --> <!-- @impl: packages/router-worker/src/router.ts::ROUTES --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-006 REQ-SEC-001 refuses every gated route without a credential and keeps each gate in its route family) -->
2. The declared credential class is enforced once before the handler runs, so a route cannot be under-gated by a handler that omits the check. <!-- @impl: packages/router-worker/src/auth-gates.ts::resolveGate --> <!-- @impl: packages/router-worker/src/router.ts::createRouter --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-006 REQ-SEC-001 refuses every gated route without a credential and keeps each gate in its route family) --> <!-- @test: packages/router-worker/src/router-setup.test.ts (REQ-RTR-006 REQ-SEC-010 refuses every admin-gated route to a verified read-only user) -->
3. A value the gate is expected to resolve is never passed to its handler as absent; the dispatcher raises an audited error instead. <!-- @impl: packages/router-worker/src/router.ts::required --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-006 refuses a gate-provided value the route did not resolve rather than passing undefined) -->
4. Two routes sharing one handler are separated only by the credential each declares. <!-- @impl: packages/router-worker/src/router.ts::ROUTES --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-006 REQ-SEC-001 admits a shared handler only through the credential its own route declares) -->
5. A per-node credential is the one class the dispatcher cannot resolve, because the token is selected by the node named in the request body; those routes verify it themselves. <!-- @impl: packages/router-worker/src/auth-gates.ts::resolveGate --> <!-- @test: packages/router-worker/src/router-routing.test.ts (REQ-RTR-006 REQ-SEC-001 refuses every gated route without a credential and keeps each gate in its route family) -->

**Constraints:** [CON-CF-002](constraints.md#con-cf-002-worker-runtime-compatibility), [CON-SEC-001](constraints.md#con-sec-001-separate-credential-classes)

**Priority:** P0

**Dependencies:** [REQ-RTR-001](#req-rtr-001-route-family-separation)

**Verification:** Automated test

**Status:** Implemented

---

## Related documentation

- [documentation/lanes/architecture.md](../../documentation/lanes/architecture.md)
- [documentation/lanes/api-reference.md](../../documentation/lanes/api-reference.md)
- [documentation/lanes/observability.md](../../documentation/lanes/observability.md)
- [documentation/lanes/security.md](../../documentation/lanes/security.md)
