import { bearerToken, verifyPlainOrHashed, verifyToken } from './auth'
import { InvalidJsonBodyError } from './errors'
import { decryptJson, encryptJson, importMeshStateKey, type EncryptedEnvelope } from './mesh-crypto'
import { nodeMeshId, profileMeshId } from './profiles'
import { membershipGeneration } from './types'
import type { AuditEvent, DepartedMembership, HeartbeatRequest, LegacyNodeCredential, MeshBootstrap, MeshBootstrapFence, MeshStateReporter, ModelProfile, NodeRecord, RouterEnv, SplitReadinessReport, StageAssignment, Store } from './types'

export type MeshStateEnv = Pick<Partial<RouterEnv>, 'REGISTRY' | 'MESH_STATE_KEY' | 'ADMIN_TOKEN'>

const HEARTBEAT_INTERVAL_MS = 15_000
const SEED_TOKEN_DEADLINE_MS = 4 * HEARTBEAT_INTERVAL_MS
const SEED_FRESHNESS_MS = 45_000
const TOKEN_OFFLINE_TTL_MS = 24 * 60 * 60 * 1000
const MESH_STATE_KEY_MISSING = 'mesh_state_key_missing'
const JSON_HEADERS = { 'content-type': 'application/json; charset=utf-8' }

export interface MeshTokenEntry {
  readonly nodeId: string
  readonly token: string
  readonly updatedAt: number
  readonly generation?: string
}

export interface MeshStateRecord {
  readonly rotation: number
  readonly meshId: string | null
  readonly seedNodeId: string | null
  readonly seedElectedAt: number | null
  readonly seedGeneration?: string
  readonly tokens: readonly MeshTokenEntry[]
}

export interface MeshHealthEntry {
  profileId: string
  meshId?: string
  rotation: number
  seedNodeId?: string
  coordinatorNodeId?: string
  peerNodeIds: readonly string[]
  readyModels: readonly string[]
  stageAssignments?: readonly StageAssignment[]
  splitReadiness?: SplitReadinessReport
  failedNodeIds: readonly string[]
  /** Member nodes tainted deactivated (REQ-ADM-030): enrolled but running no model. */
  deactivatedNodeIds: readonly string[]
  /** The profile's own active state; an inactive profile is never "ready" however
   *  much stale mesh state it still carries (REQ-OBS-007). */
  active: boolean
  tokenCount: number
  secretAgeMs?: number
  lastError?: string
}

export async function handleMeshRotate(request: Request, store: Store, env: MeshStateEnv, now: number, preauthorizedActor?: string): Promise<Response> {
  if (!preauthorizedActor && !(await adminAuthorized(request, store, env, now))) return meshJson({ error: 'unauthorized' }, 401)
  const profileId = await rotateProfileId(request)
  if (!profileId) return meshJson({ error: 'invalid_rotate' }, 400)
  const key = await meshKeyFor(env)
  if (!key) return meshJson({ error: MESH_STATE_KEY_MISSING }, 500)
  const profile = (await store.listProfiles()).find((item) => item.id === profileId)
  if (!profile) return meshJson({ error: 'unknown_profile' }, 404)
  let snapshot = await loadMeshStateSnapshot(store, key, profileId)
  let next = emptyMeshState(snapshot.stored.rotation + 1)
  while (!await saveMeshStateIfCurrent(store, key, profileId, next, snapshot.envelope)) {
    snapshot = await loadMeshStateSnapshot(store, key, profileId)
    next = emptyMeshState(snapshot.stored.rotation + 1)
  }
  await appendMeshAudit(store, 'mesh_token_rotated', preauthorizedActor ?? 'admin', profileId, now, {
    profileId,
    rotation: next.rotation,
    ...(snapshot.stored.meshId !== null ? { meshId: snapshot.stored.meshId } : {})
  })
  return meshJson({ ok: true, profileId, rotation: next.rotation }, 200)
}

/** Returns false when the report lost the publication comparison. */
export async function applyHeartbeatMeshState(store: Store, env: MeshStateEnv, node: NodeRecord, heartbeat: HeartbeatRequest, now: number, legacyCredential?: LegacyNodeCredential): Promise<boolean> {
  const key = await meshKeyFor(env)
  if (!key || node.status === 'revoked' || node.deactivated === true) return true
  const profile = selectedMeshProfile(await store.listProfiles(), node, heartbeat.activeProfileIds)
  if (!profile) return true
  const { stored, envelope } = await loadMeshStateSnapshot(store, key, profile.id)
  const pruned = await pruneMeshMembers(store, stored, profile, now, true)
  const swept = sweepMeshState(pruned.state, now)
  const reported = heartbeat.meshToken !== undefined ? upsertToken(swept, node, heartbeat.meshToken, now) : swept
  const next = captureMeshId(reported, node.id, heartbeat.meshId)
  if (next === stored) return true
  if (!await saveMeshStateIfCurrent(store, key, profile.id, next, envelope, { ...node, meshId: nodeMeshId(node), ...(legacyCredential && { legacyCredential }) })) return false
  for (const event of meshPruneAudits(profile.id, now, stored, pruned, swept)) await store.appendAudit(event)
  if (next !== swept) {
    await appendMeshAudit(store, 'mesh_state_stored', 'system', profile.id, now, {
      profileId: profile.id,
      nodeId: node.id,
      rotation: next.rotation,
      ...(next.meshId !== null ? { meshId: next.meshId } : {})
    })
  }
  return true
}

export interface MeshBootstrapCandidate extends MeshBootstrapFence {
  readonly bootstrap: MeshBootstrap
}

export async function meshBootstrapFor(store: Store, env: MeshStateEnv, node: NodeRecord, profile: ModelProfile, now: number, legacyCredential?: LegacyNodeCredential): Promise<MeshBootstrapCandidate | undefined> {
  const key = await meshKeyFor(env)
  if (!key) return undefined
  if (node.status !== 'online' || node.deactivated === true || node.runtime !== 'meshllm' || !profile.active || !node.activeProfileIds.includes(profile.id)) return undefined
  let snapshot = await bootstrapState(store, key, profile, now)
  // A leftover self-token must not block election or become the node's join target.
  if (snapshot.state.tokens.every((entry) => entry.nodeId === node.id) && snapshot.state.seedNodeId === null && isSeedEligible(node, profile, now)) {
    await runElection(store, env, profile.id, node, now, legacyCredential)
    snapshot = await bootstrapState(store, key, profile, now)
  }
  const { state, envelope } = snapshot
  const bootstrap = bootstrapFromState(state, node.id)
  const members: MeshBootstrapFence['members'][number][] = bootstrap.action === 'join' ? state.tokens
    .filter((entry) => entry.nodeId !== node.id)
    .map(({ nodeId, generation }) => ({ nodeId, generation })) : []
  // A seed can account for the selected mesh ID or for a create/wait decision.
  if (state.seedNodeId !== null) members.push({ nodeId: state.seedNodeId, generation: state.seedGeneration })
  return { bootstrap, profile, envelope, members }
}

async function bootstrapState(store: Store, key: CryptoKey, profile: ModelProfile, now: number) {
  const { stored, envelope } = await loadMeshStateSnapshot(store, key, profile.id)
  return { state: sweepMeshState((await pruneMeshMembers(store, stored, profile, now)).state, now), envelope }
}

export async function meshHealth(store: Store, env: MeshStateEnv, profiles: readonly ModelProfile[], nodes: readonly NodeRecord[], now: number): Promise<readonly MeshHealthEntry[]> {
  const meshProfiles = profiles.filter((profile) => profile.runtime === 'meshllm')
  const key = await meshKeyFor(env)
  const entries: MeshHealthEntry[] = []
  for (const profile of meshProfiles) {
    if (!key) {
      entries.push({ profileId: profile.id, rotation: 0, peerNodeIds: [], readyModels: [], failedNodeIds: [], deactivatedNodeIds: [], active: profile.active, tokenCount: 0, lastError: MESH_STATE_KEY_MISSING })
      continue
    }
    const state = sweepMeshState((await loadMeshState(store, key, profile.id)) ?? emptyMeshState(0), now)
    entries.push(healthEntry(profile, state, nodes, now))
  }
  return entries
}

/** Returns false when no key is available to attempt the exact cleanup. */
export async function removeNodeMeshTokens(store: Store, env: MeshStateEnv, nodeId: string, now: number, departed: DepartedMembership): Promise<boolean> {
  const key = await meshKeyFor(env)
  if (!key) return false
  for (const profile of await store.listProfiles()) {
    if (profile.runtime !== 'meshllm' || (departed.meshId !== undefined && profileMeshId(profile) !== departed.meshId)) continue
    for (;;) {
      const { stored, envelope } = await loadMeshStateSnapshot(store, key, profile.id)
      const removed = removeNodeFromState(stored, nodeId, departed.generation)
      if (removed === stored) break
      const next = normalizeEmptyMeshState(removed)
      if (!await saveMeshStateIfCurrent(store, key, profile.id, next, envelope)) continue
      if (removed.tokens.length !== stored.tokens.length) {
        await appendMeshAudit(store, 'mesh_token_removed', 'admin', nodeId, now, {
          profileId: profile.id,
          nodeId,
          rotation: next.rotation,
          ...(stored.meshId !== null ? { meshId: stored.meshId } : {})
        })
      }
      // Losing the seed is not a reset while peer invites survive.
      if (next.tokens.length === 0 && (next !== removed || stored.seedNodeId !== removed.seedNodeId)) {
        await appendMeshAudit(store, 'mesh_state_cleared', 'admin', profile.id, now, {
          profileId: profile.id,
          rotation: next.rotation,
          ...clearedDetail(stored)
        })
      }
      break
    }
  }
  return true
}

export async function electSeedIfAbsent(store: Store, env: MeshStateEnv, profileId: string, nodeId: string, now: number, expectedGeneration?: string | null, legacyCredential?: LegacyNodeCredential): Promise<{ seedNodeId: string | null; rotation: number }> {
  const key = await meshKeyFor(env)
  if (!key) return { seedNodeId: null, rotation: 0 }
  const { stored, envelope } = await loadMeshStateSnapshot(store, key, profileId)
  const profile = (await store.listProfiles()).find((item) => item.id === profileId)
  if (!profile) return { seedNodeId: null, rotation: stored.rotation }
  const pruned = await pruneMeshMembers(store, stored, profile, now)
  const swept = sweepMeshState(pruned.state, now)
  // A leftover token that belongs to this node is a stale self-island, not a joinable
  // peer, so it must not block election. Only a live seed or another node's token defers
  // election here. REQ-RUN-008.
  const joinable = swept.tokens.filter((entry) => entry.nodeId !== nodeId)
  if (swept.seedNodeId !== null || joinable.length > 0) {
    await persistSweep(store, key, profileId, stored, pruned, swept, now, envelope)
    return { seedNodeId: swept.seedNodeId, rotation: swept.rotation }
  }
  const node = await store.getNode(nodeId)
  if (!node || !isSeedEligible(node, profile, now) ||
    (expectedGeneration !== undefined && (node[membershipGeneration] ?? null) !== expectedGeneration)) {
    await persistSweep(store, key, profileId, stored, pruned, swept, now, envelope)
    return { seedNodeId: null, rotation: swept.rotation }
  }
  // Elect this node as seed. Its own leftover token stays: a seed is never handed its own
  // token as a join, so it creates its mesh and re-reports a fresh token and mesh id that
  // overwrite any stale ones. Clearing the token here would drop a token a healthy node just
  // reported in the same heartbeat, before it is recorded as seed. REQ-RUN-008.
  const generation = node[membershipGeneration]
  const next: MeshStateRecord = { ...swept, seedNodeId: nodeId, seedElectedAt: now,
    ...(generation !== undefined ? { seedGeneration: generation } : {}) }
  const reporter = { ...node, meshId: nodeMeshId(node), ...(legacyCredential && { legacyCredential }) }
  if (!await saveMeshStateIfCurrent(store, key, profileId, next, envelope, reporter, meshPruneAudits(profileId, now, stored, pruned, swept))) {
    const current = sweepMeshState((await loadMeshState(store, key, profileId)) ?? emptyMeshState(0), now)
    return { seedNodeId: current.seedNodeId, rotation: current.rotation }
  }
  await appendMeshAudit(store, 'mesh_state_stored', 'system', profileId, now, {
    profileId,
    nodeId,
    rotation: next.rotation,
    ...(next.meshId !== null ? { meshId: next.meshId } : {})
  })
  return { seedNodeId: nodeId, rotation: next.rotation }
}

function bootstrapFromState(state: MeshStateRecord, nodeId: string): MeshBootstrap {
  // The elected seed always creates its own mesh, even after its invite token lands in
  // state.tokens. Checking tokens first would tell the seed to join its own mesh, flipping
  // its role every heartbeat and making the agent SIGTERM a healthy runtime. REQ-RUN-008.
  if (state.seedNodeId === nodeId) return { action: 'create', rotation: state.rotation }
  // A node only ever joins on tokens from OTHER nodes. Never hand a node its own token: a
  // seed that expired into a leftover token island would otherwise loop the node joining a
  // mesh only it can see, restarting it every heartbeat. Non-seed peers join once a real
  // peer token exists; otherwise they wait for election. REQ-RUN-008.
  const joinTokens = state.tokens.filter((entry) => entry.nodeId !== nodeId).map((entry) => entry.token)
  if (joinTokens.length > 0) {
    return {
      action: 'join',
      rotation: state.rotation,
      ...(state.meshId !== null ? { meshId: state.meshId } : {}),
      joinTokens
    }
  }
  return { action: 'wait', rotation: state.rotation }
}

function emptyMeshState(rotation: number): MeshStateRecord {
  return { rotation, meshId: null, seedNodeId: null, seedElectedAt: null, tokens: [] }
}

function seedExpired(state: MeshStateRecord, now: number): boolean {
  if (state.seedNodeId === null || state.seedElectedAt === null) return false
  if (state.tokens.some((entry) => entry.nodeId === state.seedNodeId)) return false
  return now - state.seedElectedAt > SEED_TOKEN_DEADLINE_MS
}

function sweepMeshState(state: MeshStateRecord, now: number): MeshStateRecord {
  // An expired seed (elected but silent past the token deadline) means the mesh never
  // formed. Clear the whole rotation, not just the seed, so no stale meshId or token island
  // survives for the router to replay as a phantom join; the next eligible heartbeat
  // re-elects. Rotation is preserved so the mesh name keeps advancing. REQ-RUN-008.
  if (seedExpired(state, now)) return emptyMeshState(state.rotation)
  return normalizeEmptyMeshState(state)
}

function normalizeEmptyMeshState(state: MeshStateRecord): MeshStateRecord {
  if (state.tokens.length === 0 && state.seedNodeId === null && state.meshId !== null) return emptyMeshState(state.rotation)
  return state
}

function upsertToken(state: MeshStateRecord, node: NodeRecord, token: string, now: number): MeshStateRecord {
  const generation = node[membershipGeneration]
  const existing = state.tokens.find((entry) => entry.nodeId === node.id)
  if (existing?.token === token && existing.generation === generation) return state
  const others = state.tokens.filter((entry) => entry.nodeId !== node.id)
  return { ...state, tokens: [...others, { nodeId: node.id, token, updatedAt: now, ...(generation !== undefined ? { generation } : {}) }] }
}

function captureMeshId(state: MeshStateRecord, reporterNodeId: string, meshId: string | undefined): MeshStateRecord {
  if (meshId === undefined || state.meshId === meshId) return state
  if (state.meshId !== null && state.seedNodeId !== reporterNodeId) return state
  return { ...state, meshId }
}

// A committed withdrawal takes effect even while its encrypted-state cleanup is
// still pending. Missing generation marks both the legacy row and its legacy entries.
async function pruneMeshMembers(store: Store, state: MeshStateRecord, profile: ModelProfile, now: number, expireOfflineTokens = false): Promise<{ state: MeshStateRecord; removed: readonly MeshTokenEntry[] }> {
  if (state.tokens.length === 0 && state.seedNodeId === null) return { state, removed: [] }
  const nodes = new Map((await store.listNodes(now)).map((node) => [node.id, node]))
  const meshId = profileMeshId(profile)
  const current = (node: NodeRecord | undefined, generation: string | undefined): node is NodeRecord => node !== undefined &&
    node.deactivated !== true && nodeMeshId(node) === meshId && node[membershipGeneration] === generation
  const removed: MeshTokenEntry[] = []
  const tokens = state.tokens.filter((entry) => {
    const node = nodes.get(entry.nodeId)
    if (current(node, entry.generation) && (!expireOfflineTokens || now - node.lastSeenAt <= TOKEN_OFFLINE_TTL_MS)) return true
    removed.push(entry)
    return false
  })
  const withoutSeed = state.seedNodeId !== null && !current(nodes.get(state.seedNodeId), state.seedGeneration) ? clearSeed(state) : state
  return { state: removed.length > 0 ? { ...withoutSeed, tokens } : withoutSeed, removed }
}

function clearSeed(state: MeshStateRecord): MeshStateRecord {
  const { seedGeneration: _generation, ...rest } = state
  return { ...rest, seedNodeId: null, seedElectedAt: null }
}

function removeNodeFromState(state: MeshStateRecord, nodeId: string, generation: string | undefined): MeshStateRecord {
  const tokens = state.tokens.filter((entry) => entry.nodeId !== nodeId || entry.generation !== generation)
  const withoutSeed = state.seedNodeId === nodeId && state.seedGeneration === generation ? clearSeed(state) : state
  return tokens.length === state.tokens.length ? withoutSeed : { ...withoutSeed, tokens }
}

function isSeedEligible(node: NodeRecord, profile: ModelProfile, now: number): boolean {
  return node.status === 'online'
    && node.deactivated !== true
    && now - node.lastSeenAt <= SEED_FRESHNESS_MS
    && node.runtime === 'meshllm'
    && nodeMeshId(node) === profileMeshId(profile)
    && profile.active
    && node.activeProfileIds.includes(profile.id)
}

// Only profiles in the node's own machine group qualify (REQ-SCH-006): a node still
// self-reporting a foreign profile id after reassignment must not write that mesh's
// state — its stale token would be re-added right after removeNodeMeshTokens.
function selectedMeshProfile(profiles: readonly ModelProfile[], node: NodeRecord, activeProfileIds: readonly string[]): ModelProfile | undefined {
  for (const profileId of activeProfileIds) {
    const profile = profiles.find((item) => item.id === profileId)
    if (profile && profile.active && profile.runtime === 'meshllm' && profileMeshId(profile) === nodeMeshId(node)) return profile
  }
  return undefined
}

function healthEntry(profile: ModelProfile, state: MeshStateRecord, nodes: readonly NodeRecord[], now: number): MeshHealthEntry {
  const members = nodes.filter((node) => nodeParticipatesInProfile(node, profile))
  const byFreshness = (left: NodeRecord, right: NodeRecord): number => right.lastSeenAt - left.lastSeenAt
  const explicitCoordinator = members.filter((node) => node.metrics?.meshRole === 'coordinator').sort(byFreshness)[0]
  const lastErrorNode = members.filter((node) => node.metrics?.lastError !== undefined).sort(byFreshness)[0]
  const splitReadinessNode = members.filter((node) => node.metrics?.splitReadiness !== undefined).sort(byFreshness)[0]
  const readyModels = [...new Set(members.flatMap((node) => node.metrics?.readyModels ?? []))]
  const stageAssignments = meshStageAssignments(members)
  const splitReadiness = splitReadinessNode?.metrics?.splitReadiness
  const displaySplitReadiness = splitReadiness ? splitReadinessWithDisplayNames(splitReadiness, stageAssignments, members) : undefined
  const stageZero = stageAssignments.find((stage) => stage.stageIndex === 0)
  const coordinatorNodeId = explicitCoordinator?.id ?? stageZero?.reportedByNodeId ?? stageZero?.nodeId
  const failedNodeIds = members
    .filter((node) => ['failed', 'dependency-missing', 'stopped'].includes(node.metrics?.runtimeState ?? ''))
    .map((node) => node.id)
  const deactivatedNodeIds = members.filter((node) => node.deactivated === true).map((node) => node.id)
  const oldestTokenAt = state.tokens.length > 0 ? Math.min(...state.tokens.map((entry) => entry.updatedAt)) : undefined
  return {
    profileId: profile.id,
    rotation: state.rotation,
    peerNodeIds: state.tokens.map((entry) => entry.nodeId),
    readyModels,
    ...(stageAssignments.length > 0 ? { stageAssignments } : {}),
    ...(displaySplitReadiness !== undefined ? { splitReadiness: displaySplitReadiness } : {}),
    failedNodeIds,
    deactivatedNodeIds,
    active: profile.active,
    tokenCount: state.tokens.length,
    ...(state.meshId !== null ? { meshId: state.meshId } : {}),
    ...(state.seedNodeId !== null ? { seedNodeId: state.seedNodeId } : {}),
    ...(coordinatorNodeId !== undefined && coordinatorNodeId !== '' ? { coordinatorNodeId } : {}),
    ...(oldestTokenAt !== undefined ? { secretAgeMs: now - oldestTokenAt } : {}),
    ...(lastErrorNode?.metrics?.lastError !== undefined ? { lastError: lastErrorNode.metrics.lastError } : {})
  }
}

function nodeParticipatesInProfile(node: NodeRecord, profile: ModelProfile): boolean {
  // A node reassigned to another machine group is no longer a member of this
  // profile's runtime mesh, whatever it still self-reports (REQ-SCH-006).
  if (nodeMeshId(node) !== profileMeshId(profile)) return false
  if (node.activeProfileIds.includes(profile.id)) return true
  if (node.metrics?.loadedProfileId === profile.id) return true
  if (node.runtimeModel === profile.upstreamModel) return true
  if (node.metrics?.readyModels?.includes(profile.upstreamModel) === true) return true
  return false
}

export function reportedStageAssignments(node: NodeRecord): readonly StageAssignment[] {
  const stages = node.metrics?.stageAssignments
  if (!Array.isArray(stages)) return []
  return stages.filter(stage => stage && Number.isSafeInteger(stage.stageIndex) && stage.stageIndex >= 0 &&
    Number.isSafeInteger(stage.layerStart) && stage.layerStart >= 0 && Number.isSafeInteger(stage.layerEnd) &&
    stage.layerEnd >= stage.layerStart && (stage.state === undefined || typeof stage.state === 'string') &&
    (stage.nodeId === undefined || typeof stage.nodeId === 'string'))
}

function meshStageAssignments(nodes: readonly NodeRecord[]): readonly StageAssignment[] {
  const byKey = new Map<string, StageAssignment>()
  for (const node of nodes) {
    for (const stage of reportedStageAssignments(node)) {
      const key = `${stage.stageId ?? ''}:${stage.stageIndex}:${stage.nodeId ?? ''}:${stage.layerStart}:${stage.layerEnd}`
      const candidate = { ...stage, reportedByNodeId: node.id }
      const current = byKey.get(key)
      byKey.set(key, preferStageAssignment(current, candidate))
    }
  }
  return [...byKey.values()].sort((left, right) => left.stageIndex - right.stageIndex)
}

function preferStageAssignment(current: StageAssignment | undefined, candidate: StageAssignment): StageAssignment {
  if (current === undefined) return candidate
  return stageStateRank(candidate.state) > stageStateRank(current.state) ? candidate : current
}

function stageStateRank(state: string | undefined): number {
  switch ((state ?? '').toLowerCase()) {
    case 'ready':
    case 'serving':
      return 4
    case 'loading':
    case 'running':
      return 3
    case 'pending':
    case 'standby':
      return 2
    case 'failed':
    case 'error':
      return 0
    default:
      return 1
  }
}

function splitReadinessWithDisplayNames(report: SplitReadinessReport, stages: readonly StageAssignment[], nodes: readonly NodeRecord[]): SplitReadinessReport {
  const nodesById = new Map(nodes.map((node) => [node.id, node]))
  const nodeForParticipant = (meshNodeId: string | undefined): NodeRecord | undefined => {
    if (!meshNodeId) return undefined
    const direct = nodes.find((node) => {
      const nodeMeshId = node.metrics?.meshNodeId ?? ''
      return nodeMeshId !== '' && (nodeMeshId === meshNodeId || nodeMeshId.startsWith(meshNodeId) || meshNodeId.startsWith(nodeMeshId))
    })
    if (direct) return direct
    const stage = stages.find((item) => {
      const stageNode = item.nodeId ?? ''
      return stageNode !== '' && (stageNode === meshNodeId || stageNode.startsWith(meshNodeId) || meshNodeId.startsWith(stageNode))
    })
    return stage?.reportedByNodeId ? nodesById.get(stage.reportedByNodeId) : undefined
  }
  if (report.participants === undefined) return report
  return {
    ...report,
    participants: report.participants.map((participant) => {
      const node = nodeForParticipant(participant.nodeId ?? participant.shortNodeId)
      return node ? {
        ...participant,
        routerNodeId: node.id,
        ...(node.displayName !== undefined ? { displayName: node.displayName } : {})
      } : participant
    })
  }
}

async function runElection(store: Store, env: MeshStateEnv, profileId: string, node: NodeRecord, now: number, legacyCredential?: LegacyNodeCredential): Promise<void> {
  const generation = node[membershipGeneration] ?? null
  const registry: DurableObjectNamespace | undefined = env.REGISTRY
  if (!registry) {
    await electSeedIfAbsent(store, env, profileId, node.id, now, generation, legacyCredential)
    return
  }
  const stub = registry.get(registry.idFromName('global'))
  await stub.fetch('https://registry/mesh-election', {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ profileId, nodeId: node.id, now, generation, legacyCredential })
  })
}

type MeshPrune = Awaited<ReturnType<typeof pruneMeshMembers>>

async function persistSweep(store: Store, key: CryptoKey, profileId: string, stored: MeshStateRecord, pruned: MeshPrune, swept: MeshStateRecord, now: number, envelope: EncryptedEnvelope | undefined): Promise<void> {
  if (swept === stored) return
  await saveMeshStateIfCurrent(store, key, profileId, swept, envelope, undefined, meshPruneAudits(profileId, now, stored, pruned, swept))
}

function meshPruneAudits(profileId: string, at: number, stored: MeshStateRecord, pruned: MeshPrune, swept: MeshStateRecord): readonly AuditEvent[] {
  const events: AuditEvent[] = pruned.removed.map((entry) => ({
    id: crypto.randomUUID(), type: 'mesh_token_removed', actor: 'system', target: entry.nodeId, at,
    detail: { profileId, nodeId: entry.nodeId, rotation: swept.rotation,
      ...(stored.meshId !== null ? { meshId: stored.meshId } : {}) }
  }))
  // Losing the seed designation doesn't reset a rotation that still has a peer invite.
  if (swept !== pruned.state || (swept.tokens.length === 0 && stored.seedNodeId !== pruned.state.seedNodeId)) {
    events.push({ id: crypto.randomUUID(), type: 'mesh_state_cleared', actor: 'system', target: profileId, at,
      detail: { profileId, rotation: swept.rotation, ...clearedDetail(stored) } })
  }
  return events
}

function clearedDetail(previous: MeshStateRecord): Record<string, unknown> {
  return {
    ...(previous.seedNodeId !== null ? { nodeId: previous.seedNodeId } : {}),
    ...(previous.meshId !== null ? { meshId: previous.meshId } : {})
  }
}

function meshStateConfigKey(profileId: string): string {
  return `mesh_state:${profileId}`
}

async function loadMeshState(store: Store, key: CryptoKey, profileId: string): Promise<MeshStateRecord | undefined> {
  const envelope = await store.getConfig<EncryptedEnvelope>(meshStateConfigKey(profileId))
  return envelope ? await decryptJson<MeshStateRecord>(key, envelope) : undefined
}

async function loadMeshStateSnapshot(store: Store, key: CryptoKey, profileId: string) {
  const envelope = await store.getConfig<EncryptedEnvelope>(meshStateConfigKey(profileId))
  const stored = envelope ? await decryptJson<MeshStateRecord>(key, envelope) : emptyMeshState(0)
  return { stored, envelope }
}

async function saveMeshStateIfCurrent(store: Store, key: CryptoKey, profileId: string, state: MeshStateRecord, envelope: EncryptedEnvelope | undefined, reporter?: MeshStateReporter, pruneAudit?: readonly AuditEvent[]): Promise<boolean> {
  return store.putMeshStateIfCurrent(profileId, await encryptJson(key, state), envelope, reporter, pruneAudit)
}

async function meshKeyFor(env: MeshStateEnv): Promise<CryptoKey | undefined> {
  return env.MESH_STATE_KEY ? await importMeshStateKey(env.MESH_STATE_KEY) : undefined
}

async function appendMeshAudit(store: Store, type: string, actor: string, target: string, at: number, detail: Record<string, unknown>): Promise<void> {
  await store.appendAudit({ id: crypto.randomUUID(), type, at, actor, target, detail })
}

async function adminAuthorized(request: Request, store: Store, env: MeshStateEnv, now: number): Promise<boolean> {
  const presented = bearerToken(request)
  if (await verifyPlainOrHashed(env.ADMIN_TOKEN, presented)) return true
  for (const token of await store.listTokens('admin')) {
    if (await verifyToken(presented, token, now)) return true
  }
  return false
}

async function rotateProfileId(request: Request): Promise<string | undefined> {
  const text = await request.text()
  if (!text) return undefined
  let body: { profileId?: unknown }
  try {
    body = JSON.parse(text) as { profileId?: unknown }
  } catch {
    // Absent body → undefined (caller decides how to scope the rotation); a present-but-malformed
    // body is a client mistake, so surface it as 400 invalid_json rather than silently rotating a
    // default scope the operator never asked for.
    throw new InvalidJsonBodyError()
  }
  return typeof body?.profileId === 'string' && body.profileId !== '' ? body.profileId : undefined
}

function meshJson(body: unknown, status: number): Response {
  return Response.json(body, { status, headers: JSON_HEADERS })
}

/** @specanchor Target for the spec and documentation source anchors; deliberately has no runtime importer. */
export const MESH_STATE_ANCHORS = {
  REQ_RUN_006: 'REQ-RUN-006',
  REQ_SEC_001: 'REQ-SEC-001',
  REQ_SEC_006: 'REQ-SEC-006',
  REQ_OBS_006: 'REQ-OBS-006',
  REQ_SCH_001: 'REQ-SCH-001'
} as const
