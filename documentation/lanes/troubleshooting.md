# Troubleshooting

## Contents

- [AI Gateway returns authentication errors](#ai-gateway-returns-authentication-errors)
- [Worker cannot reach node](#worker-cannot-reach-node)
- [Node shows offline while its agent is running](#node-shows-offline-while-its-agent-is-running)
- [Node service crash-loops after install](#node-service-crash-loops-after-install)
- [Node cannot determine its Mesh IP](#node-cannot-determine-its-mesh-ip)
- [Requests return 503 no_healthy_node](#requests-return-503-no_healthy_node)
- [Node stays orange and serves nothing](#node-stays-orange-and-serves-nothing)
- [Session latency suddenly increases](#session-latency-suddenly-increases)
- [Prompt-prefix (input) caching is never reused and every request re-prefills](#prompt-prefix-input-caching-is-never-reused-and-every-request-re-prefills)
- [Installer cannot verify artifact](#installer-cannot-verify-artifact)
- [Node reports dependency-missing](#node-reports-dependency-missing)
- [Runtime exits with `libcudart.so.<N>: cannot open shared object file`](#runtime-exits-with-libcudartson-cannot-open-shared-object-file)
- [Peer count stays at one](#peer-count-stays-at-one)
- [Model never appears in ready models](#model-never-appears-in-ready-models)
- [Strata model deployment fails](#strata-model-deployment-fails)
- [Direct llama.cpp model fails to load (`failed to load model`)](#direct-llamacpp-model-fails-to-load-failed-to-load-model)
- [vLLM model never schedules or reports dependency-missing](#vllm-model-never-schedules-or-reports-dependency-missing)
- [Requests fail briefly after mesh rotation](#requests-fail-briefly-after-mesh-rotation)
- [Admin status shows mesh_state_key_missing](#admin-status-shows-mesh_state_key_missing)
- [Dashboard shows "The router hit a temporary error"](#dashboard-shows-the-router-hit-a-temporary-error)
- [Setup step fails after a Cloudflare permission or API error](#setup-step-fails-after-a-cloudflare-permission-or-api-error)
- [AI Gateway sync fails with an actionable message](#ai-gateway-sync-fails-with-an-actionable-message)
- [Clients get "Model execution failed" from the dynamic route while the playground works](#clients-get-model-execution-failed-from-the-dynamic-route-while-the-playground-works)
- [Requests return 429 rate_limited](#requests-return-429-rate_limited)
- [Agent update checksum mismatch](#agent-update-checksum-mismatch)
- [Source anchors and specification backlinks](#source-anchors-and-specification-backlinks)

## AI Gateway returns authentication errors

**Symptom:** Gateway calls reach the Worker but `/v1/*` responds with an auth error.

**Cause:** The provider key/BYOK value does not match the router provider token verifier, or Gateway sends the credential in a different header than expected.

**Fix:** Run the header validation path during initial setup, confirm header names only, rotate the provider token if needed, and update the Gateway provider key. ([REQ-GWY-002](../../sdd/spec/gateway.md)) ([REQ-GWY-004](../../sdd/spec/gateway.md))

## Worker cannot reach node

**Symptom:** Router returns service-unavailable errors, or requests to a registered node stall on a handshake timeout.

**Cause:** Mesh IP, allowed CIDR, listener binding, WARP enrollment, or the Workers VPC binding is wrong; a default-deny host firewall is dropping inbound WARP traffic; or the WARP-to-WARP network policy is off.

**Fix:** The agent auto-provisions the inbound mesh firewall rule at startup — if its log reports the rule was not provisioned, allow inbound TCP on the mesh port over the WARP interface by hand (`ufw allow in on <WARP-interface> to any port <inferencePort> proto tcp`). Confirm the *Allow all Cloudflare One traffic to reach enrolled devices* Zero Trust toggle is on, verify WARP/Mesh enrollment and the Mesh IP in admin status, confirm the listener port, and check `env.MESH.fetch` against the node health endpoint. ([REQ-NODE-010](../../sdd/spec/node-agent.md)) ([REQ-RTR-004](../../sdd/spec/router-worker.md)) ([REQ-NODE-002](../../sdd/spec/node-agent.md))

## Node shows offline while its agent is running

**Symptom:** The console reports the node offline and `lastSeenAt` stops advancing, but the agent process is alive on the host (possibly with an established connection to the router).

**Cause:** The node's heartbeats are failing — an auth rejection (`router returned 401` after a token problem), an invalid heartbeat field (identity, configuration, or runtime metrics), or a network path fault. Agents before v0.1.0-dev.112 swallowed these failures silently and could also block the first heartbeat behind a hanging runtime download.

**Fix:** Check the agent foreground output or service log for `heartbeat failed` and `heartbeat recovered`, or the local dashboard for `lastHeartbeatError`. A `401` means the node credential is no longer valid; re-enroll with a fresh setup token. Update agents older than v0.1.0-dev.112 for heartbeat failure visibility and startup heartbeats that do not wait on provisioning. ([REQ-NODE-002](../../sdd/spec/node-agent.md#req-node-002-node-claim-and-heartbeat))

For HTTP `400`, the agent log and local dashboard show only the status, not the rejected fields. If you have the structured Worker response, inspect `fields`: for `metrics`, consult the [heartbeat contract](api-reference.md#heartbeat-metrics-fields), including [native Strata placement validation](api-reference.md#native-strata-placement). A status-only `400` does not justify re-enrollment or configuration repair.

## Node service crash-loops after install

**Symptom:** The install command finishes but `inference-mesh-agent.service` restarts every few seconds and never enrolls; `journalctl -u inference-mesh-agent` shows a `read config: open ... no such file or directory` error and the setup token stays unconsumed.

**Cause:** The service resolved a config path that differs from where the install step wrote it — typically because the unit ran without an explicit config path and fell back to a home-relative or working-directory-relative location.

**Fix:** Use an installer that runs the agent with `--config` and sets `INFERENCE_MESH_CONFIG` to the system state path (`/var/lib/inference-mesh/config.json`) with a matching `WorkingDirectory`; confirm the file exists and re-run the install command to regenerate the unit. ([REQ-NODE-001](../../sdd/spec/node-agent.md)) ([REQ-ADM-004](../../sdd/spec/setup-admin.md))

## Node cannot determine its Mesh IP

**Symptom:** The agent exits before claim with a message that the Mesh IP is unset and could not be auto-detected, or the claim is rejected for a missing `meshIp`.

**Cause:** No Cloudflare WARP adapter is connected, or more than one candidate address exists in the chosen tier so detection fails closed.

**Fix:** Connect WARP (desktop client or a headless `warp-cli` enrollment) so the node has a `100.96.0.0/12` address on the `CloudflareWARP` adapter, or set `meshIp` explicitly in the agent config to the node's WARP address. ([REQ-NODE-008](../../sdd/spec/node-agent.md))

## Requests return 503 no_healthy_node

**Symptom:** Client receives `503` with `no_healthy_node` plus a request ID. (A `502 node_unreachable` is different: a node was selected but its Mesh transport failed.)

**Cause:** No eligible node can currently serve the requested public model: every candidate is offline, still downloading or starting, reporting an unsafe Mesh target, or has been deactivated by an operator. The router holds no reservation state, so a healthy idle node is never wedged out of selection by a leaked reservation.

**Fix:** Use the request ID to inspect admin status, then start another compatible node, reactivate a deactivated one (see [Node stays orange and serves nothing](#node-stays-orange-and-serves-nothing)), or switch the public alias to a ready fallback profile. A `502 node_unreachable` instead points at WARP reachability; see [Worker cannot reach node](#worker-cannot-reach-node). ([REQ-SCH-005](../../sdd/spec/state-scheduling.md)) ([REQ-RUN-004](../../sdd/spec/runtime-profiles.md)) ([REQ-SCH-002](../../sdd/spec/state-scheduling.md))

If the console **Speed Test** reports that no machine is ready, check the selected model’s deployment status, then open the machine drawer. Keep the request ID shown with the error. For Strata, see [Strata model deployment fails](#strata-model-deployment-fails). ([REQ-ADM-019](../../sdd/spec/setup-admin.md#req-adm-019-console-error-affordances))

## Node stays orange and serves nothing

**Symptom:** A node shows online and heartbeats normally, but its status reads deactivated (orange/yellow), it runs no `mesh-llm` process, and it is never selected for inference.

**Cause:** An operator deactivated the node, using the node detail drawer's Deactivate control or `POST /api/v1/nodes/{id}/deactivate`. A deactivated node stays enrolled and keeps heartbeating so it can be reactivated instantly, but the router answers its heartbeats with an empty desired-profile set, the agent never launches the runtime, and the node is excluded from selection.

**Fix:** This is expected while deactivation is intentional. To bring the node back into service, activate it from the node detail drawer or `POST /api/v1/nodes/{id}/activate`; its next heartbeat carries the active profiles again and the agent relaunches `mesh-llm`. ([REQ-ADM-030](../../sdd/spec/setup-admin.md#req-adm-030-node-deactivation-and-activation)) ([REQ-NODE-011](../../sdd/spec/node-agent.md#req-node-011-deactivated-nodes-run-no-model))

## Session latency suddenly increases

**Symptom:** A coding session that was fast starts spending time on long prefill.

**Cause:** The cache-warm peer changed (a node drained, a lease expired, or the runtime cache was cleared during a restart or profile switch), so `mesh-llm`'s KV-aware routing had to rebuild the prefix cache on another peer.

**Fix:** Check node eligibility, recent failures, runtime restarts, and audit events; confirm enough eligible peers stay online for `mesh-llm` to keep the prefix cache warm. ([REQ-SCH-002](../../sdd/spec/state-scheduling.md)) ([REQ-OBS-004](../../sdd/spec/observability.md))

## Prompt-prefix (input) caching is never reused and every request re-prefills

**Symptom:** Every request re-processes the whole prompt (`usage.prompt_tokens_details.cached_tokens` stays `0` and prefill is slow), even for requests that share a large system/context prefix.

**Cause:** The model's parallel lanes resolved to a single lane, so `mesh-llm`'s resident prefix cache never engages (it needs a shared multi-lane KV pool). Pinning a small context window is the usual trigger: a small `ctx_size` on a large model, or leaving lanes at `1`, collapses the lane count.

**Fix:** In the model's Manage drawer (Advanced runtime), set **Parallel lanes** to `2` or more, and leave **Context window** on Auto (or pin the model's real limit with **KV cache type** `q4_0`/`q8_0` so the large context still fits GPU memory). See [Model runtime tunables](configuration.md#model-runtime-tunables) for the full table and a proven high-throughput profile. ([REQ-RUN-003](../../sdd/spec/runtime-profiles.md#req-run-003-managed-meshllm-runtime), [REQ-ADM-021](../../sdd/spec/setup-admin.md#req-adm-021-model-serving-configuration))

## Installer cannot verify artifact

**Symptom:** Install script downloads an archive but refuses to install it.

**Cause:** The archive hash does not match `checksums.txt`, the checksum signature is missing when required, or the release manifest does not match the platform.

**Fix:** Re-run the deploy workflow, verify uploaded artifacts and checksums, and confirm the installer selected the correct OS/architecture asset. ([REQ-ADM-004](../../sdd/spec/setup-admin.md)) ([REQ-REL-003](../../sdd/spec/release-ci.md))

## Node reports dependency-missing

**Symptom:** Admin status shows a node with runtime state `dependency-missing`, and the node is not selected for requests.

**Cause:** The agent could not install or find the selected `mesh-llm` release. The asset may fail checksum verification or be unavailable for the node’s OS, architecture, and flavor. Release downloads also fail if HTTPS to the initial GitHub URL or its asset redirect is blocked.

**Fix:** Check the agent log for the `runtime dependency missing` cause, confirm the flavor configuration matches the node hardware, allow HTTPS to GitHub and its release-asset redirect destinations, then restart the agent service. ([REQ-NODE-006](../../sdd/spec/node-agent.md#req-node-006-meshllm-binary-install-and-update)) ([REQ-RUN-010](../../sdd/spec/runtime-profiles.md#req-run-010-meshllm-process-lifecycle)) ([REQ-SCH-003](../../sdd/spec/state-scheduling.md))

## Runtime exits with `libcudart.so.<N>: cannot open shared object file`

**Symptom:** A GPU node stays at runtime state `failed` with `runtime process exited before readiness`; the agent log or a manual `ldd` on `mesh-llm` shows a missing `libcudart.so.12` or `libcudart.so.13` (and companions `libcublas.so.<N>`, `libnccl.so.2`).

**Cause:** The downloaded CUDA build's flavor does not match the host's installed CUDA runtime major — the binary dlopens `libcudart.so.<major>` at startup, so a `cuda-12` build on a CUDA-13-only host (or vice versa) fails at library load before readiness. The agent now auto-selects `cuda-13` versus `cuda-12` from the host's resolvable `libcudart.so.<major>`, but a host whose CUDA libraries sit outside the loader cache and the scanned toolkit directories can still resolve the wrong flavor.

**Fix:** Confirm which runtime is installed (`ldconfig -p | grep libcudart`), then either add the CUDA library directory to the loader path (`ldconfig`) so detection can see it, or pin the matching build with the `meshllmFlavor` override (`cuda-12`, `cuda-13`, or `cpu`) in the node config and restart the agent service. ([REQ-NODE-006](../../sdd/spec/node-agent.md#req-node-006-meshllm-binary-install-and-update)) ([REQ-RUN-010](../../sdd/spec/runtime-profiles.md#req-run-010-meshllm-process-lifecycle))

## Peer count stays at one

**Symptom:** A split model node stays `starting`/`standby`, the node table says the mesh is waiting for peers, or a second node never joins the mesh: `peerCount` stays `0` or `1` and the mesh health entry never lists the joiner in `peerNodeIds`.

**Cause:** UDP is blocked on the profile's mesh bind port between the nodes' WARP IPs, the WARP split-tunnel configuration excludes `100.96.0.0/12` so mesh traffic bypasses the tunnel, the second node is not running the same active model/split profile, or the joining node is dialing with stale/missing join tokens.

**Fix:** Open the node's Manage drawer first: it shows the peer-discovery blocker with the bind port and next checks. The agent auto-provisions the inbound UDP rule for the profile's bind port on the WARP interface at startup and on every profile switch (ufw on Linux, `New-NetFirewallRule` on Windows; macOS's firewall is app-scoped and left manual), so a persistent block usually means ufw is absent, the WARP interface was not detected, or the host firewall is managed another way — add `ufw allow in on <WARP iface> to any port <bind port> proto udp` (or the platform equivalent) by hand. Also verify both nodes run the same active split profile/model, WARP routes include the mesh range on both nodes, and the split-tunnel does not exclude `100.96.0.0/12`. Check `tokenCount` and `rotation` in the `/admin/status` mesh health entry; rotate the mesh once to reissue tokens when they are stale. ([REQ-NODE-010](../../sdd/spec/node-agent.md#req-node-010-inbound-mesh-firewall-provisioning)) ([REQ-RUN-006](../../sdd/spec/runtime-profiles.md#req-run-006-private-mesh-formation)) ([REQ-RUN-008](../../sdd/spec/runtime-profiles.md#req-run-008-router-mesh-membership-authority)) ([REQ-OBS-007](../../sdd/spec/observability.md#req-obs-007-mesh-health-surface)) ([REQ-OBS-011](../../sdd/spec/observability.md#req-obs-011-runtime-error-surface))

## Model never appears in ready models

**Symptom:** Nodes join the mesh but the profile's model never shows up in mesh health `readyModels`, and member nodes stay `starting` or `downloading`.

**Cause:** A split profile's stages are incomplete — not every serving node needed for the layer split is online — the model download is still in progress, peer discovery is stuck, or MeshLLM's split planner rejected the available budgets. In the capacity case the peers can be connected and the API/console can be up while `/v1/models` stays empty; the key signal is a split-readiness blocker such as `split_capacity_shortfall` with participant planner capacity and shortfall bytes.

**Fix:** Compare `stageAssignments` / `stageCount` and `splitReadiness` in node metrics or `/api/v1/status?detail=full` against the online serving nodes for the profile, and check the node drawer's Mesh VRAM limit row. If the desired limit differs from the running launch budget, wait for the updated agent to restart from the current profile config. If a split runtime keeps reporting `waiting_for_peers` on consecutive heartbeats, or reports `mesh-llm readiness deadline exceeded`, the agent relaunches it automatically for the current mesh bootstrap/profile key. Use Force Reload from the node's Manage drawer or `POST /api/v1/nodes/{id}/reload` only if repeated heartbeats do not self-heal the stalled runtime. ([REQ-RUN-007](../../sdd/spec/runtime-profiles.md#req-run-007-split-serving-via-layer-packages)) ([REQ-RUN-005](../../sdd/spec/runtime-profiles.md#req-run-005-runtime-readiness-and-status-reporting)) ([REQ-ADM-032](../../sdd/spec/setup-admin.md#req-adm-032-node-force-reload))

## Strata model deployment fails

In **Mesh & Models**, the active Strata model counts a failure from an online, unpaused, assigned machine in the same mesh only when the attempted profile ID and version both match. For older or unattributed errors, open the machine drawer. On an offline, paused or draining machine, look for **Last reported runtime error**. ([REQ-OBS-012](../../sdd/spec/observability.md#req-obs-012-runtime-status-detail-surface))

The error can identify model selection, download, or setup. For setup, MTP conversion or DFlash2 fetch without a structured error, check `journalctl -u inference-mesh-agent`; raw setup stderr stays on the node. ([REQ-NODE-018](../../sdd/spec/node-agent.md#req-node-018-strata-native-provisioning))

If automatic CPU vision selection finds multiple projectors, check the candidates listed in the error. Even a single candidate is rejected if its publisher size or SHA-256 is missing. In **Vision projector GGUF**, enter the exact repository-relative path of a compatible, verifiable file in the pinned revision. To use text-only mode instead, set **Vision reader → Off** and clear **Vision projector GGUF** and **Max image tokens** if set. See [custom GGUF vision settings](configuration.md#native-strata-profiles). ([REQ-NODE-018](../../sdd/spec/node-agent.md#req-node-018-strata-native-provisioning))

When **Engine recovery** reports failure, unchanged heartbeats do not retry an exhausted recovery. Inspect the machine drawer's runtime error, use **Force Reload** when appropriate, and check **Inference readiness** separately; reload acknowledgement does not mean the model is serving. ([REQ-RUN-028](../../sdd/spec/runtime-profiles.md#req-run-028-bounded-strata-engine-recovery))

Missing or partial [native Strata placement diagnostics](api-reference.md#native-strata-placement) do not indicate a readiness failure. Check **Inference readiness** and the current profile revision separately. If `lastError` reports native Control exit or a readiness timeout, check the local agent service log (`journalctl -u inference-mesh-agent`). For a timeout, it includes a bounded engine-log excerpt when available; captured output stays local. ([REQ-OBS-016](../../sdd/spec/observability.md#req-obs-016-native-strata-expert-placement-diagnostics))

## Direct llama.cpp model fails to load (`failed to load model`)

**Symptom:** The node stays `online` but the profile never serves: `runtimeState: failed`, `lastError: "llama.cpp readiness timed out"`, and the gateway returns `503 no_healthy_node` fleet-wide. The runtime's stderr shows the model resolving to nothing:

```
load_model: loading model 'unsloth/Qwen3.8-27B-GGUF:UD-Q3_K_XL.'
common_init_: failed to load model ''
srv  llama_server: exiting due to model loading error
```

**Cause:** The profile's launch source does not name a real Hugging Face file. The classic case is a typo in the quantization tag — a trailing `.` (a `.gguf` copy-paste that overshot by one character, as in `UD-Q3_K_XL.` above) or embedded whitespace — so the source matches no file and model resolution returns empty. The stored launch source must reconstruct exactly from the model reference.

**Fix:**

1. Confirm the effective launch source in the model drawer's read-only **Launch source** row (the stored `hfRepo:quant`, plus any `hfFile` override) and compare it with the model reference.
2. Correct the reference through `POST /api/v1/models/{id}` (or `POST /admin/profiles/config`). A changed reference automatically re-derives the repository and quantization and drops a stale file override:

   ```bash
   curl -s -X POST "https://mesh.example.com/api/v1/models/{profileId}" \
     -H "authorization: Bearer $AUTOMATION_TOKEN" \
     -H "content-type: application/json" \
     -d '{"modelRef":"unsloth/Qwen3.8-27B-GGUF:UD-Q3_K_XL"}'
   ```

   Supply explicit source fields only when repairing stored source data without changing the reference. A mismatch is refused with `model_source_mismatch`; a trailing-dot or whitespace quant tag is refused with `invalid_quant_tag`.
3. Once the runtime reports `ready`, check [router status](api-reference.md#get-apiv1nodes). `Preparing` means no fresh reachability verdict: recheck on the next poll. For `Disconnected`, check the private inference path.
4. Once the router shows `Serving`, retry inference separately to verify that `no_healthy_node` has cleared.

([REQ-RUN-018](../../sdd/spec/runtime-profiles.md#req-run-018-direct-launch-source-integrity)) ([REQ-RUN-015](../../sdd/spec/runtime-profiles.md#req-run-015-direct-llamacpp-launch-rendering)) ([REQ-ADM-020](../../sdd/spec/setup-admin.md#req-adm-020-node-status-clarity-and-filtering))

## vLLM model never schedules or reports dependency-missing

**Symptom:** A vLLM profile is active but the gateway returns `503 no_healthy_node`, or the node shows `dependency-missing` even though the machine has a GPU.

**Cause:** One of three fail-closed gates. (1) The scheduler selects a node for vLLM work only when its heartbeat reports observed `platform: "linux"` and `cudaAvailable: true` — a Windows/macOS machine, a Linux machine without a working `nvidia-smi`, or an agent too old to probe capabilities is never selected. (2) The agent refuses to install vLLM on a non-Linux or CUDA-less host, or when the data directory has less than ~15 GB free for the CUDA-torch environment — both surface as `dependency-missing` naming the cause. (3) A `uv` toolchain download whose SHA-256 does not match the embedded pin is refused.

**Fix:** Confirm the node runs Linux with a working `nvidia-smi`, update the agent to a capability-reporting release, free disk space under the agent data directory, then restart the agent service. A first vLLM launch also downloads the full safetensors model before serving; the readiness window is deliberately long, so a `starting` state during a large download is normal, not a failure. ([REQ-SCH-003](../../sdd/spec/state-scheduling.md#req-sch-003-node-eligibility-and-scheduler-miss-responses)) ([REQ-NODE-017](../../sdd/spec/node-agent.md#req-node-017-vllm-runtime-bootstrap)) ([REQ-RUN-022](../../sdd/spec/runtime-profiles.md#req-run-022-direct-vllm-launch-rendering))

## Requests fail briefly after mesh rotation

**Symptom:** Right after an admin mesh rotation, member nodes restart and some requests fail over to other nodes or queue.

**Cause:** Rotation is a deliberate hard cut: the incremented rotation counter renders a new mesh name, and every member drains and restarts into the new mesh, which takes up to about two minutes to reconverge.

**Fix:** Treat up to two minutes of restarts and reconnects as expected, wait for the mesh health entry to show the new rotation with peers rejoined, and do not trigger rotations in quick succession. ([REQ-SEC-006](../../sdd/spec/security.md#req-sec-006-mesh-token-lifecycle))

## Admin status shows mesh_state_key_missing

**Symptom:** The admin UI shows a `mesh_state_key_missing` banner, mesh rotation returns an error, and no mesh bootstrap is issued, while claim, heartbeats, and scheduling of already-ready nodes keep working.

**Cause:** The `MESH_STATE_KEY` Worker secret is unset, so the Worker cannot encrypt or decrypt mesh state and the mesh endpoints fail closed.

**Fix:** Run the deploy workflow, which validates the secret and sets it on the Worker, then confirm the banner clears from admin status. ([REQ-SEC-006](../../sdd/spec/security.md#req-sec-006-mesh-token-lifecycle))

## Dashboard shows "The router hit a temporary error"

**Symptom:** An admin or read-only user action in the console shows a toast and result reading "The router hit a temporary error. Give it a moment and try again. (request <id>)" instead of completing.

**Cause:** The action's admin route threw an uncaught exception and hit the Worker's top-level catch-all, which appends a `router_error` audit event and returns `{ "error": "internal_error", "requestId": string }` at `500`. This is commonly a transient D1 cold-start or a read race during setup, but it can also mask a real defect. ([REQ-ADM-019](../../sdd/spec/setup-admin.md#req-adm-019-console-error-affordances))

**Fix:** Retry the action after a few seconds. If it persists, look up the `router_error` audit entry by the `requestId` shown in the toast (or in the Worker runtime logs) to find the underlying exception, and check D1 availability if the action touches profile or mesh state. <!-- @impl: packages/router-worker/src/admin-ui-client.ts::ADMIN_UI_CLIENT_SCRIPT --> <!-- @impl: packages/router-worker/src/router.ts::createRouter -->

## Setup step fails after a Cloudflare permission or API error

**Symptom:** A setup or console action (Enable Access, Connect domain in Settings) shows "The router hit a temporary error", and the `router_error` audit entry reads `Cloudflare Access API failed: 403` or `Cloudflare API failed: 400`.

**Cause:** The Worker's `CLOUDFLARE_API_TOKEN_RUNTIME` reached Cloudflare but the call was rejected. A `403` means the token lacks a permission the step needs; the private operations README in https://github.com/nikolanovoselec/codeflare-inference-mesh-private maintains the current token-scope matrix. A `400` means Cloudflare rejected the request payload. ([REQ-GWY-006](../../sdd/spec/gateway.md#req-gwy-006-cloudflare-api-error-surfacing)) ([REQ-ADM-012](../../sdd/spec/setup-admin.md#req-adm-012-domain-and-access-provisioning))

**Fix:** For a `403`, add the missing permission to the runtime token in the Cloudflare dashboard (editing a token's permissions keeps its value, so no redeploy is needed), then retry. For a `400`, read the Cloudflare error code and message that the `router_error` audit entry now includes to find the rejected field. <!-- @impl: packages/router-worker/src/cloudflare-api.ts::formatCloudflareApiErrors --> <!-- @impl: packages/router-worker/src/router.ts::createRouter -->

## AI Gateway sync fails with an actionable message

**Symptom:** The Routing view's "Connect AI Gateway" / re-sync action shows "The AI Gateway sync could not be completed. Confirm the gateway exists and the router Cloudflare token has AI Gateway access, then re-sync." at `424` instead of a generic temporary-error toast.

**Cause:** Gateway sync catches Cloudflare rejections from `syncCustomProvider` (needs `AI Gateway: Edit`, a missing gateway, or a route conflict) locally rather than letting them fall through to the Worker's top-level catch-all; it records a `gateway_sync_failed` audit event with the raw cause and returns `424` with the actionable copy above instead of the generic `internal_error`/`500`. ([REQ-ADM-019](../../sdd/spec/setup-admin.md#req-adm-019-console-error-affordances))

**Fix:** Confirm the AI Gateway named in Routing settings still exists, and add `AI Gateway: Edit` to the runtime Cloudflare token if missing, then re-sync. For the exact Cloudflare rejection, look up the `gateway_sync_failed` audit entry's `reason` field by request ID. <!-- @impl: packages/router-worker/src/handlers/gateway.ts::syncGatewayForActor -->

## Clients get "Model execution failed" from the dynamic route while the playground works

**Symptom:** An external OpenAI-compatible client (for example an agent SDK) calling the AI Gateway dynamic route `dynamic/<route>` fails with `400`/`500`/`503` and body `{"state":"Failed","error":"Model execution failed (Error)"}` or Cloudflare code `7003`, while the console playground or a direct custom-provider call against the same gateway and model succeeds. Gateway logs show the failed call at `request_type=run`, `path=/run`.

**Cause:** Several distinct issues collapse to this generic Gateway error. If Gateway logs show no provider step or `provider=unknown`, the caller token likely lacks `AI Gateway: Run`. If logs show `provider=custom-codeflare-inference-mesh` and `model=dynamic/codeflare-mesh`, the dynamic-route model name reached the custom provider; the Worker must normalize that prefix to `codeflare-mesh` before profile selection, otherwise MeshLLM routing can fail before it reaches a node. For direct llama.cpp profiles, Gateway's REST dynamic-route path often does not forward user metadata to the custom provider, so the Worker must also include the provider-scoped fallback session for no-forwarded-metadata calls. ([REQ-GWY-003](../../sdd/spec/gateway.md#req-gwy-003-dynamic-route-automation), [REQ-SEC-012](../../sdd/spec/security.md), [REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity))

**Fix:** First confirm the client's Cloudflare token includes `AI Gateway: Run` and is used with `cf-aig-gateway-id`. Then ensure the Worker version includes both dynamic-model normalization (`dynamic/codeflare-mesh` → `codeflare-mesh`) and the direct llama.cpp provider-scoped fallback. If the client can send identity fields, prefer OpenAI `user: "user:<id>|session:<id>"` or body `metadata: { "user": "<id>", "session": "<optional-session>" }`; otherwise the fallback keeps direct routes usable with shared provider-level affinity. Confirm with a chat completion for `dynamic/codeflare-mesh` and inspect Gateway logs for `status_code=200`.

## Requests return 429 rate_limited

**Symptom:** A public endpoint returns `429` with body `{ "error": "rate_limited", "requestId": string }` and a `Retry-After` header.

**Cause:** The request exceeded its rate-limit bucket for the current Cloudflare location. Buckets are per route class: credentialed `/v1` inference (the AI Gateway, keyed by provider token) has a high ceiling, while token-less `/v1` and other public routes are keyed by client IP with low limits, and node heartbeat, enrollment, and admin authentication have their own limits. A scheduler miss is never a rate limit: when no eligible node is ready the router returns `503 no_healthy_node`, not `429`. ([REQ-SEC-011](../../sdd/spec/security.md#req-sec-011-public-endpoint-rate-limiting))

**Fix:** Wait the `Retry-After` interval and retry. If legitimate traffic is being limited, raise the affected bucket's `limit` in `wrangler.toml` (values are per Cloudflare location per 60s) and redeploy. Confirm production inference flows through the AI Gateway so it uses the high provider-token bucket rather than the low anonymous one. <!-- @impl: packages/router-worker/src/rate-limit.ts::isRateLimited -->

## Agent update checksum mismatch

**Symptom:** An agent self-update is rejected before it is applied.

**Cause:** Either the downloaded archive fails its `checksums.txt` check before extraction, or the binary bytes written to staging do not match the digest computed from the extracted binary.

**Fix:** Check the node’s reported `metrics.lastError` when no runtime error takes precedence. `checksum mismatch for <archive>` identifies archive verification; check the platform archive against `checksums.txt` from the same release tag. `stage update: checksum mismatch` identifies the write to staging. Either failure leaves the running version in place. The agent retries on a heartbeat after one hour for the same desired version, or sooner if the desired version changes. ([REQ-NODE-005](../../sdd/spec/node-agent.md#req-node-005-agent-update-staging), [REQ-NODE-009](../../sdd/spec/node-agent.md))

## Source anchors and specification backlinks

| Surface | Specification | Source |
|---|---|---|
| Scheduler miss responses | [state-scheduling.md](../../sdd/spec/state-scheduling.md) | `packages/router-worker/src/scheduler.ts::SCHEDULER_ANCHORS`, `packages/router-worker/src/router.ts::ROUTER_ANCHORS` <!-- @impl: packages/router-worker/src/scheduler.ts::SCHEDULER_ANCHORS --> <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> |
| Forwarding failure responses | [observability.md](../../sdd/spec/observability.md) | `packages/router-worker/src/inference.ts::runInference` <!-- @impl: packages/router-worker/src/inference.ts::runInference --> |
| Update checksum staging | [node-agent.md](../../sdd/spec/node-agent.md) | `packages/node-agent/internal/agent/update.go::StageUpdate` <!-- @impl: packages/node-agent/internal/agent/update.go::StageUpdate --> |
| MeshLLM install failures | [node-agent.md](../../sdd/spec/node-agent.md) | `packages/node-agent/internal/agent/meshllm_install.go::EnsureMeshLLM` <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::EnsureMeshLLM --> |
| Mesh state and rotation | [security.md](../../sdd/spec/security.md) | `packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS` <!-- @impl: packages/router-worker/src/mesh-state.ts::MESH_STATE_ANCHORS --> |
| Runtime readiness states | [runtime-profiles.md](../../sdd/spec/runtime-profiles.md) | `packages/node-agent/internal/agent/meshllm_status.go::MapMeshLLMState` <!-- @impl: packages/node-agent/internal/agent/meshllm_status.go::MapMeshLLMState --> |
