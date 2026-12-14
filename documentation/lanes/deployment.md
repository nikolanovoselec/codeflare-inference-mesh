# Deployment

## Contents

- [Delivery model](#delivery-model)
- [PR checks](#pr-checks)
- [Deploy workflow](#deploy-workflow)
- [Node prerequisites](#node-prerequisites)
- [Greenfield bootstrap](#greenfield-bootstrap)
- [Mesh integration runbook](#mesh-integration-runbook)
- [Release channels](#release-channels)
- [Agent self-update](#agent-self-update)
- [Rollback](#rollback)
- [CI verification policy](#ci-verification-policy)
- [Source anchors and specification backlinks](#source-anchors-and-specification-backlinks)

## Delivery model

Production deployment is automatic after a merged `main` push has green PR Checks, Security, and Fuzz gates. Integration deployment is manual and can run from any branch without changing the production Worker or D1 database. ([REQ-REL-001](../../sdd/spec/release-ci.md)) ([REQ-REL-002](../../sdd/spec/release-ci.md)) ([REQ-REL-004](../../sdd/spec/release-ci.md))

## PR checks

| Check group | Required behavior | REQs |
| --- | --- | --- |
| Quality | Repository lint (oxlint, `correctness` category plus `no-console` under `src/`) and unused file, export, and dependency reporting (knip). Wider oxlint categories stay off until their findings are triaged; `suspicious` currently recommends `Array#toSorted()`, which is not in this project's ES2022 target. | [REQ-REL-001](../../sdd/spec/release-ci.md) |
| Router | Lockfile install, behavioral tests, type-check, Wrangler types, dry-run deploy. | [REQ-REL-001](../../sdd/spec/release-ci.md) |
| Agent | Go tests, vet, race tests, and command build; Go dependency cache points at `packages/node-agent/go.mod`. | [REQ-REL-001](../../sdd/spec/release-ci.md) |
| Packaging | Build one archive, generate checksums, verify hash, run staged version command; Go dependency cache points at `packages/node-agent/go.mod`. | [REQ-REL-001](../../sdd/spec/release-ci.md) |
| Security | Complete dependency-tree npm audit, Go vulnerability check, dependency review where available, weekly Dependabot version-update pull requests to `develop` for npm workspaces, Go modules, and GitHub Actions, pinned workflow actions, and least-privilege workflow tokens. | [REQ-REL-001](../../sdd/spec/release-ci.md), [REQ-REL-004](../../sdd/spec/release-ci.md) |
| Fuzz | Bounded router and agent fuzz targets run for pull requests and post-merge `main` pushes. | [REQ-REL-004](../../sdd/spec/release-ci.md) |

## Deploy workflow

| Step | Outcome | REQs |
| --- | --- | --- |
| Resolve target | A checkout-free, read-only job validates CI run metadata through GitHub API and exports the only allowed checkout SHA. Automatic production uses the successful main-push SHA; manual deploys use immutable dispatch `github.sha` after latest eligible exact-head CI succeeds, never a moving branch ref. | [REQ-REL-002](../../sdd/spec/release-ci.md) |
| Check gates | Production waits for exact-head Security and Fuzz success after PR Checks succeeds. | [REQ-REL-002](../../sdd/spec/release-ci.md), [REQ-REL-004](../../sdd/spec/release-ci.md) |
| Repeat checks | Critical router and agent checks pass after lockfile dependency install and before state changes. | [REQ-REL-005](../../sdd/spec/release-ci.md#req-rel-005-deploy-execution-safety) |
| Reserve stable tag | After checks, both environments reserve a fresh stable tag at the validated build SHA before D1 or secret writes. A collision stops the run. Dev tags skip reservation. | [REQ-REL-003](../../sdd/spec/release-ci.md#req-rel-003-node-agent-release-artifacts) |
| Prepare D1 | The production or integration database is created or resolved and migrations are applied. | [REQ-REL-005](../../sdd/spec/release-ci.md#req-rel-005-deploy-execution-safety) |
| Set runtime secrets | The fail-closed mesh-state and session-affinity values come from the [private deployment matrix](https://github.com/nikolanovoselec/codeflare-inference-mesh-private); deployment stops when either is absent. | [REQ-SEC-006](../../sdd/spec/security.md), [REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity) |
| Build artifacts | Agent archives for linux/amd64, linux/arm64, windows/amd64, and darwin/arm64 (darwin/amd64 is not built) embed the release tag via `-X main.version`; deploy publishes checksums and a manifest, plus a checksum signature when signing is configured; raw binaries are removed before release upload. | [REQ-REL-003](../../sdd/spec/release-ci.md) |
| Publish release | The manifest records the validated build SHA. Before publishing a stable release, re-read its exact remote tag and stop if it does not point directly to that SHA, including if the ref is missing. Dev tags skip this recheck. | [REQ-REL-003](../../sdd/spec/release-ci.md#req-rel-003-node-agent-release-artifacts) |
| Deploy Worker | Wrangler deploy publishes the production or integration router with `AGENT_RELEASE_TAG`; a bootstrap `WORKER_BASE_URL` is optional and validated only when explicitly supplied. | [REQ-REL-005](../../sdd/spec/release-ci.md#req-rel-005-deploy-execution-safety), [REQ-REL-003](../../sdd/spec/release-ci.md) |
| Summarize | Workflow summary lists the validated commit ref, Worker, release tag, environment, and artifacts. | [REQ-REL-005](../../sdd/spec/release-ci.md#req-rel-005-deploy-execution-safety) |

Manual integration defaults to `integration`. Before dispatching Deploy on the reviewed branch, complete PR Checks at that exact head (a same-repository PR run or a manual `PR Checks` dispatch); CI on another commit or branch does not qualify. Main manual deploys accept main-push or manual CI at the exact SHA. Pending, failed, cancelled, or skipped latest eligible runs block deployment rather than falling back to an older success. If the branch advances, finish review and CI for the new head before dispatching again. No extra SHA setting is needed: the dispatch captures `github.sha`. Production source guards remain in place; both automatic and manual production require exact-head Security/Fuzz success. ([REQ-REL-002](../../sdd/spec/release-ci.md))

Integration resolves its bootstrap origin from the existing explicit input, integration-specific value, or account workers.dev subdomain; it does **not** fall back to generic `WORKER_BASE_URL`, which may name production. For workers.dev bootstrap, use `https://codeflare-inference-mesh-router-integration.<account-subdomain>.workers.dev`. Integration has its own Worker, D1, Durable Objects, and Gateway names, but the existing Workers VPC `cf1:network` is shared: this is not network isolation. This workflow change does not change credentials, VPC bindings, policies, or production resource names. Deployment-value inventories remain owned by [private operations](https://github.com/nikolanovoselec/codeflare-inference-mesh-private). ([REQ-REL-005](../../sdd/spec/release-ci.md))

## Node prerequisites

Every node runs the Cloudflare One Client (WARP) enrolled into the same account as the Worker VPC binding. Device split-tunnel configuration must keep `100.96.0.0/12` routed through WARP: mesh peers dial each other's WARP CGNAT addresses directly, and excluding that range breaks peer connectivity. Nodes must also reach each other over UDP on the active profile's `bindPort` (shipped defaults: 4300 single-node, 4310 split, 4320 smoke). ([REQ-NODE-001](../../sdd/spec/node-agent.md)) ([REQ-RUN-003](../../sdd/spec/runtime-profiles.md#req-run-003-managed-meshllm-runtime))

Allow outbound HTTPS to `github.com` for initial agent and runtime release requests and to GitHub’s release-asset redirect destinations. MeshLLM model downloads also require `huggingface.co`. Custom Strata models need outbound HTTPS to `huggingface.co` for metadata and to the Hub’s HTTPS asset redirect destinations for pinned shards and companion files. ([REQ-NODE-006](../../sdd/spec/node-agent.md), [REQ-NODE-018](../../sdd/spec/node-agent.md#req-node-018-strata-native-provisioning))

For defence in depth, add a Cloudflare Zero Trust Gateway network policy, scoped to the enrolled mesh devices, that blocks any iroh/QUIC egress to a destination outside `100.96.0.0/12`, so a compromised node cannot push inference data out through a public iroh relay. This is the operator-provisioned network-layer backstop behind the `--disable-iroh-relays` launch flag; see [security.md](security.md#mesh-egress-posture). ([REQ-SEC-004](../../sdd/spec/security.md#req-sec-004-runtime-api-exposure))

No separate MeshLLM install is required: the installed agent bootstraps the operator-selected MeshLLM release itself. MeshLLM defaults to `mesh-llm` v0.72.2 until changed in Settings/API; when a managed install is needed, the agent downloads the per-platform release archive, verifies the embedded digest for the pinned upstream artifact or the selected repository’s checksum otherwise, then installs `mesh-llm` by atomic rename. Managed binary reuse requires verified provenance for the selected repository and release, including a same-tag source switch. MeshLLM launch config, version selection, and content-change restarts come from router-delivered runtime settings. ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap), [REQ-RUN-014](../../sdd/spec/runtime-profiles.md#req-run-014-meshllm-runtime-configuration-and-versioning))

An external MeshLLM binary on PATH can be used for upstream when its version matches. The explicit [`meshllmAllowUnpinned` override](configuration.md#node-agent-config) also permits an unchecked host binary. Neither host path establishes managed provenance. ([REQ-NODE-006](../../sdd/spec/node-agent.md#req-node-006-meshllm-binary-install-and-update))

The MeshLLM build flavor is auto-detected: CUDA runtime major on `nvidia-smi` Linux hosts (`cuda-13` or `cuda-12`), `metal` on darwin/arm64, and `cpu` when no GPU is present. Both CUDA selections map to upstream's `--llama-flavor cuda`; a mismatch fails at `libcudart.so.<major>` load, so install verification surfaces before scheduling. ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap))

Direct llama.cpp profiles stay single-node/cache-local and launch `llama-server`. The agent first looks for a host CUDA-enabled `llama-server` on PATH and common install paths, then falls back to the best matching upstream release asset, verifies its digest, installs the binary plus runtime shared libraries under the agent data directory, and launches with that directory on the library path. If the service account cannot see the known-good host install, set `llamaCppBinaryPath`; the agent then skips the managed asset and runs that host binary. ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap), [REQ-RUN-013](../../sdd/spec/runtime-profiles.md#req-run-013-direct-llamacpp-custom-profiles))

For direct llama.cpp, the agent prefers a host binary matching the selected release. On non-Metal GPU backends it can use a usable host binary that does not match; the heartbeat then omits its unconfirmed version. An explicit `llamaCppBinaryPath` takes precedence over both host discovery and managed installation. Install failure reports `dependency-missing`, keeping the node up but never eligible for scheduling, and the Admin UI/API show desired version, installed version when known, install state, and error. ([REQ-NODE-013](../../sdd/spec/node-agent.md#req-node-013-runtime-binary-bootstrap)) ([REQ-SCH-003](../../sdd/spec/state-scheduling.md)) The supervised MeshLLM process runs with `MESH_LLM_NO_SELF_UPDATE=1`, so runtime versions move only through the router-selected runtime-version setting. ([REQ-RUN-010](../../sdd/spec/runtime-profiles.md#req-run-010-meshllm-process-lifecycle))

A profile reports ready only after the node's own `mesh-llm` `/v1/models` lists the profile's model, so scheduling sees only ready runtimes. ([REQ-RUN-005](../../sdd/spec/runtime-profiles.md#req-run-005-runtime-readiness-and-status-reporting))

Optional custom-domain provisioning uses the runtime Cloudflare token after deploy; give that token DNS and Worker route permissions for the target zone before asking the Admin UI to provision a hostname. ([REQ-ADM-005](../../sdd/spec/setup-admin.md))

## Greenfield bootstrap

There is no fleet migration. The first deploy seeds the shipped MeshLLM profiles and refreshes changed managed defaults. Legacy active rows at version `<= 1` that still own a shipped alias but are no longer current defaults are retired; custom and direct llama.cpp profiles are not swept solely because their runtime is not `meshllm`. ([REQ-RUN-002](../../sdd/spec/runtime-profiles.md)) ([REQ-RUN-009](../../sdd/spec/runtime-profiles.md))

1. Configure the required GitHub Actions secrets listed in the [private deployment matrix](https://github.com/nikolanovoselec/codeflare-inference-mesh-private), deploy integration first, and confirm missing required values stop the workflow. ([REQ-SEC-006](../../sdd/spec/security.md), [REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity))
2. Complete first-run setup and mint a single-use enrollment token per node. ([REQ-ADM-003](../../sdd/spec/setup-admin.md))
3. Install the agent fresh on each WARP-enrolled node with the one-line installer; the agent installs `mesh-llm` and claims against the router. ([REQ-ADM-004](../../sdd/spec/setup-admin.md))
4. Verify mesh health in admin status: seed and coordinator assigned, all nodes listed as peers, and the active profile's model in `readyModels`. ([REQ-OBS-007](../../sdd/spec/observability.md))
5. Confirm an end-to-end chat completion through the AI Gateway dynamic route. For a direct llama.cpp profile, include OpenAI `body.user` as `user:<id>|session:<id>` and verify repeated prompts report increasing `usage.prompt_tokens_details.cached_tokens`. ([REQ-GWY-003](../../sdd/spec/gateway.md), [REQ-SCH-004](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity))

## Mesh integration runbook

Manual verification for a new environment using two WARP-enrolled nodes. Expected signals below are the mesh health entries of admin status; admin output reports token counts only, never token values. ([REQ-OBS-007](../../sdd/spec/observability.md))

1. **One-node mesh.** Install the agent on node A only. Expect the active profile's mesh entry to converge to `seedNodeId` and `coordinatorNodeId` naming node A, `rotation` 0, `tokenCount` 1, and the profile's model in `readyModels`.
2. **Second node joins.** Install the agent on node B. The router distributes join tokens through heartbeat mesh bootstrap — no manual token handling. Expect `peerNodeIds` to list both nodes and `tokenCount` 2.
3. **Split readiness.** Activate the split profile. After reload, check member-reported `readyModels` separately from the router’s `Serving` labels and the profile’s ready count. ([REQ-ADM-020](../../sdd/spec/setup-admin.md#req-adm-020-node-status-clarity-and-filtering))
4. **Failover and rejoin.** Stop node B’s agent and wait for `Offline`; `failedNodeIds` is not required.
   - While B is Offline, confirm the public alias still returns a mesh-served Gateway completion. ([REQ-GWY-003](../../sdd/spec/gateway.md))
   - Where policy exposes `x-inference-mesh-node`, check that it identifies A. Without attribution, a mesh-served completion confirms continuity, not which node served it.
   - Restart B and check it rejoins and recovers readiness and reachability.
5. **Rotation test.** Rotate the mesh token from the Admin UI. Expect `rotation` to increment, mesh state to reset, token count to recover, and the mesh to reform within two minutes.
   - Run this under idle or short-stream load.
   - Model readiness restoration additionally waits on model reload. ([CON-SEC-003](../../sdd/spec/constraints.md#con-sec-003-mesh-secret-custody-and-rotation)) ([REQ-SEC-006](../../sdd/spec/security.md))
   - A node holding only a pre-rotation token must not rejoin until it receives a fresh one. ([REQ-SEC-006](../../sdd/spec/security.md))
6. **Gateway chat.** Send a chat completion for the public alias through the AI Gateway dynamic route and confirm a mesh-served response. ([REQ-GWY-003](../../sdd/spec/gateway.md))

## Release channels

Production releases require fresh stable semantic tags such as `v0.1.0`. After deployment checks, stable releases in either environment reserve the tag before target writes; an occupied tag stops the run. Integration publishes GitHub prereleases with dev tags by default. A manual Integration dispatch can instead stage a fresh stable tag at the validated build commit. After publishing the prerelease, the workflow deploys the Integration Worker with `AGENT_RELEASE_TAG` pinned to that tag. Install scripts download published assets from that exact tag before or after Latest promotion. A retained tag or version-picker entry alone does not mean the assets still exist. ([REQ-REL-003](../../sdd/spec/release-ci.md#req-rel-003-node-agent-release-artifacts))

If a run fails after reserving a stable tag, retry with a different fresh tag even if no release was published.

Before promoting a staged release to Latest, confirm that the remote tag and manifest `commit` both match the validated build SHA. The manifest must name the staged version and the `integration` channel. Download the expected platform archives and verify their SHA-256 digests against the manifest and `checksums.txt`. Do not promote if any evidence is missing or mismatched.

Promotion does not deploy Production or change the desired agent version. Select the verified stable release separately in Integration. For each intended node, require evidence that a heartbeat reporting the selected `agentVersion` was received after selection and that the node is still online. [Integration node status](api-reference.md#get-apiv1nodesid) snapshots can corroborate adoption, but `lastSeenAt` can advance without updating the stored version. Even a change between snapshots does not prove when the version was reported. Without attributable post-selection evidence, leave adoption unverified (see [Agent self-update](#agent-self-update)).

## Agent self-update

Node binaries need no manual redeploy after first install. Operators select a release tag from the Admin UI agent-version dropdown. A successful heartbeat response includes the desired version when it resolves. A node whose running version differs — newer or older — downloads the tagged platform archive and `checksums.txt`, verifies the archive’s SHA-256 before extraction, and checks a separate digest as it writes the binary to staging. It applies the staged update by atomic swap and exits so the service manager restarts it (systemd `Restart=always`, launchd `KeepAlive`, Windows `sc.exe` failure actions). ([REQ-ADM-008](../../sdd/spec/setup-admin.md)) ([REQ-NODE-005](../../sdd/spec/node-agent.md)) ([REQ-NODE-009](../../sdd/spec/node-agent.md))

An update failure leaves the current version running. The agent records the update error and reports it in heartbeat `metrics.lastError` when no runtime error takes precedence. It retries only when the desired version changes or after one hour. ([REQ-NODE-009](../../sdd/spec/node-agent.md#req-node-009-update-application-and-retry))

## Rollback

**When:** The latest Worker deployment or release artifact is bad and the safe code has been restored onto the deployment branch.

**Command:**

```bash
gh workflow run Deploy --ref main -f environment=production -f version_tag=<new-rollback-tag>
```

For integration rollback, restore the safe code onto the selected integration branch and run `gh workflow run Deploy --ref develop -f environment=integration -f version_tag=<new-rollback-tag>`. `.github/workflows/deploy.yml` publishes artifacts for the selected ref and tag; it does not redeploy an existing release tag.

**Verifies:** After the workflow succeeds, call `GET /health` on the target Worker and confirm installer scripts reference the new rollback release tag.

**Rollback:** If the rollback workflow fails before Worker deploy, the existing Worker remains active. Retry from the restored safe ref using the [fresh-tag rule](#release-channels).

Model profile rollback switches the public alias back to a previously ready profile. Node update rollback selects the previous verified release tag from the agent-version dropdown; nodes converge to it automatically through the same checksum-verified self-update flow (downgrade is version inequality, not ordering). ([REQ-RUN-004](../../sdd/spec/runtime-profiles.md)) ([REQ-NODE-005](../../sdd/spec/node-agent.md)) ([REQ-NODE-009](../../sdd/spec/node-agent.md)) ([REQ-ADM-008](../../sdd/spec/setup-admin.md))

**Router rollback across the vLLM boundary loses vLLM profiles.** Profile normalization repatriates any profile whose runtime a router build does not recognize back to `meshllm`, stripping its runtime block. A Worker rolled back to a pre-vLLM build therefore rewrites stored vLLM profiles into meshllm profiles on the next save, and rolling forward again does not restore them. Before rolling the router back across that boundary, delete or note the vLLM profiles and expect to re-create them after the roll-forward. Node agents are unaffected: an agent that never learns runtime `vllm` simply refuses the kind fail-closed. ([REQ-RUN-021](../../sdd/spec/runtime-profiles.md#req-run-021-direct-vllm-custom-profiles))

## CI verification policy

GitHub Actions is authoritative for full suites, builds, lint, type-checks, deploy dry-runs, and release packaging. Avoid expensive full local runs in the constrained container; when the operator explicitly accepts the risk, use only targeted touched-package checks to catch syntax or contract failures before pushing. ([REQ-REL-001](../../sdd/spec/release-ci.md))

## Source anchors and specification backlinks

| Surface | Specification | Source |
|---|---|---|
| PR checks | [release-ci.md](../../sdd/spec/release-ci.md) | `.github/workflows/ci.yml::REL001PullRequestChecks` <!-- @impl: .github/workflows/ci.yml::REL001PullRequestChecks --> |
| Production deploy gate | [release-ci.md](../../sdd/spec/release-ci.md) | `.github/workflows/deploy.yml::REL002AutoProductionDeploy` <!-- @impl: .github/workflows/deploy.yml::REL002AutoProductionDeploy --> |
| Manual integration deploy | [release-ci.md](../../sdd/spec/release-ci.md) | `.github/workflows/deploy.yml::REL002ManualIntegrationDeploy` <!-- @impl: .github/workflows/deploy.yml::REL002ManualIntegrationDeploy --> |
| Release artifacts | [release-ci.md](../../sdd/spec/release-ci.md) | `.github/workflows/deploy.yml::REL003ReleaseArtifacts` <!-- @impl: .github/workflows/deploy.yml::REL003ReleaseArtifacts --> |
| Bounded fuzz | [release-ci.md](../../sdd/spec/release-ci.md) | `.github/workflows/fuzz.yml::REL004FuzzWorkflows` <!-- @impl: .github/workflows/fuzz.yml::REL004FuzzWorkflows --> |
| Dependency updates | [release-ci.md](../../sdd/spec/release-ci.md) | `.github/dependabot.yml` <!-- @impl: .github/dependabot.yml::updates --> |
| Workflow contract tests | [release-ci.md](../../sdd/spec/release-ci.md) | `packages/router-worker/src/workflows.test.ts::workflow` <!-- @impl: packages/router-worker/src/workflows.test.ts::workflow --> |
| Service install | [node-agent.md](../../sdd/spec/node-agent.md) | `packages/node-agent/internal/agent/service.go::ServiceInstallPlan` <!-- @impl: packages/node-agent/internal/agent/service.go::ServiceInstallPlan --> |
| Runtime command | [runtime-profiles.md](../../sdd/spec/runtime-profiles.md) | `packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs` <!-- @impl: packages/node-agent/internal/agent/meshllm_render.go::RenderMeshLLMArgs --> |
| MeshLLM install | [node-agent.md](../../sdd/spec/node-agent.md) | `packages/node-agent/internal/agent/meshllm_install.go::EnsureMeshLLM` <!-- @impl: packages/node-agent/internal/agent/meshllm_install.go::EnsureMeshLLM --> |
| Agent self-update | [node-agent.md](../../sdd/spec/node-agent.md) | `packages/node-agent/internal/agent/selfupdate.go::NewSelfUpdater` <!-- @impl: packages/node-agent/internal/agent/selfupdate.go::NewSelfUpdater --> |
| Mesh state key deploy | [security.md](../../sdd/spec/security.md) | `.github/workflows/deploy.yml::MESH_STATE_KEY` <!-- @impl: .github/workflows/deploy.yml::MESH_STATE_KEY --> |
| Session affinity key deploy | [state-scheduling.md](../../sdd/spec/state-scheduling.md#req-sch-004-direct-session-affinity) | `.github/workflows/deploy.yml::SESSION_AFFINITY_KEY` <!-- @impl: .github/workflows/deploy.yml::SESSION_AFFINITY_KEY --> |
