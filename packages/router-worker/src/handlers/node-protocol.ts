/** The machine protocol: how an agent claims a slot, reports in, and leaves. */
import { activeMeshllmRepository, desiredRuntimeVersions } from '../runtime-versions'
import { isStrataReleaseTag } from '../strata-releases'
import { applyHeartbeatMeshState, meshBootstrapFor, type MeshBootstrapCandidate } from '../mesh-state'
import { applyNodeVramOverride } from '../profile-config'
import { authenticateTokenByNode } from '../auth-gates'
import { bearerToken, createTokenRecord, generateBearerToken, hashToken, verifyPlainOrHashed } from '../auth'
import { membershipGeneration, RUNTIME_KINDS } from '../types'
import type { ClaimRequest, HeartbeatRequest, ModelProfile, NodeDirectiveSnapshot, NodeRecord, RouterEnv, Store } from '../types'
import { desiredAgentVersion } from '../agent-versions'
import { isSafeMeshTarget } from '../scheduler'
import { json, readJson } from '../http'
import { nodeMeshId, profileMeshId } from '../profiles'
import { resolveUpstreamToken } from '../inference'
import type { RouterDeps } from '../deps'

/**
 * Enrol an agent. `setupTokenId` is the enrollment token the route's gate already verified;
 * claiming spends it, so it is revoked below rather than re-verified here.
 */
export async function handleNodeClaim(request: Request, deps: RouterDeps, requestId: string, now: number, setupTokenId: string): Promise<Response> {
  const body = await readJson<ClaimRequest>(request)
  const validation = validateClaim(body, deps.env)
  if (validation.length > 0) return json({ error: 'invalid_claim', fields: validation }, 400, requestId)
  const nodeToken = generateBearerToken('node')
  const upstreamToken = await getOrCreateUpstreamToken(deps)
  const nodeId = stableNodeId(body.displayName, body.meshIp)
  const nodeRecord = {
    id: nodeId,
    [membershipGeneration]: crypto.randomUUID(),
    displayName: body.displayName,
    meshIp: body.meshIp,
    inferencePort: body.inferencePort,
    localDashboardPort: 17777,
    status: 'online' as const,
    publicModels: body.publicModels,
    activeProfileIds: body.activeProfileIds,
    capacity: body.capacity,
    inFlight: 0,
    lastSeenAt: now,
    runtime: 'meshllm' as const,
    nodeTokenVerifier: await hashToken(nodeToken),
    upstreamTokenVerifier: await hashToken(upstreamToken)
  }
  await deps.store.upsertNode(nodeRecord)
  await deps.store.putToken(await createTokenRecord('node', nodeToken, now, nodeId))
  await deps.store.revokeToken('setup', setupTokenId, now)
  await deps.store.appendAudit({ id: requestId, type: 'node_claimed', at: now, actor: 'setup', target: nodeId, detail: { displayName: body.displayName } })
  const desiredVersion = await desiredAgentVersion(deps.store)
  const desiredRuntimeVersions = await desiredRuntimeVersionsPayload(deps)
  const meshProfile = selectedMeshProfile(await deps.store.listProfiles(), nodeRecord, body.activeProfileIds)
  const candidate = meshProfile ? await meshBootstrapFor(deps.store, deps.env, nodeRecord, meshProfile, now) : undefined
  const snapshot = await deps.store.readNodeDirectives(nodeId, now, undefined, candidate)
  const bootstrap = snapshot.node?.nodeTokenVerifier === nodeRecord.nodeTokenVerifier ? currentBootstrap(snapshot, nodeRecord, candidate) : undefined
  // A setup token is not a heartbeat credential. Only serialize the non-secret
  // create/wait projection, even if the new enrollment could already join.
  const meshBootstrap = bootstrap ? { action: bootstrap.action === 'create' ? 'create' : 'wait', rotation: bootstrap.rotation } : undefined
  return json({
    nodeId,
    nodeToken,
    upstreamToken,
    // A node only ever receives its own machine group's profiles (REQ-SCH-006);
    // a fresh claim joins the default mesh.
    profiles: meshProfilesFor(snapshot.profiles, nodeRecord),
    desiredRuntimeVersions,
    ...(meshBootstrap !== undefined ? { meshBootstrap } : {}),
    ...(desiredVersion !== undefined ? { desiredAgentVersion: desiredVersion } : {})
  }, 201, requestId)
}

export async function handleNodeHeartbeat(request: Request, deps: RouterDeps, requestId: string, now: number): Promise<Response> {
  const body = await readJson<HeartbeatRequest>(request)
  const validation = validateHeartbeat(body, deps.env)
  if (validation.length > 0) return json({ error: 'invalid_heartbeat', fields: validation }, 400, requestId)
  const node = await deps.store.getNode(body.nodeId)
  if (!node) return json({ error: 'unknown_node' }, 404, requestId)
  if (node.status === 'revoked') return json({ error: 'node_revoked' }, 403, requestId)
  const presented = bearerToken(request)
  const legacy = node.nodeTokenVerifier ? undefined : await authenticateTokenByNode(request, deps.store, 'node', body.nodeId, now)
  const legacyCredential = legacy && { id: legacy.id, verifier: legacy.verifier, createdAt: legacy.createdAt }
  if (!(node.nodeTokenVerifier ? await verifyPlainOrHashed(node.nodeTokenVerifier, presented) : legacyCredential)) {
    return json({ error: 'unauthorized' }, 401, requestId)
  }
  const generation = node[membershipGeneration]
  const next = await deps.store.updateNodeHeartbeat({
    id: body.nodeId,
    displayName: body.displayName,
    meshIp: body.meshIp,
    inferencePort: body.inferencePort,
    localDashboardPort: body.localDashboardPort,
    status: body.status,
    publicModels: body.publicModels,
    activeProfileIds: body.activeProfileIds,
    capacity: body.capacity,
    lastSeenAt: now,
    runtime: body.runtime,
    ...(body.runtimeModel !== undefined ? { runtimeModel: body.runtimeModel } : {}),
    ...(body.agentVersion !== undefined ? { agentVersion: body.agentVersion } : {}),
    ...(body.metrics !== undefined ? { metrics: body.metrics } : {}),
    ...(body.reloadNonce !== undefined ? { reloadNonceEcho: body.reloadNonce } : {})
  }, node.nodeTokenVerifier, generation, legacyCredential)
  if (!next) return rejectedNodeWrite(deps.store, body.nodeId, requestId)
  // Legacy telemetry and lease updates can cross a membership change, but
  // publishing a MeshLLM invite still requires the authenticated membership.
  if (next[membershipGeneration] === generation && next.deactivated !== true && next.runtime === 'meshllm') {
    await applyHeartbeatMeshState(deps.store, deps.env, next, body, now, legacyCredential)
  }
  const desiredVersion = await desiredAgentVersion(deps.store)
  const desiredRuntimeVersions = await desiredRuntimeVersionsPayload(deps)
  let candidate: MeshBootstrapCandidate | undefined
  if (next[membershipGeneration] === generation && next.deactivated !== true && next.status === 'online' && next.runtime === 'meshllm') {
    const profile = selectedMeshProfile(await deps.store.listProfiles(), next, next.activeProfileIds)
    if (profile) candidate = await meshBootstrapFor(deps.store, deps.env, next, profile, now, legacyCredential)
  }
  // No awaits after this coherent snapshot: neither publication nor candidate selection
  // authorizes delivery, and peer withdrawal does not require successful cleanup.
  const snapshot = await deps.store.readNodeDirectives(node.id, now, legacyCredential, candidate)
  const { node: current, profiles } = snapshot
  if (!current) return json({ error: 'unknown_node' }, 404, requestId)
  if (current.status === 'revoked') return json({ error: 'node_revoked' }, 403, requestId)
  if (!snapshot.legacyCredentialCurrent || current.nodeTokenVerifier !== node.nodeTokenVerifier) return json({ error: 'unauthorized' }, 401, requestId)
  const meshBootstrap = currentBootstrap(snapshot, node, candidate)
  const deactivated = current.deactivated === true
  // Distribution is mesh-scoped (REQ-SCH-006); tainted nodes receive no work (REQ-ADM-030).
  const desiredProfiles = deactivated ? [] : applyNodeVramOverride(meshProfilesFor(profiles, current), current.maxVramGbOverride)
  return json({
    ok: true,
    desiredProfiles,
    desiredRuntimeVersions,
    ...(deactivated ? { deactivated: true } : {}),
    ...(meshBootstrap !== undefined ? { meshBootstrap } : {}),
    ...(desiredVersion !== undefined ? { desiredAgentVersion: desiredVersion } : {}),
    ...(!deactivated && current.reloadNonce ? { reloadNonce: current.reloadNonce } : {})
  }, 200, requestId)
}

function currentBootstrap(snapshot: NodeDirectiveSnapshot, authenticated: NodeRecord, candidate: MeshBootstrapCandidate | undefined) {
  const { node, profiles, bootstrapCurrent } = snapshot
  if (!candidate || !bootstrapCurrent || !node || node[membershipGeneration] !== authenticated[membershipGeneration] ||
    node.deactivated === true || node.status !== 'online' || node.runtime !== 'meshllm') return undefined
  return selectedMeshProfile(profiles, node, node.activeProfileIds)?.id === candidate.profile.id ? candidate.bootstrap : undefined
}

// Only profiles in the node's own machine group qualify (REQ-SCH-006): after a mesh
// reassignment the node still self-reports its old profile ids for a tick, and an
// ungated pick would hand it a bootstrap (and re-add its token) for the old mesh.
function selectedMeshProfile(catalog: readonly ModelProfile[], node: NodeRecord, activeProfileIds: readonly string[]): ModelProfile | undefined {
  const profiles = meshProfilesFor(catalog, node)
  for (const profileId of activeProfileIds) {
    const profile = profiles.find((item) => item.id === profileId)
    if (profile?.active && profile.runtime === 'meshllm') return profile
  }
  return undefined
}

function meshProfilesFor(profiles: readonly ModelProfile[], node: NodeRecord): readonly ModelProfile[] {
  return profiles.filter((profile) => profileMeshId(profile) === nodeMeshId(node))
}

// The desired-runtime-versions payload the fleet follows, carrying meshllmRepository
// only when the active binary source is the fork — an official choice drops the field
// so agents reset to upstream. REQ-NODE-014.
export async function desiredRuntimeVersionsPayload(deps: RouterDeps): Promise<Record<string, unknown>> {
  const versions = await desiredRuntimeVersions(deps.store)
  const meshllmRepository = await activeMeshllmRepository(deps.env, deps.store)
  return { ...versions, ...(meshllmRepository ? { meshllmRepository } : {}) }
}

export async function handleNodeUnregister(request: Request, deps: RouterDeps, requestId: string, now: number): Promise<Response> {
  const body = await readJson<{ nodeId?: string }>(request)
  if (!body?.nodeId) return json({ error: 'invalid_unregister' }, 400, requestId)
  const node = await deps.store.getNode(body.nodeId)
  if (!node) return json({ error: 'unknown_node' }, 404, requestId)
  if (node.status === 'revoked') return json({ error: 'node_revoked' }, 403, requestId)
  const presented = bearerToken(request)
  const tokenOk = node.nodeTokenVerifier ? await verifyPlainOrHashed(node.nodeTokenVerifier, presented) : Boolean(await authenticateTokenByNode(request, deps.store, 'node', body.nodeId, now))
  if (!tokenOk) return json({ error: 'unauthorized' }, 401, requestId)
  if (!await deps.store.unregisterNode(body.nodeId, now, node.nodeTokenVerifier)) return rejectedNodeWrite(deps.store, body.nodeId, requestId)
  await deps.store.appendAudit({ id: requestId, type: 'node_unregistered', at: now, actor: 'node', target: body.nodeId, detail: {} })
  return json({ ok: true }, 200, requestId)
}

// The row could disappear, be revoked, or be replaced after authentication.
async function rejectedNodeWrite(store: Store, nodeId: string, requestId: string): Promise<Response> {
  const node = await store.getNode(nodeId)
  if (!node) return json({ error: 'unknown_node' }, 404, requestId)
  if (node.status === 'revoked') return json({ error: 'node_revoked' }, 403, requestId)
  return json({ error: 'unauthorized' }, 401, requestId)
}

async function getOrCreateUpstreamToken(deps: RouterDeps): Promise<string> {
  const existing = await resolveUpstreamToken(deps)
  if (existing) return existing
  const token = generateBearerToken('upstream')
  await deps.store.putConfig('node_upstream_token', token)
  return token
}

function validateClaim(body: ClaimRequest | undefined, env: Pick<RouterEnv, 'MESH_ALLOWED_CIDRS' | 'MESH_ALLOWED_PORTS'> = {}): string[] {
  if (!body) return ['displayName', 'meshIp', 'inferencePort', 'publicModels', 'activeProfileIds', 'capacity']
  const errors: string[] = []
  if (typeof body.displayName !== 'string' || body.displayName.length === 0) errors.push('displayName')
  if (typeof body.meshIp !== 'string' || body.meshIp.length === 0) errors.push('meshIp')
  if (!Number.isInteger(body.inferencePort)) errors.push('inferencePort')
  if (typeof body.meshIp === 'string' && body.meshIp && Number.isInteger(body.inferencePort) && !isSafeMeshTarget(body.meshIp, body.inferencePort, env)) errors.push('meshTarget')
  if (!Array.isArray(body.publicModels) || !body.publicModels.every((item) => typeof item === 'string' && item.length > 0)) errors.push('publicModels')
  if (!Array.isArray(body.activeProfileIds) || !body.activeProfileIds.every((item) => typeof item === 'string' && item.length > 0)) errors.push('activeProfileIds')
  if (!Number.isInteger(body.capacity) || body.capacity < 1) errors.push('capacity')
  return errors
}

function validateHeartbeat(body: HeartbeatRequest | undefined, env: Pick<RouterEnv, 'MESH_ALLOWED_CIDRS' | 'MESH_ALLOWED_PORTS'> = {}): string[] {
  if (!body) return ['nodeId']
  const errors: string[] = []
  if (typeof body.nodeId !== 'string' || body.nodeId.length === 0) errors.push('nodeId')
  if (typeof body.displayName !== 'string' || body.displayName.length === 0) errors.push('displayName')
  if (typeof body.meshIp !== 'string' || body.meshIp.length === 0) errors.push('meshIp')
  if (!Number.isInteger(body.inferencePort)) errors.push('inferencePort')
  if (typeof body.meshIp === 'string' && body.meshIp && Number.isInteger(body.inferencePort) && !isSafeMeshTarget(body.meshIp, body.inferencePort, env)) errors.push('meshTarget')
  if (!Number.isInteger(body.localDashboardPort) || body.localDashboardPort < 1 || body.localDashboardPort > 65535) errors.push('localDashboardPort')
  if (!['online', 'offline', 'draining'].includes(body.status)) errors.push('status')
  if (!Array.isArray(body.publicModels) || !body.publicModels.every((item) => typeof item === 'string' && item.length > 0)) errors.push('publicModels')
  if (!Array.isArray(body.activeProfileIds) || !body.activeProfileIds.every((item) => typeof item === 'string' && item.length > 0)) errors.push('activeProfileIds')
  if (!Number.isInteger(body.capacity) || body.capacity < 1) errors.push('capacity')
  if (!Number.isInteger(body.inFlight) || body.inFlight < 0) errors.push('inFlight')
  if (!(RUNTIME_KINDS as readonly string[]).includes(body.runtime)) errors.push('runtime')
  if (body.runtimeModel !== undefined && typeof body.runtimeModel !== 'string') errors.push('runtimeModel')
  if (body.agentVersion !== undefined && typeof body.agentVersion !== 'string') errors.push('agentVersion')
  if (body.reloadNonce !== undefined && typeof body.reloadNonce !== 'string') errors.push('reloadNonce')
  if (body.metrics !== undefined && !validNodeMetrics(body.metrics)) errors.push('metrics')
  return errors
}

function validNodeMetrics(metrics: unknown): boolean {
  if (!metrics || typeof metrics !== 'object' || Array.isArray(metrics)) return false
  const value = metrics as Record<string, unknown>
  if (typeof value.runtimeState !== 'string' || value.runtimeState.length === 0) return false
  if (typeof value.activeRequests !== 'number' || !Number.isInteger(value.activeRequests) || value.activeRequests < 0) return false
  if (value.runtimeKind !== undefined && !(RUNTIME_KINDS as readonly string[]).includes(String(value.runtimeKind))) return false
  if (value.apiReady !== undefined && typeof value.apiReady !== 'boolean') return false
  if (value.consoleReady !== undefined && typeof value.consoleReady !== 'boolean') return false
  if (value.readyModels !== undefined && (!Array.isArray(value.readyModels) || !value.readyModels.every((item) => typeof item === 'string'))) return false
  if (value.strataReleaseVersion !== undefined && !isStrataReleaseTag(value.strataReleaseVersion)) return false
  for (const key of ['strataControlVersion', 'strataEngineVersion']) {
    const version = value[key]
    if (version !== undefined && (typeof version !== 'string' || version.length === 0 || version.length > 128)) return false
  }
  const failedProfileId = value.strataFailedProfileId
  const failedVersion = value.strataFailedProfileVersion
  if (failedProfileId !== undefined || failedVersion !== undefined) {
    if (typeof failedProfileId !== 'string' || failedProfileId.length === 0 ||
      typeof failedVersion !== 'number' || !Number.isSafeInteger(failedVersion) || failedVersion <= 0) return false
  }
  if (value.strataRecovery !== undefined && (value.runtimeKind !== 'strata' || !['unloaded', 'restarting', 'recovered', 'failed'].some((state) => state === value.strataRecovery))) return false
  if (value.strataPlacement !== undefined || value.strataDecodeSamples !== undefined) {
    if (value.runtimeKind !== 'strata' || value.runtimeState !== 'ready' || value.apiReady !== true ||
      typeof value.loadedProfileId !== 'string' || value.loadedProfileId.length === 0 ||
      typeof value.loadedProfileVersion !== 'number' || !Number.isSafeInteger(value.loadedProfileVersion) || value.loadedProfileVersion <= 0) return false
    if (value.strataPlacement !== undefined && !validStrataPlacement(value.strataPlacement)) return false
    if (value.strataDecodeSamples !== undefined && !validStrataDecodeSamples(value.strataDecodeSamples)) return false
  }
  const context = value.strataContextWindow
  if (context !== undefined && (typeof context !== 'number' || !Number.isSafeInteger(context) || context <= 0)) return false
  if (value.strataDrafting !== undefined && !['off', 'mtp', 'dflash2'].some((mode) => mode === value.strataDrafting)) return false
  if (value.strataVision !== undefined && !['off', 'cpu', 'gpu'].some((mode) => mode === value.strataVision)) return false
  for (const key of ['gpuMemoryUsedMiB', 'gpuMemoryTotalMiB', 'activeRequests', 'tokensPerSecond', 'promptTokensPerSecond', 'generationTokensPerSecond', 'peerCount', 'stageCount', 'meshMaxVramGb', 'ctxSize', 'parallel', 'cacheReuse', 'slotCount', 'activeSlots', 'cachedTokensLast']) {
    const raw = value[key]
    // parallel -1 is the profile editor's own Auto slot-planning sentinel (REQ-RUN-013); a node
    // echoing it back is valid telemetry, and rejecting it froze Auto-parallel nodes into a
    // phantom Offline (every heartbeat 400'd while llama-server ran fine locally).
    if (raw !== undefined && (typeof raw !== 'number' || !Number.isFinite(raw) || (raw < 0 && !(key === 'parallel' && raw === -1)))) return false
  }
  return true
}

function validStrataPlacement(raw: unknown): boolean {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return false
  const p = raw as Record<string, unknown>
  const fields = ['vramExperts', 'nonVramExperts', 'pinnedRamExperts', 'ssdExperts', 'effectiveReserveMib']
  const count = (n: unknown): n is number => typeof n === 'number' && Number.isSafeInteger(n) && n >= 0
  const entries = Object.entries(p)
  if (entries.length === 0 || !entries.every(([key, n]) => fields.includes(key) && count(n))) return false
  if (p.pinnedRamExperts !== undefined) return count(p.nonVramExperts) && count(p.ssdExperts) && count(p.pinnedRamExperts) && p.pinnedRamExperts === p.nonVramExperts - p.ssdExperts
  return !count(p.nonVramExperts) || !count(p.ssdExperts) || p.ssdExperts <= p.nonVramExperts
}

export function validStrataDecodeSamples(raw: unknown): boolean {
  if (!Array.isArray(raw) || raw.length < 1 || raw.length > 12) return false
  let previous = 0
  for (const item of raw as unknown[]) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) return false
    const sample = item as Record<string, unknown>
    const at = sample.observedAt
    if (typeof at !== 'number' || !Number.isSafeInteger(at) || at <= previous) return false
    const readings = Object.entries(sample).filter(([key]) => key !== 'observedAt')
    if (readings.length === 0 || !readings.every(([key, n]) =>
      typeof n === 'number' && Number.isFinite(n) && n >= 0 &&
      (key === 'gpuUtilPercent' ? n <= 100 : key === 'gpuPcieRxMiBPerSecond' || key === 'hostDiskReadMiBPerSecond'))) return false
    previous = at
  }
  return true
}

function stableNodeId(displayName: string, meshIp: string): string {
  return `${displayName.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '')}-${meshIp.replace(/\./g, '-')}`
}
