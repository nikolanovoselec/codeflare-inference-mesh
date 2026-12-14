# Release And CI

This domain covers GitHub Actions checks, deploy gating, release packaging, artifact signing, and installer/update compatibility.

---

### REQ-REL-001: Pull request checks

**Intent:** Pull requests and pushes to protected integration branches must verify router, agent, packaging, and security behavior before merge or deploy.

**Applies To:** Admin

**Acceptance Criteria:**

1. PR Checks run on pull requests to `main` and `develop`, pushes to `main`, and manual dispatch. <!-- @impl: .github/workflows/ci.yml::REL001PullRequestChecks --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-001 runs PR, main-push, manual, router, agent, packaging, security, and aggregate test checks) -->
2. Router checks install dependencies from the lockfile, run behavioral tests, type-check, generate Wrangler types, and perform a Worker dry-run deploy. <!-- @impl: .github/workflows/ci.yml::REL001PullRequestChecks --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-001 runs PR, main-push, manual, router, agent, packaging, security, and aggregate test checks) -->
3. Agent checks run Go tests, Go vet, race tests, and build the agent command. <!-- @impl: .github/workflows/ci.yml::REL001PullRequestChecks --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-001 runs PR, main-push, manual, router, agent, packaging, security, and aggregate test checks) -->
4. Packaging checks build at least one agent archive, generate checksums, verify the archive hash, and run the staged binary version command. <!-- @impl: .github/workflows/ci.yml::REL001PullRequestChecks --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-001 runs PR, main-push, manual, router, agent, packaging, security, and aggregate test checks) -->
5. Security checks include lockfile npm audit covering runtime and development dependencies, Go vulnerability checks, dependency review where the event supports it, pinned workflow actions, and least-privilege workflow token permissions. <!-- @impl: .github/workflows/ci.yml::REL001PullRequestChecks --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-001 runs PR, main-push, manual, router, agent, packaging, security, and aggregate test checks) -->
6. Dependency version-update pull requests target `develop` and cover npm workspaces, the node-agent Go module, and GitHub Actions. <!-- @impl: .github/dependabot.yml::updates --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-001 opens dependency update pull requests for supported package ecosystems) -->
7. A quality check lints the repository and reports unused files, exports, and dependencies; the aggregate gate asserts its result, so a quality failure blocks the run. <!-- @impl: .github/workflows/ci.yml::REL001PullRequestChecks --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-001 runs PR, main-push, manual, router, agent, packaging, security, and aggregate test checks) -->

**Constraints:** [CON-CI-001](constraints.md#con-ci-001-ci-is-the-verification-surface), [CON-SDD-001](constraints.md#con-sdd-001-sdd-and-tdd-stay-coupled)

**Priority:** P0

**Dependencies:** None.

**Verification:** Automated test

**Status:** Implemented

---

### REQ-REL-002: Deploy workflow gating

**Intent:** Deploying the Worker and publishing node-agent artifacts changes live state, so production must follow a green main merge while integration remains manually deployable from any branch.

**Applies To:** Admin

**Acceptance Criteria:**

1. Production deploy starts automatically only after GitHub verifies a successful completed `PR Checks` run from this repository's `main` push. Repository, workflow and immutable commit identities must match the triggering event before source checkout. <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 resolves only API-validated successful same-repository main push CI) --> <!-- @impl: .github/workflows/deploy.yml::REL002AutoProductionDeploy --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 REQ-REL-005 auto-deploys production only after green main gates and allows manual integration from any branch) -->
2. Production deploy waits for exact-head `Security` and `Fuzz` workflows to complete successfully before changing Cloudflare state. <!-- @impl: .github/workflows/deploy.yml::REL002AutoProductionDeploy --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 REQ-REL-005 auto-deploys production only after green main gates and allows manual integration from any branch) -->
3. Manual production deploy refuses to run unless the selected ref is `main`. <!-- @impl: packages/router-worker/scripts/resolve-deploy-settings.mjs::DEPLOY_SETTINGS_ANCHORS --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 REQ-REL-005 auto-deploys production only after green main gates and allows manual integration from any branch) -->
4. Manual integration deploy can run from any branch and targets the integration Worker and D1 database. <!-- @impl: packages/router-worker/scripts/resolve-deploy-settings.mjs::DEPLOY_SETTINGS_ANCHORS --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 REQ-REL-005 auto-deploys production only after green main gates and allows manual integration from any branch) -->
5. Manual deploys use the immutable dispatch commit and require the latest eligible, same-repository, exact-head PR Checks run to succeed: push or manual checks on main; pull-request or manual checks on other branches. <!-- @impl: .github/workflows/deploy.yml::REL002ManualIntegrationDeploy --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 pins manual integration and production to immutable dispatch SHA with latest eligible exact-head CI) -->

**Constraints:** [CON-CI-001](constraints.md#con-ci-001-ci-is-the-verification-surface), [CON-CF-001](constraints.md#con-cf-001-cloudflare-first-public-control-plane)

**Priority:** P1

**Dependencies:** [REQ-REL-001](#req-rel-001-pull-request-checks), [REQ-SCH-001](state-scheduling.md#req-sch-001-durable-router-state)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-REL-005: Deploy execution safety

**Intent:** Once deploy is authorized, the workflow must repeat critical checks and write deploy-time settings without requiring the final custom URL before setup.

**Applies To:** Admin

**Acceptance Criteria:**

1. Deploy repeats critical router and agent checks after lockfile dependency install and before changing Cloudflare state. <!-- @impl: .github/workflows/deploy.yml::REL002ManualIntegrationDeploy --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 REQ-REL-005 auto-deploys production only after green main gates and allows manual integration from any branch) -->
2. Deploy creates or resolves the target D1 database and applies D1 migrations before Worker deployment. <!-- @impl: .github/workflows/deploy.yml::REL002ManualIntegrationDeploy --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-005 extracts Wrangler D1 create IDs and fails closed when the ID is absent) -->
3. Deploy accepts an absent bootstrap Worker URL, but rejects any explicitly supplied Worker URL that is not an HTTPS origin without credentials, path, query, fragment, or invalid hostname labels. <!-- @impl: packages/router-worker/scripts/resolve-deploy-settings.mjs::DEPLOY_SETTINGS_ANCHORS --> <!-- @impl: .github/workflows/deploy.yml::REL002ManualIntegrationDeploy --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 REQ-REL-005 auto-deploys production only after green main gates and allows manual integration from any branch) -->
4. Deploy writes a summary containing the validated immutable commit ref, Worker, release tag, environment, and artifacts. <!-- @impl: .github/workflows/deploy.yml::REL002ManualIntegrationDeploy --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-002 REQ-REL-005 auto-deploys production only after green main gates and allows manual integration from any branch) -->
5. Integration resolves its Worker URL from explicit input, its environment-specific value, or its own workers.dev origin when the account subdomain is configured; it never inherits the generic production URL. <!-- @impl: packages/router-worker/scripts/resolve-deploy-settings.mjs::DEPLOY_SETTINGS_ANCHORS --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-005 keeps integration off the generic production origin and requires immutable deploy provenance) -->

**Constraints:** [CON-CI-001](constraints.md#con-ci-001-ci-is-the-verification-surface), [CON-CF-001](constraints.md#con-cf-001-cloudflare-first-public-control-plane)

**Priority:** P1

**Dependencies:** [REQ-REL-002](#req-rel-002-deploy-workflow-gating), [REQ-SCH-001](state-scheduling.md#req-sch-001-durable-router-state)

**Verification:** Automated test

**Status:** Implemented

---

### REQ-REL-003: Node-agent release artifacts

**Intent:** The node-agent installer and updater require verifiable platform artifacts. Deploy publishes release checksums and, when signing is configured, a signature for out-of-band verification.

**Applies To:** Node Operator

**Acceptance Criteria:**

1. Deploy builds agent archives for linux/amd64, linux/arm64, windows/amd64, and darwin/arm64 with CGO disabled so the linux binaries link statically and run across glibc distributions, and publishes no darwin/amd64 archive. <!-- @impl: .github/workflows/deploy.yml::REL003ReleaseArtifacts --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 builds cross-platform release assets, manifest, optional signature, and GitHub Release) -->
2. Deploy uploads only archive files that are covered by the checksums file. <!-- @impl: .github/workflows/deploy.yml::REL003ReleaseArtifacts --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 builds cross-platform release assets, manifest, optional signature, and GitHub Release) -->
3. Deploy signs the checksums file when signing is configured. <!-- @impl: .github/workflows/deploy.yml::REL003ReleaseArtifacts --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 builds cross-platform release assets, manifest, optional signature, and GitHub Release) -->
4. Deploy uploads a manifest with version, channel, validated commit, publish time, and artifact metadata. The tag identifies that commit. Before stable publication, stop if the exact remote tag is missing or does not point directly to that commit. <!-- @impl: .github/workflows/deploy.yml::REL003ReleaseArtifacts --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 builds cross-platform release assets, manifest, optional signature, and GitHub Release) --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 refuses stable staging collisions and publishes a fresh tag as a prerelease) -->
5. Both environments reserve fresh stable semantic tags at the validated commit after checks and before remote D1 or secret writes. Occupied tags stop the run. <!-- @impl: .github/workflows/deploy.yml::REL003ReleaseArtifacts --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 builds cross-platform release assets, manifest, optional signature, and GitHub Release) --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 refuses stable staging collisions and publishes a fresh tag as a prerelease) -->
6. Integration publishes prereleases with dev tags by default. Manual staging with an explicit stable tag creates a fresh ref at the validated commit and publishes a prerelease for separate promotion, without changing the deploy target or Production gates. <!-- @impl: .github/workflows/deploy.yml::REL003ReleaseArtifacts --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 builds cross-platform release assets, manifest, optional signature, and GitHub Release) --> <!-- @impl: packages/router-worker/scripts/resolve-deploy-settings.mjs::manual integration deploy settings --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 stages an explicit stable tag for Integration without targeting Production) --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 refuses stable staging collisions and publishes a fresh tag as a prerelease) -->
7. Deploy injects the selected release tag into the Worker so installer scripts download agent archives from that exact release instead of GitHub `latest`. <!-- @impl: .github/workflows/deploy.yml::REL003ReleaseArtifacts --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-003 builds cross-platform release assets, manifest, optional signature, and GitHub Release) -->

**Constraints:** [CON-REL-001](constraints.md#con-rel-001-release-artifacts-are-verifiable), [CON-CI-001](constraints.md#con-ci-001-ci-is-the-verification-surface)

**Priority:** P1

**Dependencies:** [REQ-REL-002](#req-rel-002-deploy-workflow-gating)

**Verification:** Automated: [Deployment workflow tests](../../packages/router-worker/src/workflows.test.ts)

**Status:** Implemented

---

### REQ-REL-004: Security workflows

**Intent:** Security analysis should be separate from deploy so scheduled and pull-request checks can run without production write credentials.

**Applies To:** Admin

**Acceptance Criteria:**

1. CodeQL is defined for JavaScript/TypeScript and Go and runs where GitHub code scanning is available. <!-- @impl: .github/workflows/security.yml::REL004SecurityWorkflows --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-004 enables Security and Fuzz gates with stable aggregate checks and explicit timeouts) -->
2. Fuzz workflows run bounded router and agent fuzz targets on pull requests, pushes to `main`, manual dispatch, and a weekly schedule. <!-- @impl: .github/workflows/fuzz.yml::REL004FuzzWorkflows --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-004 enables Security and Fuzz gates with stable aggregate checks and explicit timeouts) -->
3. Optional Scorecard runs with minimal permissions and no production write secrets on the default branch where SARIF upload is available. <!-- @impl: .github/workflows/security.yml::REL004SecurityWorkflows --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-004 enables Security and Fuzz gates with stable aggregate checks and explicit timeouts) -->
4. Workflow safety checks require the checkout-free read-only resolver and dependent exact validated-SHA checkout with persisted credentials disabled, and reject direct workflow-run head checkout, floating runner/action pins, floating reusable-workflow refs, and major-only core action pins. <!-- @impl: packages/router-worker/scripts/workflow-safety.mjs::validateWorkflowSafety --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-004 rejects unsafe workflow_run checkout, floating actions, reusable workflows, and floating runners) -->
5. Security workflows define explicit timeouts. <!-- @impl: .github/workflows/security.yml::REL004SecurityWorkflows --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-004 enables Security and Fuzz gates with stable aggregate checks and explicit timeouts) -->
6. Security workflows do not deploy or publish release artifacts. <!-- @impl: .github/workflows/security.yml::REL004SecurityWorkflows --> <!-- @test: packages/router-worker/src/workflows.test.ts (REQ-REL-004 enables Security and Fuzz gates with stable aggregate checks and explicit timeouts) -->

**Constraints:** [CON-CI-001](constraints.md#con-ci-001-ci-is-the-verification-surface), [CON-SEC-001](constraints.md#con-sec-001-separate-credential-classes)

**Priority:** P2

**Dependencies:** [REQ-REL-001](#req-rel-001-pull-request-checks)

**Verification:** Automated test

**Status:** Implemented

---

## Related documentation

- [documentation/lanes/deployment.md](../../documentation/lanes/deployment.md)
- [documentation/lanes/security.md](../../documentation/lanes/security.md)
- [documentation/lanes/troubleshooting.md](../../documentation/lanes/troubleshooting.md)
