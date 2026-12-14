# Node Agent

This domain covers the local cross-platform service that registers nodes, proxies inference, exposes a localhost UI, installs and supervises the MeshLLM runtime, and participates in release updates.

---

### REQ-NODE-001: Cross-platform service

**Intent:** Each private machine should run one installable service that works on Windows, macOS, and Linux without requiring public inbound networking.

**Applies To:** Node Operator

**Acceptance Criteria:**

1. The node agent builds as one Go binary per supported OS and architecture. <!-- @impl: packages/node-agent/internal/agent/config.go::ConfigAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE001ServiceSkeletonAndListenerPolicy) -->
2. The agent can install and start itself as a Windows service, Linux systemd unit, or macOS LaunchDaemon. <!-- @impl: packages/node-agent/internal/agent/config.go::ConfigAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE001ServiceSkeletonAndListenerPolicy) -->
3. The local UI binds to `127.0.0.1` on the configured UI port. <!-- @impl: packages/node-agent/internal/agent/config.go::ConfigAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE001ServiceSkeletonAndListenerPolicy) -->
4. The Mesh-facing inference listener prefers the detected Mesh IP and falls back to `0.0.0.0` only with strict upstream-token enforcement. <!-- @impl: packages/node-agent/internal/agent/config.go::ConfigAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE001ServiceSkeletonAndListenerPolicy) -->
5. The service marks itself draining before intentional shutdown or update restart. <!-- @impl: packages/node-agent/internal/agent/config.go::ConfigAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE001ServiceSkeletonAndListenerPolicy) -->
6. The agent resolves its config path from the `INFERENCE_MESH_CONFIG` override when set, so the installed service and the install step agree on one config path independent of the invoking user's home directory. <!-- @impl: packages/node-agent/internal/agent/config.go::ConfigPath --> <!-- @test: packages/node-agent/internal/agent/agent_security_test.go (TestConfigPathHonorsExplicitConfigEnv) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries), [CON-SEC-001](constraints.md#con-sec-001-separate-credential-classes)

**Priority:** P0

**Dependencies:** None.

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-002: Node claim and heartbeat

**Intent:** A newly installed node must exchange a short-lived setup token for durable node credentials, then keep the router informed about reachability and runtime readiness through authenticated heartbeats.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The agent claims a setup token once and receives permanent node, upstream, and profile configuration. <!-- @impl: packages/node-agent/internal/agent/client.go::ClientAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE002ClaimStoresCredentialsAndHeartbeatPayload) -->
2. A claimed node stores credentials in the platform-specific service data directory. <!-- @impl: packages/node-agent/internal/agent/client.go::ClientAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE002ClaimStoresCredentialsAndHeartbeatPayload) -->
3. Heartbeats include node identity, detected Mesh IP, listener port, runtime status, ready profiles, metrics, and agent version. <!-- @impl: packages/node-agent/internal/agent/client.go::ClientAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE002ClaimStoresCredentialsAndHeartbeatPayload) -->
4. Valid, authorized heartbeats with allowed targets persist reports and renew leases. [Obsolete or deactivated Strata reports](setup-admin.md#req-adm-030-node-deactivation-and-activation) are skipped; leases cannot regress and only exact nonce matches retire. Write-time expiry of the exact legacy credential leaves report, lease, and acknowledgement unchanged. llama.cpp Auto parallel (`-1`) is accepted. <!-- @impl: packages/router-worker/src/handlers/node-protocol.ts::validateHeartbeat --> <!-- @impl: packages/router-worker/src/handlers/node-protocol.ts::handleNodeHeartbeat --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-NODE-002 rejects malformed heartbeat payloads before persisting node telemetry) --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-NODE-002 accepts the llama.cpp Auto parallel sentinel in heartbeat metrics) --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE002ClaimStoresCredentialsAndHeartbeatPayload) --> <!-- @impl: packages/router-worker/src/store.ts::updateNodeHeartbeat --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-NODE-002 REQ-ADM-032 a legacy credential cannot change the heartbeat report or acknowledge reload once %s) --> <!-- @test: packages/router-worker/src/store.test.ts (REQ-ADM-030 REQ-SCH-006 REQ-ADM-032: D1 preserves a fresh Strata report when a stale heartbeat with a %s nonce commits last) -->
5. A failing heartbeat is never silent: the failure is logged to the agent's stderr on every state change (failure, different failure, recovery) and carried in the local dashboard status until a heartbeat succeeds. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/service_loop.go::recordHeartbeatError --> <!-- @impl: packages/node-agent/internal/agent/dashboard.go::DashboardStatus --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE002HeartbeatFailuresSurfaceAndClear) -->
6. The heartbeat loop starts before initial runtime provisioning, which runs in the background and lands its manager through the current-manager accessor — a hanging binary download or runtime launch can never block the node's first check-in. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::launchInitialRuntime --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE002StartupHeartbeatsDoNotWaitOnRuntimeStart) -->
7. The host GPU telemetry probe inside a heartbeat tick runs under its own deadline — a stalled `system_profiler` (minutes-long under macOS Metal churn during a model switch) can never freeze the heartbeat loop and read as a phantom Offline. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::defaultGpuProbeTimeout --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE002HeartbeatTelemetryProbeIsBounded) -->

**Notes:** Before returning heartbeat directives, the Worker rechecks enrollment and credential validity separately from the report write. If this check fails, the Worker withholds directives without undoing a committed write. See [REQ-SEC-006](security.md#req-sec-006-mesh-token-lifecycle) for bootstrap authorization.

**Constraints:** [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth), [CON-SEC-002](constraints.md#con-sec-002-no-plaintext-durable-secrets)

**Priority:** P0

**Dependencies:** [REQ-ADM-003](setup-admin.md#req-adm-003-setup-token-lifecycle)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-007: Heartbeat mesh-state reporting

**Intent:** Heartbeats are the only channel between a node and the router, so they must carry the node's mesh identity and mesh metrics idempotently and bring back the router's profile, version, and mesh directives.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. Once captured, the node's mesh id and its own mesh join token are resent in every heartbeat request, so token delivery is idempotent. <!-- @impl: packages/node-agent/internal/agent/client.go::HeartbeatFromConfig --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE007HeartbeatResendsMeshIdentityEveryTick) -->
2. Heartbeat metrics report mesh id, mesh role, peer count, ready model ids from the node's own MeshLLM `/v1/models`, split state, stage count, API and console readiness, and MeshLLM version. <!-- @impl: packages/node-agent/internal/agent/meshllm_status.go::ParseMeshLLMStatus --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE007HeartbeatMetricsCarryMeshState) -->
3. The node reports mesh role `coordinator` exactly when it owns stage 0 of its mesh. <!-- @impl: packages/node-agent/internal/agent/meshllm_status.go::ParseMeshLLMStatus --> <!-- @test: packages/node-agent/internal/agent/meshllm_status_test.go (TestREQRUN007DerivesCoordinatorFromStageZeroOwnership) -->
4. Claim and heartbeat responses may include desired profiles, the desired agent version, and mesh bootstrap. Claim bootstrap is limited to `create` or `wait`; only a node-token-authenticated heartbeat may receive `join` with mesh ID and peer invite tokens. <!-- @impl: packages/node-agent/internal/agent/client.go::ClientAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE007ResponsesCarryMeshBootstrapAndDesiredVersion) --> <!-- @impl: packages/router-worker/src/handlers/node-protocol.ts::handleNodeClaim --> <!-- @test: packages/router-worker/src/router-meshes.test.ts (REQ-SEC-006 setup-token claim withholds peer invites while node-token heartbeat delivers them) -->

**Constraints:** [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth), [CON-SEC-002](constraints.md#con-sec-002-no-plaintext-durable-secrets)

**Priority:** P0

**Dependencies:** [REQ-NODE-002](#req-node-002-node-claim-and-heartbeat)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-008: Mesh IP detection

**Intent:** Mesh transport and invite tokens embed the node's WARP overlay address, so the agent must reliably detect the Cloudflare WARP adapter and its IP across platforms, persist it before first claim, and refuse to claim when it cannot.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The agent detects the WARP overlay IPv4 by matching the Cloudflare WARP adapter by name and by the WARP CGNAT range `100.96.0.0/12`, so detection works on Linux, Windows, and macOS `utun` adapters. <!-- @impl: packages/node-agent/internal/agent/config.go::DetectWARPMeshIP --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE008DetectsWARPAdapterAndIP) -->
2. A WARP-range address is preferred over coexisting LAN addresses. <!-- @impl: packages/node-agent/internal/agent/config.go::DetectMeshIP --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE008DetectsWARPAdapterAndIP) -->
3. A host without a WARP adapter falls back to a single unambiguous private IPv4. <!-- @impl: packages/node-agent/internal/agent/config.go::DetectMeshIP --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE008DetectsWARPAdapterAndIP) -->
4. Detection fails closed when the chosen candidate tier is ambiguous. <!-- @impl: packages/node-agent/internal/agent/config.go::DetectMeshIP --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE008DetectsUnambiguousMeshIP) -->
5. Before first claim, the agent persists an unambiguous detected Mesh IP into config. <!-- @impl: packages/node-agent/internal/agent/config.go::ApplyDetectedMeshIP --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE008AppliesDetectedMeshIPBeforeClaim) -->
6. The agent fails with a clear, actionable error before claim when the Mesh IP is unresolved. <!-- @impl: packages/node-agent/internal/agent/config.go::RequireMeshIP --> <!-- @test: packages/node-agent/internal/agent/agent_security_test.go (TestRequireMeshIPFailsClosedWhenUnresolved) -->

**Constraints:** [CON-STATE-001](constraints.md#con-state-001-d1-is-durable-truth), [CON-SEC-002](constraints.md#con-sec-002-no-plaintext-durable-secrets)

**Priority:** P0

**Dependencies:** [REQ-NODE-001](#req-node-001-cross-platform-service)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-003: Upstream proxy

**Intent:** The node agent must protect the local managed-runtime API from arbitrary Mesh callers while preserving OpenAI-compatible request and stream behavior for the router.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. Mesh-facing inference requests are rejected without the configured upstream bearer token. <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE003UpstreamProxyEnforcesBearerAndStreams) -->
2. Valid requests are forwarded to the local managed-runtime API on the configured localhost API port. <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyHandler --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE003UpstreamProxyEnforcesBearerAndStreams) -->
3. Streaming runtime responses are streamed back to the Worker without full buffering. <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE003UpstreamProxyEnforcesBearerAndStreams) -->
4. Runtime failures return an OpenAI-style error envelope and preserve an appropriate HTTP status. <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE003UpstreamProxyEnforcesBearerAndStreams) -->
5. The proxy does not expose node credentials, setup tokens, or admin tokens to the local runtime. <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE003UpstreamProxyEnforcesBearerAndStreams) -->

6. The private proxy admits batches only for an authenticated, current native Strata assignment with both proxy and runtime idle. Stale batches cannot forward. Competing traffic is excluded until drain, confirmed replacement, or lease expiry, including after readiness loss. <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyHandler --> <!-- @impl: packages/node-agent/internal/agent/proxy_batch.go::serveProxyBatch --> <!-- @test: packages/node-agent/internal/agent/proxy_batch_test.go (TestREQAPI009ProxyReservesLiveIdleNode) --> <!-- @test: packages/node-agent/internal/agent/proxy_batch_test.go (TestREQAPI009ProxyBatchLeaseExpiresAndRequiresBearer) --> <!-- @test: packages/node-agent/internal/agent/proxy_batch_test.go (TestREQAPI009ProxyRejectsStaleOrUnverifiedBatch) --> <!-- @test: packages/node-agent/internal/agent/strata_manager_test.go (TestREQAPI009StrataProxyVerifiesLiveAssignmentAndIdle) -->
7. Reserved diagnostic writes remain lease-bounded through HTTP finalization. Ordinary streaming does not inherit that deadline. <!-- @impl: packages/node-agent/internal/agent/proxy.go::ProxyHandler --> <!-- @test: packages/node-agent/internal/agent/proxy_batch_test.go (TestREQAPI009ProxyBoundsReservedResponseWrites) -->

**Constraints:** [CON-SEC-001](constraints.md#con-sec-001-separate-credential-classes), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P0

**Dependencies:** [REQ-NODE-002](#req-node-002-node-claim-and-heartbeat)

**Verification:** Automated: [Upstream proxy](../../packages/node-agent/internal/agent/agent_node_test.go), [live batch admission](../../packages/node-agent/internal/agent/proxy_batch_test.go)

**Status:** Implemented

---

### REQ-NODE-004: Local dashboard

**Intent:** Node operators need a localhost dashboard that shows whether the node is registered, reachable through Mesh, participating in its MeshLLM mesh, and ready for inference.

**Applies To:** Node Operator

**Acceptance Criteria:**

1. The dashboard reports node ID, display name, OS, architecture, agent version, and uptime. <!-- @impl: packages/node-agent/internal/agent/dashboard.go::DashboardAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE004DashboardRuntimeControlsUseController) -->
2. The dashboard reports router URL, claim status, heartbeat age, heartbeat latency, and last heartbeat error. <!-- @impl: packages/node-agent/internal/agent/dashboard.go::DashboardAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE004DashboardRuntimeControlsUseController) -->
3. The dashboard reports WARP status, Mesh IP, listening address, listening port, and firewall warning state when detectable. <!-- @impl: packages/node-agent/internal/agent/dashboard.go::DashboardAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE004DashboardRuntimeControlsUseController) -->
4. The dashboard runtime panel reports installed MeshLLM version, process run state, mesh id, peer count, and ready models. <!-- @impl: packages/node-agent/internal/agent/dashboard.go::DashboardAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE004DashboardReportsMeshLLMRuntimePanel) -->
5. The dashboard runtime panel reports split state, stage count, API and console ports, the last runtime error, and tokens per second when MeshLLM exposes it. <!-- @impl: packages/node-agent/internal/agent/dashboard.go::DashboardAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE004DashboardReportsMeshLLMRuntimePanel) -->
6. Dashboard controls can start, stop, and restart the managed MeshLLM process through the agent's runtime controller interface only after the node has a claimed profile. <!-- @impl: packages/node-agent/internal/agent/dashboard.go::DashboardAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE004DashboardRuntimeControlsUseController) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries), [CON-CI-001](constraints.md#con-ci-001-ci-is-the-verification-surface)

**Priority:** P1

**Dependencies:** [REQ-NODE-002](#req-node-002-node-claim-and-heartbeat), [REQ-RUN-003](runtime-profiles.md#req-run-003-managed-meshllm-runtime)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-005: Agent update staging

**Intent:** The node agent must converge to the router's desired version automatically, and only a checksum-verified, staged binary may ever replace the running service.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. A heartbeat-delivered desired agent version that differs from the running version, newer or older, triggers the update flow. <!-- @impl: packages/node-agent/internal/agent/selfupdate.go::SelfUpdateAnchors --> <!-- @test: packages/node-agent/internal/agent/selfupdate_test.go (TestREQNODE005DesiredVersionMismatchTriggersUpdate) -->
2. The agent downloads the matching `inference-mesh-agent-<os>-<arch>` archive (`.tar.gz` or Windows `.zip`) and `checksums.txt` from the release tagged with the desired version. <!-- @impl: packages/node-agent/internal/agent/selfupdate.go::attempt --> <!-- @test: packages/node-agent/internal/agent/selfupdate_test.go (TestREQNODE005DownloadsArtifactAndChecksumsFromReleaseTag) -->
3. The archive must match its `checksums.txt` SHA-256 before extraction. The agent checks the binary bytes against a separately computed digest as it writes them to the protected staging directory. <!-- @impl: packages/node-agent/internal/agent/selfupdate.go::attempt --> <!-- @test: packages/node-agent/internal/agent/selfupdate_test.go (TestREQNODE005DownloadsArtifactAndChecksumsFromReleaseTag) --> <!-- @impl: packages/node-agent/internal/agent/update.go::StageUpdate --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE005StagesSelfUpdateOnlyWhenChecksumMatches) -->
4. An archive or staging checksum mismatch leaves the update unready. <!-- @impl: packages/node-agent/internal/agent/selfupdate.go::attempt --> <!-- @test: packages/node-agent/internal/agent/selfupdate_test.go (TestREQNODE009FailureReportsLastErrorAndKeepsCurrentVersion) --> <!-- @impl: packages/node-agent/internal/agent/update.go::StageUpdate --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE005StagesSelfUpdateOnlyWhenChecksumMatches) -->

**Constraints:** [CON-REL-001](constraints.md#con-rel-001-release-artifacts-are-verifiable), [CON-SEC-002](constraints.md#con-sec-002-no-plaintext-durable-secrets)

**Priority:** P2

**Dependencies:** [REQ-NODE-002](#req-node-002-node-claim-and-heartbeat), [REQ-REL-003](release-ci.md#req-rel-003-node-agent-release-artifacts)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-009: Update application and retry

**Intent:** Applying a staged update must never leave a node dead: the binary swap is atomic, the service manager guarantees restart, and failures report and back off instead of looping.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. A staged update is applied by atomically swapping the service binary, after which the agent exits so the service manager restarts it. <!-- @impl: packages/node-agent/internal/agent/selfupdate.go::SelfUpdateAnchors --> <!-- @test: packages/node-agent/internal/agent/selfupdate_test.go (TestREQNODE009AppliesUpdateByAtomicSwapThenExits) -->
2. Service definitions installed by the agent guarantee automatic restart after an update exit on every supported platform. <!-- @impl: packages/node-agent/internal/agent/service.go::ServiceAnchors --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE009ServiceDefinitionsGuaranteeAutoRestart) -->
3. An update failure leaves the current version running. The agent records the failure and reports it as the node’s last error when no runtime error takes precedence. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::maybeSelfUpdate --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::foldUpdateError --> <!-- @test: packages/node-agent/internal/agent/selfupdate_test.go (TestREQNODE009FailureReportsLastErrorAndKeepsCurrentVersion) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE005HeartbeatDesiredVersionDrivesSelfUpdate) -->
4. After a failed update, the agent retries only when the desired version changes or after one hour. <!-- @impl: packages/node-agent/internal/agent/selfupdate.go::SelfUpdateAnchors --> <!-- @test: packages/node-agent/internal/agent/selfupdate_test.go (TestREQNODE009RetriesOnlyOnVersionChangeOrAfterOneHour) -->

**Constraints:** [CON-REL-001](constraints.md#con-rel-001-release-artifacts-are-verifiable), [CON-SEC-002](constraints.md#con-sec-002-no-plaintext-durable-secrets)

**Priority:** P2

**Dependencies:** [REQ-NODE-005](#req-node-005-agent-update-staging)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-006: MeshLLM binary install and update

**Intent:** The agent provisions the selected MeshLLM release with verified artifacts when using managed installation. Supported host binary selection remains available.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The agent embeds a pinned MeshLLM release version and a per-platform, per-flavor artifact and SHA-256 checksum map at build time. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::MeshLLMInstallAnchors --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE006PinnedVersionAndChecksumMapEmbedded) -->
2. On an `nvidia-smi` host MeshLLM flavor resolves to the CUDA build matching the host's CUDA runtime major (`cuda-13` on Linux with CUDA 13 libraries, else `cuda-12`), the Metal asset on darwin/arm64, and `cpu` otherwise, unless a flavor override is set. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::MeshLLMInstallAnchors --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE006FlavorDetectionAndConfigOverride) -->
3. When no acceptable binary is present, the agent downloads the selected release artifact and installs it by atomic rename under the agent data directory's `bin/`. It verifies SHA-256 using the embedded digest for the pinned upstream artifact and the selected repository's checksum otherwise. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::ProvisionMeshLLM --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE006DownloadVerifyAtomicInstall) -->
4. For the upstream source, a host `mesh-llm` binary on PATH must match the selected release. An explicit configuration opt-out accepts unpinned host binaries. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::ProvisionMeshLLM --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE006PathBinaryAcceptedOnlyOnPinMatch) --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE014MeshLLMForkRequiresExplicitHostOverride) -->
5. A failed download, checksum mismatch, or rejected binary reports dependency-missing status, keeping the node up but never eligible. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::MeshLLMInstallAnchors --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE006InstallFailureReportsDependencyMissing) -->
6. The agent supervises the MeshLLM process directly and never installs MeshLLM's upstream service units. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::MeshLLMInstallAnchors --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE006NeverInstallsUpstreamServiceUnits) -->
7. The initial requests for managed MeshLLM binaries and checksums target GitHub release URLs for the selected repository and release. GitHub may redirect asset downloads. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::ProvisionMeshLLM --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE006DownloadsOnlyPinnedReleaseURLs) --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE014ManagedMeshLLMSameTagSwitchAndReset) -->

**Constraints:** [CON-REL-001](constraints.md#con-rel-001-release-artifacts-are-verifiable), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P0

**Dependencies:** [REQ-NODE-001](#req-node-001-cross-platform-service)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-010: Inbound mesh firewall provisioning

**Intent:** A node behind a default-deny host firewall must still accept both the router's inbound mesh requests (the TCP reverse-proxy data plane) and peer nodes' iroh mesh transport (the UDP `--bind-port`), so the agent provisions those inbound rules itself rather than leaving an operator to debug a silent handshake timeout or a split mesh that forms peers yet never serves.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. On Linux the agent adds a ufw rule allowing inbound on the given protocol and mesh port scoped to the WARP interface, acting only when ufw is present. <!-- @impl: packages/node-agent/internal/agent/firewall.go::EnsureInboundRule --> <!-- @test: packages/node-agent/internal/agent/firewall_test.go (TestREQNODE010EnsureInboundRule) -->
2. On Windows the agent creates the inbound allow rule only when an identically named rule is absent, so repeated starts do not duplicate it, and the TCP and UDP rules carry distinct names so neither idempotency probe hides the other. <!-- @impl: packages/node-agent/internal/agent/firewall.go::EnsureInboundRule --> <!-- @test: packages/node-agent/internal/agent/firewall_test.go (TestREQNODE010EnsureInboundRule) -->
3. Provisioning runs best-effort after WARP detection at startup and never fails startup: a missing tool, an unknown WARP interface, an invalid protocol, or a macOS host is logged or a no-op rather than fatal. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/main.go::runService --> <!-- @impl: packages/node-agent/internal/agent/firewall.go::EnsureInboundRule --> <!-- @test: packages/node-agent/internal/agent/firewall_test.go (TestREQNODE010EnsureInboundRule) -->
4. The agent opens the active profile's mesh-peer UDP bind port on the WARP interface at startup and profile switch. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::provisionMeshPeerFirewall --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/main.go::runService --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE010ProfileRestartProvisionsMeshPeerFirewall) -->

**Constraints:** [CON-NET-001](constraints.md#con-net-001-mesh-destination-validation), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-NODE-001](#req-node-001-cross-platform-service), [REQ-NODE-008](#req-node-008-mesh-ip-detection)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-011: Deactivated nodes run no model

**Intent:** An operator can deactivate a node to keep it enrolled in the fleet without running a model on it. A deactivated node keeps heartbeating and self-updating but never starts its selected managed runtime, so it holds its place in the mesh while consuming no GPU; re-activation resumes normal launch.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. When the router's heartbeat response marks the node deactivated, the agent tears down the running managed runtime and does not relaunch it while the taint holds. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE011DeactivatedNodeStopsRuntimeAndReactivationRelaunches) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027StrataRestartDoesNotLaunchAfterDeactivation) -->
2. A deactivated node keeps heartbeating and applying router-driven self-updates; launch of its selected managed runtime is suppressed. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE011DeactivatedNodeStopsRuntimeAndReactivationRelaunches) -->
3. Clearing the taint relaunches the selected profile even when the desired profile set is unchanged. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE011DeactivatedNodeStopsRuntimeAndReactivationRelaunches) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-NODE-002](#req-node-002-node-claim-and-heartbeat)

**Verification:** Automated: [Node protocol](../../packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go), [Strata lifecycle](../../packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go), [Strata process supervision](../../packages/node-agent/internal/agent/strata_manager_test.go)

**Status:** Implemented

---

### REQ-NODE-012: On-demand runtime reload

**Intent:** An operator can request a restart of a node's selected managed runtime through its existing heartbeat, without SSH. The one-shot directive retires on acknowledgement; a repeated nonce does not schedule another restart.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The agent schedules a restart for a new `reloadNonce` when an eligible runtime can accept it. If the restart slot is busy, the request remains pending. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE012ForceReloadRestartsOncePerNonce) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQNODE012REQNODE013HeartbeatDefersRestoredLegacyRestartDuringStrataDrain) -->
2. A repeated (already-accepted) nonce does not restart the runtime again. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE012ForceReloadRestartsOncePerNonce) -->
3. The node echoes the accepted nonce back on its next heartbeat so the router can retire the directive. Acknowledgement does not prove a relaunch or readiness; a change to the Strata assignment may supersede an accepted restart. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::collect --> <!-- @impl: packages/node-agent/internal/agent/client.go::HeartbeatFromConfig --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE012ForceReloadRestartsOncePerNonce) --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::startHeartbeatRestart --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQNODE012REQNODE013HeartbeatDefersRestoredLegacyRestartDuringStrataDrain) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQRUN027HeartbeatStrataRestartRejectsReinstatedAssignment) -->
4. Force Reload restarts from the current selected profile config, not the manager's stale previous render input, so changed launch arguments such as `--max-vram` take effect on the forced relaunch. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::finishProfileRestart --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE012ForceReloadRestartsOncePerNonce) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-NODE-002](#req-node-002-node-claim-and-heartbeat), [REQ-RUN-010](runtime-profiles.md#req-run-010-meshllm-process-lifecycle)

**Verification:** Automated: [Node reload protocol](../../packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go), [Strata restart lifecycle](../../packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go)

**Status:** Implemented

---

### REQ-NODE-013: Runtime binary bootstrap

**Intent:** A one-line node registration should install only the agent; the running agent then bootstraps and manages the operator-selected MeshLLM and llama.cpp runtime binaries from upstream releases without bundling either runtime into the agent artifact.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. Claim and heartbeat responses may carry `desiredRuntimeVersions`, and the agent persists non-empty MeshLLM, llama.cpp, vLLM, and Strata selections in its config so the next runtime restart uses them. <!-- @impl: packages/node-agent/internal/agent/client.go::ApplyDesiredRuntimeVersions --> <!-- @impl: packages/node-agent/internal/agent/client.go::mergeRuntimeVersions --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE013AppliesDesiredRuntimeVersions) --> <!-- @test: packages/node-agent/internal/agent/vllm_telemetry_test.go (TestREQNODE017MergeRuntimeVersionsAdoptsDesiredVllm) --> <!-- @test: packages/router-worker/src/router-strata-versions.test.ts (REQ-NODE-013 distributes the selected signed Strata tag on claim and heartbeat) -->
2. A managed MeshLLM installation downloads the selected per-platform archive into the agent data directory when needed, verifies SHA-256 (embedded for the pinned upstream artifact, selected-repository sidecar otherwise), and extracts `mesh-llm`. The agent does not bundle an unverified runtime. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::ProvisionMeshLLM --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQRUN014SelectedMeshLLMVersionDownloadsChecksumSidecar) --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE014ManagedMeshLLMSameTagSwitchAndReset) -->
3. llama.cpp startup honors `llamaCppBinaryPath` when set, otherwise prefers a host `llama-server` before installing a verified managed release asset. <!-- @impl: packages/node-agent/internal/agent/config.go::Config --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::llamaCppBinaryPath --> <!-- @impl: packages/node-agent/internal/agent/llamacpp_install.go::ProvisionLlamaCpp --> <!-- @impl: packages/node-agent/internal/agent/llamacpp_manager.go::llamaCppRuntimeEnv --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE013LlamaCppBinaryPathUsesHostInstalledOverride) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013EnsureLlamaCppDiscoversHostInstalledBinary) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013EnsureLlamaCppPrefersUsableHostGpuBinaryOverManagedFallback) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013LlamaCppAssetPrefersGpuBackendWhenAvailable) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013EnsureLlamaCppDoesNotReuseGenericBinaryForGpuBackend) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013EnsureLlamaCppInstallsManagedBinary) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_manager_test.go (TestREQNODE013LlamaCppLaunchEnvIncludesRuntimeLibraryPath) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013LlamaCppVersionQueryUsesRuntimeLibraryPath) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013LlamaCppRejectsUnsafeTarArchiveEntry) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013LlamaCppRejectsUnsafeZipArchiveEntry) -->
4. Checksum mismatch or missing compatible assets leave the node running but ineligible with `dependency-missing`, preserving the current fail-closed scheduling behavior and surfacing the install error in heartbeat metrics. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_metrics.go::runtimeMetrics --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE013EnsureLlamaCppRejectsChecksumMismatch) -->

5. Direct llama.cpp model downloads stay beneath the agent data directory, replacing any inherited cache location so disk accounting and cleanup can cover them. <!-- @impl: packages/node-agent/internal/agent/llamacpp_manager.go::llamaCppRuntimeEnvFor --> <!-- @impl: packages/node-agent/internal/agent/llamacpp_manager.go::upsertSingleEnv --> <!-- @test: packages/node-agent/internal/agent/llamacpp_manager_test.go (TestREQNODE013LlamaCppLaunchEnvPinsHuggingFaceCacheToDataDir) --> <!-- @test: packages/node-agent/internal/agent/llamacpp_manager_test.go (TestREQNODE013LlamaCppLaunchEnvLeavesHuggingFaceCacheUnsetWithoutDataDir) -->

6. A desired version or MeshLLM repository change stays pending until an applicable restart accepts it, even without a model change. If another Stop prevents that restart from applying the change, the agent retries it. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::handleResponse --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::startHeartbeatRestart --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE013RuntimeVersionChangeRestartsSelectedProfile) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQNODE012REQNODE013HeartbeatDefersRestoredLegacyRestartDuringStrataDrain) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE013REQNODE014HeartbeatRestartsForApplicableLegacySelection) --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/profile_restart.go::finishProfileRestart --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE013HeartbeatRetriesLegacyVersionAfterBusyStop) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE013HeartbeatRetriesVersionSwitchAfterBusyStop) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_version_test.go (TestREQNODE013StrataVersionOnlyHeartbeatDrainsAndRollsSelectedRuntime) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_version_test.go (TestREQNODE013StrataHeartbeatPersistsSelectionWithoutRollingOtherRuntimes) -->

7. Heartbeats report an installed MeshLLM or llama.cpp version only when runtime or installer evidence establishes it. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_metrics.go::runtimeMetrics --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_metrics.go::applyMeshStatusMetrics --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE013HeartbeatUsesProvisionedLegacyVersion) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQNODE013HeartbeatOmitsUnknownLegacyVersionUntilLaunch) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go (TestREQNODE012REQNODE013HeartbeatDefersRestoredLegacyRestartDuringStrataDrain) -->

**Constraints:** [CON-REL-001](constraints.md#con-rel-001-release-artifacts-are-verifiable), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-NODE-002](#req-node-002-node-claim-and-heartbeat), [REQ-RUN-003](runtime-profiles.md#req-run-003-managed-meshllm-runtime), [REQ-RUN-011](runtime-profiles.md#req-run-011-custom-model-onboarding)

**Verification:** Automated: [Agent runtime versions](../../packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go), [Deferred restart](../../packages/node-agent/cmd/inference-mesh-agent/strata_runtime_test.go), [Runtime installation](../../packages/node-agent/internal/agent/llamacpp_install_test.go)

**Status:** Implemented

---


### REQ-NODE-014: Configurable runtime release source

**Intent:** The fleet must be able to consume mesh-llm binaries from an alternative GitHub repository — e.g. the overlay-hardened Codeflare fork — through one worker setting, switchable in both directions without touching nodes, so runtime patches ship through the existing runtime-binaries flow.

**Applies To:** Router Worker, Node Agent

**Acceptance Criteria:**

1. A valid `owner/repo` in the `MESHLLM_RELEASE_REPOSITORY` Worker variable makes an overlay-hardened fork available as a mesh-llm binary source alongside upstream `Mesh-LLM/mesh-llm`; an unset or invalid value leaves upstream as the only source. <!-- @impl: packages/router-worker/src/runtime-versions.ts::meshllmReleaseRepository --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-NODE-014 claim and heartbeat carry the configured mesh-llm release repository) -->
2. Claim and heartbeat responses carry `meshllmRepository` inside `desiredRuntimeVersions` when the fork is the active source, and the agent follows the router's word exactly — adopting a present value and resetting to upstream when absent. <!-- @impl: packages/router-worker/src/router.ts::ROUTER_ANCHORS --> <!-- @impl: packages/node-agent/internal/agent/client.go::ApplyDesiredRuntimeVersions --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-NODE-014 claim and heartbeat carry the configured mesh-llm release repository) --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE014RepositoryFollowsRouterExactly) -->
3. The agent downloads verified mesh-llm archives, checksum sidecars, and platform runtimes from the same configured repository. A managed binary can be reused only when verified for the selected repository and release, even if its tag is unchanged. <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::ProvisionMeshLLM --> <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::MeshLLMEnv --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE014ReleaseRepositoryOverride) --> <!-- @test: packages/node-agent/internal/agent/meshllm_render_test.go (TestREQNODE014NativeRuntimeManifestFollowsSource) --> <!-- @test: packages/node-agent/internal/agent/meshllm_manager_test.go (TestREQNODE014ManagerLaunchesWithForkNativeRuntimeManifest) --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE014ManagedMeshLLMSameTagSwitchAndReset) --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE014ManagedMeshLLMRefusesUnprovenBytes) --> <!-- @test: packages/node-agent/internal/agent/meshllm_install_test.go (TestREQNODE014MeshLLMForkRequiresExplicitHostOverride) -->
4. A release-tag cache row recorded from a different repository is never served; switching the source refetches from the new repository. <!-- @impl: packages/router-worker/src/runtime-versions.ts::handleRuntimeVersionsList --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-NODE-014 claim and heartbeat carry the configured mesh-llm release repository) -->
5. The active mesh-llm binary source defaults to the configured fork and switches to upstream only when the operator chooses `official`; the choice persists in `router_config` `meshllm_release_source`, drives release listing, selection, and the fleet's `meshllmRepository`, and never requires a redeploy. <!-- @impl: packages/router-worker/src/runtime-versions.ts::activeMeshllmRepository --> <!-- @test: packages/router-worker/src/router-runtime.test.ts (REQ-NODE-014 the operator switches the active binary source between official and fork) --> <!-- @test: packages/router-worker/src/runtime-versions.test.ts (REQ-NODE-014 persists the operator binary-source choice, audits it, and flips the active repository) -->
6. `POST /admin/runtime-versions` and its automation twin accept `{ meshllmSource: 'official' | 'fork' }`, reject an unknown source with `400 invalid_meshllm_source` and a fork choice with no fork configured with `400 meshllm_fork_unavailable`, and audit an accepted change as `runtime_source_selected`. <!-- @impl: packages/router-worker/src/runtime-versions.ts::handleRuntimeVersionsSelect --> <!-- @test: packages/router-worker/src/runtime-versions.test.ts (REQ-NODE-014 rejects a fork choice with no fork configured and rejects unknown sources) -->
7. The Settings runtime panel renders a MeshLLM binary source selector — official upstream and the configured fork — only when a fork is available; switching it posts the source on its own and reloads the version list from `GET /admin/runtime-versions`. <!-- @impl: packages/router-worker/src/runtime-versions.ts::handleRuntimeVersionsList --> <!-- @impl: packages/router-worker/src/admin-ui-views.ts::settingsSection --> <!-- @impl: packages/router-worker/src/admin-ui-client.ts::ADMIN_UI_CLIENT_SCRIPT --> <!-- @test: packages/router-worker/src/admin-ui-settings.test.ts (REQ-NODE-014 renders the MeshLLM binary source selector and switches source on change) --> <!-- @test: packages/router-worker/src/admin-ui-settings.test.ts (REQ-NODE-014 hides the binary source selector when no fork is configured) -->

**Constraints:** —

**Priority:** P1

**Dependencies:** [REQ-NODE-006](#req-node-006-meshllm-binary-install-and-update), [REQ-ADM-033](setup-admin.md#req-adm-033-runtime-binary-version-and-install-visibility)

**Verification:** Automated: [Repository selection](../../packages/router-worker/src/router-runtime.test.ts), [Source settings](../../packages/router-worker/src/admin-ui-settings.test.ts), [Managed artifact provenance](../../packages/node-agent/internal/agent/meshllm_install_test.go), [Repository restart](../../packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go)

**Status:** Implemented

---

### REQ-NODE-015: Runtime-scoped request accounting

**Intent:** Runtime replacement must discard stale capacity accounting without allowing late completions from the replaced runtime to corrupt traffic counts for the new runtime.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. A runtime swap starts a fresh in-flight generation; requests completing against an older generation cannot decrement or erase the current runtime's count. <!-- @impl: packages/node-agent/internal/agent/proxy.go::Begin --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/service_loop.go::setManager --> <!-- @test: packages/node-agent/internal/agent/agent_node_test.go (TestREQNODE015RuntimeGenerationIsolatesRequestAccounting) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE015RuntimeSwapIsolatesInFlightGenerations) -->

**Constraints:** [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-NODE-003](#req-node-003-node-inference-proxy)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-016: Direct runtime backend identity

**Intent:** Runtime directories and node telemetry must identify only backend families verified by the managed installer, without guessing the build of an arbitrary host binary.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. A managed llama.cpp install is stored under the backend family contained in its selected release archive. <!-- @impl: packages/node-agent/internal/agent/llamacpp_install.go::ResolvedLlamaCppBackend --> <!-- @impl: packages/node-agent/internal/agent/llamacpp_install.go::llamaCppManagedTarget --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE016LlamaCppResolvedBackendNamesTheArchiveItInstalls) -->
2. Heartbeat metrics report the verified backend family of the selected managed binary. <!-- @impl: packages/node-agent/internal/agent/metrics.go::NodeMetrics --> <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::managedLlamaCppBackend --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE016LlamaCppMetricsCarryResolvedBackend) --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE016ManagedLlamaCppBackendFollowsSelectedBinary) -->
3. Custom or host binaries whose builds the installer did not verify report backend `unknown`. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/runtime_launch.go::llamaCppBinaryPath --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/node_protocol_test.go (TestREQNODE013LlamaCppBinaryPathUsesHostInstalledOverride) -->
4. A verified install stored under its former requested-backend name migrates to the resolved-backend directory without downloading again. <!-- @impl: packages/node-agent/internal/agent/llamacpp_install.go::EnsureLlamaCpp --> <!-- @test: packages/node-agent/internal/agent/llamacpp_install_test.go (TestREQNODE016LlamaCppMigratesRequestedBackendInstallToResolvedName) -->
5. Heartbeat metrics report the host platform and CUDA availability as observed probe results, never a guess — a node that has not probed reports neither field. <!-- @impl: packages/node-agent/cmd/inference-mesh-agent/heartbeat.go::collect --> <!-- @test: packages/node-agent/cmd/inference-mesh-agent/vllm_runtime_test.go (TestREQNODE016CollectReportsObservedCapabilities) -->

**Constraints:** [CON-REL-001](constraints.md#con-rel-001-release-artifacts-are-verifiable), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-NODE-013](#req-node-013-runtime-binary-bootstrap)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-017: vLLM runtime bootstrap

**Intent:** The agent must provision the vLLM runtime the way it provisions its siblings — pinned, checksum-verified, and fail-closed — while respecting that vLLM is a Python distribution: a pinned `uv` toolchain builds a per-version virtual environment, and hosts that cannot run vLLM refuse before downloading anything.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. vLLM provisioning fails closed as `dependency-missing` before any download on hosts that are not Linux or report no NVIDIA CUDA, with an error naming the Linux + NVIDIA CUDA requirement. <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::EnsureVllm --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmFailsClosedOffLinux) --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmFailsClosedWithoutCuda) -->

2. A disk preflight refuses installation as `dependency-missing` when the data directory's free space cannot hold the CUDA-torch environment — including when the free-space probe itself fails. <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::EnsureVllm --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmRefusesLowDisk) --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmRefusesWhenDiskProbeFails) -->

3. The pinned `uv` toolchain downloads per-platform release assets selected by OS and architecture and verifies their embedded SHA-256 before extraction; a checksum mismatch fails closed as `dependency-missing`, and a managed `uv` is reused only while its version stamp matches the pin. <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::UvAssetFor --> <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::ensureUv --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017UvAssetSelectionMapsPlatforms) --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmRejectsUvChecksumMismatch) --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmRedownloadsUvOnStaleStamp) -->

4. Installation builds a per-version virtual environment with the pinned toolchain and automatic torch-backend selection, probes the installed version, and writes a completion marker; the desired tag's leading `v` is stripped for the version pin, and an empty selection resolves to the embedded default. <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::EnsureVllm --> <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::VllmPinnedVersion --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmInstallsVenvAndWritesMarker) --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmStripsTagPrefixForPipPin) --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmDefaultsToPinnedVersion) -->

5. A version directory without a valid completion marker reinstalls from scratch; a valid marker for the selected version skips reinstall entirely. <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::EnsureVllm --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmReinstallsWhenMarkerAbsent) --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmReinstallsOnMarkerVersionMismatch) --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmSkipsReinstallWhenMarkerValid) -->

6. The `current` symlink swaps to a new version only after its install completes, so a failed upgrade leaves the previously working environment launchable. <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::swapVllmCurrent --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmKeepsCurrentUntilNewInstallCompletes) -->

7. A desired version that is not a plain release token (letters, digits, dots, hyphens, underscores) is refused as `dependency-missing` before any filesystem change, so a router-supplied string never reaches the version directory path. <!-- @impl: packages/node-agent/internal/agent/vllm_install.go::EnsureVllm --> <!-- @test: packages/node-agent/internal/agent/vllm_install_test.go (TestREQNODE017EnsureVllmRejectsMalformedVersion) -->

**Constraints:** [CON-REL-001](constraints.md#con-rel-001-release-artifacts-are-verifiable), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P1

**Dependencies:** [REQ-NODE-013](#req-node-013-runtime-binary-bootstrap), [REQ-RUN-021](runtime-profiles.md#req-run-021-direct-vllm-custom-profiles)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-NODE-018: Strata native provisioning

**Intent:** The standard node agent provisions the selected Strata runtime and model without a container or a manual workstation install.

**Applies To:** Node Agent

**Acceptance Criteria:**

1. The agent verifies the selected release’s native Control and engine packages before running them. Unverified or unsupported selections fail closed without substituting another release. Corrupt or incomplete downloads do not replace a verified installation. <!-- @impl: packages/node-agent/internal/agent/strata_install.go::stageStrataArchive --> <!-- @impl: packages/node-agent/internal/agent/strata_prepare.go::provisionStrata --> <!-- @test: packages/node-agent/internal/agent/strata_install_test.go (TestREQNODE018StrataStagesOnlyVerifiedNativeArchives) --> <!-- @test: packages/node-agent/internal/agent/strata_install_test.go (TestREQNODE018StrataRejectsUnsupportedPlatforms) --> <!-- @test: packages/node-agent/internal/agent/strata_release_test.go (TestREQNODE018StrataSignedReleaseResolvesExactNativeBundle) --> <!-- @test: packages/node-agent/internal/agent/strata_release_test.go (TestREQNODE018StrataSignedReleaseRejectsUnusableFeedBeforeArchiveSelection) --> <!-- @impl: packages/node-agent/internal/agent/strata_release.go::resolveStrataReleaseFeed --> <!-- @test: packages/node-agent/internal/agent/strata_version_linux_test.go (TestREQNODE018StrataProvisioningChoosesOnlyVerifiedReleaseArchives) -->
2. Provisioning uses the selected catalog model or immutable custom revision and fails closed on missing, ambiguous or unverified artifacts. CPU projector errors explain how to select a verified file or turn vision off and clear the projector and any image token limit. <!-- @impl: packages/node-agent/internal/agent/strata_hub.go::resolveStrataHubArtifacts --> <!-- @impl: packages/node-agent/internal/agent/strata_prepare.go::prepareStrataModel --> <!-- @test: packages/node-agent/internal/agent/strata_install_test.go (TestREQNODE018StrataResolvesImmutableHubArtifacts) --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataSetupRequiresPreparedMTPRuntime) --> <!-- @impl: packages/router-worker/src/client/drawers.ts::openModelDrawer --> <!-- @test: packages/router-worker/src/admin-ui-models.test.ts (explains and saves the text-only recovery for a custom Strata model with vision settings) -->
3. Verified packages and prepared artifacts survive restarts and profile withdrawal; corrupted files are never cache hits. After relocation, use a verified private cache hit; otherwise try a verified private legacy archive copy before a verified download. Legacy files stay untouched. <!-- @impl: packages/node-agent/internal/agent/strata_install.go::ensureStrataArchive --> <!-- @impl: packages/node-agent/internal/agent/strata_prepare.go::provisionStrata --> <!-- @test: packages/node-agent/internal/agent/strata_install_test.go (TestREQNODE018StrataReusesVerifiedArchiveOffline) --> <!-- @impl: packages/node-agent/internal/agent/strata_prepared_cache.go::reuseStrataPreparation --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataPreparedCacheRejectsMissingAndSameSizeChangedArtifacts) --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataPreparedCacheRejectsChangedInputBindings) --> <!-- @impl: packages/node-agent/internal/agent/strata_install.go::stageLegacyArchive --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataReusesVerifiedServiceArchivesAfterRelocation) -->
4. If Strata rejects the agent state directory as a system location, setup, prepared artifacts, and serving share a private, compatible location. Existing compatible locations are unchanged. <!-- @impl: packages/node-agent/internal/agent/strata_storage_linux.go::prepareStrataStorage --> <!-- @impl: packages/node-agent/internal/agent/strata_prepare.go::provisionStrata --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataUsesModelStorageOutsideSystemState) --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataRejectsUnsafeServiceStorage) --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataProvisioningUsesRelocatedSetupAndLaunchPaths) -->
5. Failed setup or drafting preparation commands, including unusable results after a successful exit, report the structured error when available or point to the agent service log without forwarding raw stderr. <!-- @impl: packages/node-agent/internal/agent/strata_prepare.go::prepareStrataModel --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataSetupFailureReportsActionableDetail) --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataDraftFetchFailurePointsToServiceLog) --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataSetupRequiresPreparedMTPRuntime) -->
6. Failures from custom model selection, artifact download and model preparation identify the failed operation and retain the underlying cause. <!-- @impl: packages/node-agent/internal/agent/strata_prepare.go::provisionStrataAt --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataProvisioningUsesRelocatedSetupAndLaunchPaths) -->
7. Setup selects the standalone engine for managed native Qwen4 packs, preserving the profile's native launch settings when Control would otherwise convert the pack for the main engine. An incompatible plan still fails closed. <!-- @impl: packages/node-agent/internal/agent/strata_prepare.go::prepareStrataModel --> <!-- @impl: packages/node-agent/internal/agent/strata_render.go::renderStrataConfig --> <!-- @test: packages/node-agent/internal/agent/strata_prepare_linux_test.go (TestREQNODE018StrataRetainsStandaloneNativeSetupAcrossControlVersions) -->

**Constraints:** [CON-REL-001](constraints.md#con-rel-001-release-artifacts-are-verifiable), [CON-RUNTIME-001](constraints.md#con-runtime-001-runtime-boundaries)

**Priority:** P2

**Dependencies:** [REQ-NODE-013](#req-node-013-runtime-binary-bootstrap), [REQ-RUN-026](runtime-profiles.md#req-run-026-direct-strata-profiles)

**Verification:** Automated: [Native packages and sources](../../packages/node-agent/internal/agent/strata_install_test.go), [Prepared model cache](../../packages/node-agent/internal/agent/strata_prepare_linux_test.go), [Console text-only recovery](../../packages/router-worker/src/admin-ui-models.test.ts)

**Status:** Implemented

---

## Related documentation

- [documentation/lanes/architecture.md](../../documentation/lanes/architecture.md)
- [documentation/lanes/api-reference.md](../../documentation/lanes/api-reference.md)
- [documentation/lanes/observability.md](../../documentation/lanes/observability.md)
- [documentation/lanes/deployment.md](../../documentation/lanes/deployment.md)
- [documentation/lanes/security.md](../../documentation/lanes/security.md)
