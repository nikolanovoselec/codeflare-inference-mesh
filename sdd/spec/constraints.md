# Constraints

## CON-CF-001: Cloudflare-first public control plane

The public service boundary is Cloudflare Workers plus AI Gateway. Local inference nodes remain private behind Cloudflare One, Mesh, Workers VPC, and app-level bearer tokens.

## CON-CF-002: Worker runtime compatibility

Router code must run in the Cloudflare Workers runtime and use web-standard APIs. Node-specific APIs belong only in the local node-agent package.

## CON-NET-001: Mesh destination validation

The router must build node URLs from validated Mesh IP and allowed port fields. Nodes must never register arbitrary upstream URLs. Status probes must be bounded and must not send credentials, run inference, or follow redirects.

## CON-SEC-001: Separate credential classes

Client, provider, setup, node, dashboard, upstream, admin, deploy, and runtime Cloudflare tokens are separate credentials with separate storage and rotation paths.

## CON-SEC-002: No plaintext durable secrets

Durable token records avoid plaintext unless a component must recover and present that credential across its trust boundary.

## CON-SEC-003: Mesh secret custody and rotation

Mesh state, including invite tokens, is stored only AES-GCM envelope-encrypted via WebCrypto under the `MESH_STATE_KEY` Worker secret. A mesh token rotation must redistribute tokens and reform the mesh within two minutes under idle or short-stream load; model readiness restoration additionally depends on model reload time.

## CON-STATE-001: D1 is durable truth

D1 stores setup state, Cloudflare resource IDs, model profiles, aliases, nodes, direct-session affinity, and audit records. Durable Objects may cache hot state but must rebuild from D1.

## CON-RUNTIME-001: Runtime boundaries

MeshLLM (`mesh-llm`) is the only managed runtime allowed to form a private multi-node mesh or split a model over WARP CGNAT unicast. Discovery is `nostr`: public relays carry rendezvous metadata only (peer identity + Mesh IP), never inference. Inference data rides iroh, pinned to the WARP overlay by `--bind-ip <MeshIP>` + `--disable-iroh-relays` (no public relay/STUN fallback), with a Cloudflare Gateway egress policy blocking any non-`100.96.0.0/12` iroh/QUIC flow as the network-layer backstop. Direct llama.cpp (`llama-server`) profiles are allowed only as single-node cache-local sessions routed by direct session affinity; they never participate in MeshLLM split/mesh state. Direct vLLM (`vllm serve`) profiles carry the same single-node boundary, are additionally gated to Linux + NVIDIA CUDA hosts by observed capability, and bind loopback-only behind the agent proxy. Shipped profiles never enable public mesh publishing or inference egress.

## CON-MODEL-001: Stable Gateway aliases

The Gateway is bound to one stable public model id `codeflare-mesh`, carried as a shared alias by every model profile so the single active model always owns it. The router owns internal profile selection, rollout, fallback, and request rewriting, so the operator switches the underlying active model without changing the Gateway route or public model id.

## CON-REL-001: Release artifacts are verifiable

Node-agent installers download platform-specific archives with checksums, and update candidates must be checksum-verified in a protected staging directory before an operator replaces a service binary.

## CON-CI-001: CI is the verification surface

Implementation changes use behavioral tests first, then verify through GitHub Actions. Local test suites, builds, linters, and type-checks are not run in this resource-constrained container.

## CON-SDD-001: SDD and TDD stay coupled

Every implemented REQ must have behavioral tests that reference the REQ ID. Specs, documentation, tests, and source anchors move in the same change.
