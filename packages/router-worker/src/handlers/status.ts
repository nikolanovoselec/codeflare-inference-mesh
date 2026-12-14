/** The fleet picture the console and the automation API both read, and the settings that shape it. */
import { desiredAgentVersion } from '../agent-versions'
import { desiredRuntimeVersions, type RuntimeBinaryVersions } from '../runtime-versions'
import { desiredRuntimeVersionsPayload, validStrataDecodeSamples } from './node-protocol'
import { json, readJson } from '../http'
import { listMeshes } from '../meshes'
import { meshHealth, reportedStageAssignments } from '../mesh-state'
import { meshSummary } from './meshes'
import { membershipGeneration, type ModelProfile, type NodeRecord } from '../types'
import { newestSpeedTest, storedSpeedTests } from '../speed-test'
import { nodeMeshId, profileMeshId } from '../profiles'
import { redactSecrets } from '../auth'
import type { RouterDeps } from '../deps'
import { toApiModel } from './models'
import { directNodeReportsReady, isDirectEligible, isSafeMeshTarget, meshUrl } from '../scheduler'
import { materializeNode } from '../store'
import { type ConsoleRole } from '../auth-gates'

// DEFAULT_OFFLINE_PRUNE_SECONDS removes a node that has been offline this long (30 days).
// The operator can shorten it or disable pruning with 0 via the Settings surface.
const DEFAULT_OFFLINE_PRUNE_SECONDS = 2592000

async function offlinePruneSeconds(deps: RouterDeps): Promise<number> {
  const stored = await deps.store.getConfig<number>('offline_prune_seconds')
  return typeof stored === 'number' && Number.isInteger(stored) && stored >= 0 ? stored : DEFAULT_OFFLINE_PRUNE_SECONDS
}

// applyFleetSettings is the shared core for the console and automation settings writers, so
// the two surfaces validate and persist identically and can never diverge.
export async function applyFleetSettings(request: Request, deps: RouterDeps, actor: string, requestId: string, now: number): Promise<Response> {
  const body = await readJson<{ offlinePruneSeconds?: number }>(request)
  if (!body || typeof body.offlinePruneSeconds !== 'number' || !Number.isInteger(body.offlinePruneSeconds) || body.offlinePruneSeconds < 0) {
    return json({ error: 'invalid_settings', requestId }, 400, requestId)
  }
  await deps.store.putConfig('offline_prune_seconds', body.offlinePruneSeconds)
  await deps.store.appendAudit({ id: requestId, type: 'settings_updated', at: now, actor, detail: { offlinePruneSeconds: body.offlinePruneSeconds } })
  return json({ ok: true, offlinePruneSeconds: body.offlinePruneSeconds }, 200, requestId)
}

// pruneStaleNodes deletes nodes that have been offline longer than the configured
// window so a decommissioned machine drops out of the fleet and must re-enroll.
async function pruneStaleNodes(deps: RouterDeps, requestId: string, now: number): Promise<void> {
  const threshold = await offlinePruneSeconds(deps)
  if (threshold <= 0) return
  const nodes = await deps.store.listNodes(now)
  let index = 0
  for (const node of nodes) {
    if (node.status === 'offline' && now - node.lastSeenAt > threshold * 1000) {
      await deps.store.deleteNode(node.id)
      await deps.store.appendAudit({ id: `${requestId}-prune-${index}`, type: 'node_pruned', at: now, actor: 'system', target: node.id, detail: { offlineSeconds: Math.round((now - node.lastSeenAt) / 1000) } })
      index += 1
    }
  }
}

export async function handleAdminStatus(deps: RouterDeps, requestId: string, now: number, role: ConsoleRole): Promise<Response> {
  const isAdmin = role === 'admin'
  // Prune stale nodes only on admin polls: a read-only user viewer must never
  // trigger fleet mutation (node deletion + audit writes) from a status read.
  if (isAdmin) await pruneStaleNodes(deps, requestId, now)
  const nodes = await deps.store.listNodes(now)
  const profiles = await deps.store.listProfiles()
  const desiredVersion = await desiredAgentVersion(deps.store)
  const runtimeVersions = await desiredRuntimeVersions(deps.store)
  const lastSpeedTests = await storedSpeedTests(deps.store)
  const lastSpeedTest = newestSpeedTest(lastSpeedTests)
  const readiness = { profiles, now }
  const projectStatuses = await observeNodeStatuses(deps, nodes, readiness, true)
  try {
    // The read-only user role sees the live operational picture (nodes, profiles,
    // mesh health, throughput) but never configuration state or the admin action log:
    // those carry gateway/domain internals and operator emails and stay admin-only,
    // matching the server-enforced surface for the user role (REQ-ADM-017).
    const adminOnly = isAdmin
      ? {
          setup: await deps.store.getConfig('setup_state'),
          gateway: await deps.store.getConfig('cloudflare_gateway'),
          customDomain: await deps.store.getConfig('custom_domain'),
          offlinePruneSeconds: await offlinePruneSeconds(deps),
          desiredRuntimeVersions: await desiredRuntimeVersionsPayload(deps),
          audit: await deps.store.listAudit(20)
        }
      : {}
    // meshHealth is composed after redaction: its contract carries token presence/age/count
    // fields (never values), which the key-name redactor would otherwise blank out.
    // Machine groups are visible to both console roles (the nodes table and drawers
    // render group names); the shape carries no secret-like keys. REQ-ADM-037.
    const meshes = (await listMeshes(deps.store)).map((mesh) => meshSummary(mesh, nodes, profiles))
    const health = await meshHealth(deps.store, deps.env, profiles, nodes, now)
    const projectedAt = (deps.now ?? Date.now)()
    const projectedNodes = nodes.map(node => materializeNode(node, projectedAt))
    const statuses = projectStatuses.project(projectedAt)
    const statusNodes = projectedNodes.map((node) => {
      const { metrics, ...other } = node
      const { strataDecodeSamples: _decodeSamples, ...consoleMetrics } = metrics ?? {}
      return { ...other, ...(metrics ? { metrics: consoleMetrics } : {}), displayStatus: statuses.get(node.id), runtimeInstall: runtimeBinaryStatus(node, runtimeVersions) }
    })
    const redacted = redactSecrets({ nodes: statusNodes, profiles, profileReadiness: profileReadiness(profiles, projectedNodes, projectedAt, deps.env, statuses), ...(lastSpeedTest ? { lastSpeedTest, lastSpeedTests } : {}), ...adminOnly, generatedAt: now }) as Record<string, unknown>
    return json({
      ...redacted,
      viewerRole: role,
      meshes,
      meshHealth: health,
      ...(desiredVersion !== undefined ? { desiredAgentVersion: desiredVersion } : {})
    }, 200, requestId)
  } finally { projectStatuses.release() }
}

// nodeDisplayStatus reduces a node's raw signals to the operator status vocabulary —
// Serving, Preparing, Disconnected, Offline, Error (plus the Deactivated/Removed/Draining
// lifecycle labels) — derived once here so the console and the automation API can never
// disagree about what a machine is doing (REQ-ADM-020 / REQ-API-004).
type NodeReadiness = { profiles: readonly ModelProfile[]; now: number }

function nodeDisplayStatus(node: NodeRecord, readiness: NodeReadiness): string {
  if (node.status === 'offline') return 'Offline'
  if (node.status === 'revoked') return 'Removed'
  if (node.status === 'draining') return 'Draining'
  if (node.deactivated) return 'Deactivated'
  const metrics = node.metrics
  const runtimeState = metrics?.runtimeState ?? ''
  if (runtimeState === 'failed' || runtimeState === 'dependency-missing') return 'Error'
  if (runtimeState === 'stopped') return 'Disconnected'
  // Ready models alone are not serving: an api-client mesh-llm still advertises the
  // mesh's models on its local catalog while holding no stage, so a ready/running
  // runtime or an actual split-stage assignment must corroborate the claim.
  const serving = node.runtime === 'strata'
    ? readiness.profiles.some((profile) => profile.runtime === 'strata' && profile.id === metrics?.loadedProfileId && profile.publicAliases.some(alias => directNodeReportsReady(node, profile, alias, readiness.now)))
    : ((metrics?.readyModels?.length ?? 0) > 0 && (runtimeState === 'ready' || runtimeState === 'running'))
    || (node.runtime === 'meshllm' && metrics?.apiReady === true && metrics.consoleReady === true &&
      reportedStageAssignments(node).some(stage => stage.state === 'ready' && !!stage.nodeId?.trim() &&
        (stage.nodeId === node.id || stage.nodeId === metrics.meshNodeId)))
  if (serving) return 'Serving'
  if (runtimeState === 'downloading' || runtimeState === 'starting' || runtimeState === 'loading' || metrics?.apiReady === true || metrics?.consoleReady === true) return 'Preparing'
  return 'Disconnected'
}

// A replacement row can enter a filtered page after heartbeat expiry without being probed.
export function unobservedNodeDisplayStatus(node: NodeRecord, readiness: NodeReadiness, env: RouterDeps['env']): string {
  const status = nodeDisplayStatus(node, readiness)
  if (status !== 'Serving') return status
  return isSafeMeshTarget(node.meshIp, node.inferencePort, env) ? 'Preparing' : 'Disconnected'
}

const MAX_PARALLEL_NODE_PROBES = 6
const MAX_NODE_PROBES_PER_READ = 24
const NODE_PROBE_REFRESH_MS = 5_000
const NODE_PROBE_FRESH_MS = 20_000
const NODE_PROBE_TIMEOUT_MS = 1_500
const NODE_PROBE_READ_BUDGET_MS = 1_800
const MAX_NODE_OBSERVATIONS = 2_000
const MAX_SUBSET_CURSORS = 128

type ReachabilityObservation = { attemptedAt: number; status: 'Serving' | 'Disconnected' }
type PendingEvidence = { readers: number; latest: ReachabilityObservation | undefined }
type ReachabilityObserver = {
  pending: Map<string, PendingEvidence>
  results: Map<string, ReachabilityObservation>
  active: Set<string>
  cursor: string
  subsetCursors: Map<string, string>
}
// Keep only settled observations across requests; fetches belong to their initiating request.
const reachabilityByEnvironment = new WeakMap<RouterDeps['env'], ReachabilityObserver>()

export async function observeNodeStatuses(deps: RouterDeps, nodes: readonly NodeRecord[], readiness: NodeReadiness, fullFleet: boolean, subsetKey?: string): Promise<{ project: (now: number) => ReadonlyMap<string, string>; release: () => void }> {
  const statuses = new Map<string, string>()
  const observer: ReachabilityObserver = reachabilityByEnvironment.get(deps.env) ?? { results: new Map(), pending: new Map(), active: new Set(), cursor: '', subsetCursors: new Map() }
  reachabilityByEnvironment.set(deps.env, observer)
  const clock = deps.now ?? Date.now
  const observedAtStart = clock()
  const readyTargets = new Map<string, { key: string; evidence: PendingEvidence }>()
  const candidates: { node: NodeRecord; id: string; key: string; url: string; lastAttempt: number }[] = []
  for (const node of nodes) {
    const status = nodeDisplayStatus(materializeNode(node, observedAtStart), { ...readiness, now: observedAtStart })
    if (status !== 'Serving') {
      statuses.set(node.id, status)
      continue
    }
    let url: string
    try {
      url = meshUrl(node, '/v1/chat/completions', deps.env)
    } catch {
      statuses.set(node.id, 'Disconnected')
      continue
    }
    const key = JSON.stringify([node.id, node[membershipGeneration], url])
    // Pending projections share only settled evidence, not request-bound I/O.
    const evidence = observer.pending.get(key) ?? { readers: 0, latest: observer.results.get(key) }
    observer.pending.set(key, evidence)
    evidence.readers++
    const prior = evidence.latest
    const age = prior && observedAtStart >= prior.attemptedAt ? observedAtStart - prior.attemptedAt : Infinity
    readyTargets.set(node.id, { key, evidence })
    if (age >= NODE_PROBE_REFRESH_MS && !observer.active.has(key)) {
      candidates.push({ node, id: node.id, key, url, lastAttempt: age === Infinity ? -Infinity : prior?.attemptedAt ?? -Infinity })
    }
  }
  const release = () => {
    for (const { key, evidence } of readyTargets.values()) {
      if (--evidence.readers === 0) observer.pending.delete(key)
    }
    readyTargets.clear()
  }
  const projectStatuses = (now: number) => {
    for (const [id, { evidence }] of readyTargets) {
      const observed = evidence.latest
      const age = observed ? now - observed.attemptedAt : Infinity
      statuses.set(id, observed && age >= 0 && age < NODE_PROBE_FRESH_MS ? observed.status : 'Preparing')
    }
    for (const node of nodes) if (materializeNode(node, now).status === 'offline') statuses.set(node.id, 'Offline')
    return statuses
  }
  // Subset reads leave one shared slot free for full-fleet progress.
  const probeLimit = fullFleet ? MAX_PARALLEL_NODE_PROBES : MAX_PARALLEL_NODE_PROBES - 1
  if (!candidates.length || observer.active.size >= probeLimit) return { project: projectStatuses, release }

  // Keep traversal progress separate from the bounded verdict cache.
  const readCursor = () => fullFleet ? observer.cursor : subsetKey === undefined ? undefined : observer.subsetCursors.get(subsetKey)
  const writeCursor = (id: string) => {
    if (fullFleet) observer.cursor = id
    else if (subsetKey !== undefined) {
      observer.subsetCursors.delete(subsetKey)
      observer.subsetCursors.set(subsetKey, id)
      if (observer.subsetCursors.size > MAX_SUBSET_CURSORS) observer.subsetCursors.delete(observer.subsetCursors.keys().next().value!)
    }
  }
  const cursor = readCursor()
  candidates.sort((a, b) => (cursor !== undefined
    ? Number(a.id <= cursor) - Number(b.id <= cursor)
    : a.lastAttempt - b.lastAttempt) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
  const budget = AbortSignal.timeout(NODE_PROBE_READ_BUDGET_MS)
  const queue = candidates.values()
  let dispatched = 0
  let lastDispatchedId: string | undefined
  let firstCutShort: { order: number; previousCursor: string | undefined } | undefined
  try {
    await Promise.all(Array.from({ length: Math.min(probeLimit - observer.active.size, candidates.length) }, async () => {
      while (!budget.aborted && dispatched < MAX_NODE_PROBES_PER_READ && observer.active.size < probeLimit) {
        const { value: candidate } = queue.next()
        if (!candidate) break
        const { id, key, url } = candidate
        const attemptedAt = clock()
        if (materializeNode(candidate.node, attemptedAt).status === 'offline') continue
        const evidence = readyTargets.get(id)!.evidence
        const prior = evidence.latest
        const age = prior ? attemptedAt - prior.attemptedAt : Infinity
        if (observer.active.has(key) || (age >= 0 && age < NODE_PROBE_REFRESH_MS)) continue
        const order = ++dispatched
        const previousCursor = readCursor()
        observer.active.add(key)
        lastDispatchedId = id
        writeCursor(id)
        let status: ReachabilityObservation['status'] = 'Disconnected'
        const signal = AbortSignal.any([AbortSignal.timeout(NODE_PROBE_TIMEOUT_MS), budget])
        try {
          // The agent rejects this unauthenticated HEAD before reaching the runtime.
          const response = await deps.mesh.fetch(url, { method: 'HEAD', redirect: 'manual', signal })
          if (response.status === 401 && response.headers.get('x-content-type-options') === 'nosniff' &&
            response.headers.get('content-type') === 'text/plain; charset=utf-8') status = 'Serving'
          await response.body?.cancel()
        } catch {
          // A cut-short probe is not negative evidence; keep the prior verdict if fresh.
          if (budget.aborted && signal.reason === budget.reason) {
            if (!firstCutShort || order < firstCutShort.order) firstCutShort = { order, previousCursor }
            continue
          }
        } finally {
          observer.active.delete(key)
        }
        observer.results.delete(key)
        const observation = { attemptedAt, status }
        evidence.latest = observation
        observer.results.set(key, observation)
        if (observer.results.size > MAX_NODE_OBSERVATIONS) observer.results.delete(observer.results.keys().next().value!)
      }
    }))
  } catch (error) {
    release()
    throw error
  }
  // Retry a truncated tail first on the next fleet read, without undoing another read’s progress.
  if (firstCutShort && readCursor() === lastDispatchedId) writeCursor(firstCutShort.previousCursor ?? '')
  return { project: projectStatuses, release }
}

function runtimeBinaryStatus(node: NodeRecord, desired: RuntimeBinaryVersions) {
  const metrics = node.metrics ?? { runtimeState: 'unknown', activeRequests: 0 }
  const runtime = (metrics.runtimeKind === 'strata' || node.runtime === 'strata') ? 'strata'
    : (metrics.runtimeKind === 'llamacpp' || node.runtime === 'llamacpp') ? 'llamacpp'
    : (metrics.runtimeKind === 'vllm' || node.runtime === 'vllm') ? 'vllm' : 'meshllm'
  const desiredVersion = desired[runtime]
  const installedVersion = runtime === 'strata' ? metrics.strataReleaseVersion : runtime === 'llamacpp' ? metrics.llamacppVersion : runtime === 'vllm' ? metrics.vllmVersion : metrics.meshllmVersion
  // An install failure is what the agent reports as dependency-missing (its installer
  // wraps every failure into that state). Startup stderr chatter on a runtime that has
  // not reported its version yet is not an install failure — that node stays pending.
  const failed = metrics.runtimeState === 'dependency-missing'
  const state = metrics.runtimeState === 'downloading'
    ? 'installing'
    : (failed ? 'failed' : (installedVersion ? 'installed' : 'pending'))
  return {
    runtime,
    desiredVersion,
    installedVersion: installedVersion ?? null,
    state,
    error: failed ? (metrics.lastError || metrics.runtimeDetail || null) : null
  }
}

function profileReadiness(profiles: readonly ModelProfile[], nodes: readonly NodeRecord[], now: number, env: RouterDeps['env'], statuses: ReadonlyMap<string, string>): Array<{ profileId: string; version: number; ready: number; downloading: number; failed: number }> {
  return profiles.map((profile) => {
    // Readiness counts only same-group machines (REQ-SCH-006): a reassigned node
    // still self-reporting the profile id must not count toward another mesh.
    const matching = nodes.filter((node) => node.status !== 'offline' && nodeMeshId(node) === profileMeshId(profile) && node.activeProfileIds.includes(profile.id))
    const readyNodes = matching.filter((node) => statuses.get(node.id) === 'Serving' && nodeReadyForProfile(node, profile, now, env))
    const ready = readyNodes.length
    const readyIds = new Set(readyNodes.map((node) => node.id))
    const downloading = matching.filter((node) => !readyIds.has(node.id) && (node.metrics?.runtimeState === 'downloading' || node.metrics?.runtimeState === 'starting')).length
    const failed = matching.filter((node) => {
      const state = node.metrics?.runtimeState
      return state === 'failed' || state === 'dependency-missing' || state === 'stopped'
    }).length
    return { profileId: profile.id, version: profile.version, ready, downloading, failed }
  })
}

function nodeReadyForProfile(node: NodeRecord, profile: ModelProfile, now: number, env: RouterDeps['env']): boolean {
  if (profile.runtime === 'strata') return profile.publicAliases.some((alias) => isDirectEligible(node, profile, alias, now, env))
  if (node.status !== 'online' || node.deactivated === true) return false
  const runtimeState = node.metrics?.runtimeState
  if (runtimeState === 'failed' || runtimeState === 'dependency-missing' || runtimeState === 'stopped') return false
  const hasModel = node.metrics?.readyModels?.includes(profile.upstreamModel) === true
  if (!hasModel) return false
  return node.metrics?.apiReady === true || runtimeState === 'ready' || runtimeState === 'running' || profile.runtime === 'meshllm'
}

export async function handleApiStatus(request: Request, deps: RouterDeps, requestId: string, now: number): Promise<Response> {
  const url = new URL(request.url)
  const detailed = url.searchParams.get('detail') === 'full' || url.searchParams.get('include') === 'details'
  const nodes = await deps.store.listNodes(now)
  const profiles = await deps.store.listProfiles()
  const desiredVersion = await desiredAgentVersion(deps.store)
  const runtimeVersions = await desiredRuntimeVersions(deps.store)
  const lastSpeedTests = await storedSpeedTests(deps.store)
  const lastSpeedTest = newestSpeedTest(lastSpeedTests)
  const readiness = { profiles, now }
  const projectStatuses = detailed ? await observeNodeStatuses(deps, nodes, readiness, true) : undefined
  let health: Awaited<ReturnType<typeof meshHealth>> | undefined
  let statuses: ReadonlyMap<string, string> | undefined
  let projectedAt: number
  try {
    health = detailed ? await meshHealth(deps.store, deps.env, profiles, nodes, now) : undefined
    projectedAt = (deps.now ?? Date.now)()
    statuses = projectStatuses?.project(projectedAt)
  } finally { projectStatuses?.release() }
  const projectedNodes = nodes.map(node => materializeNode(node, projectedAt))
  const runtimeInstalls = projectedNodes.map((node) => ({ nodeId: node.id, ...runtimeBinaryStatus(node, runtimeVersions) }))
  return json({
    generatedAt: now,
    nodes: { total: nodes.length, online: projectedNodes.filter((node) => node.status === 'online').length },
    models: { total: profiles.length, active: profiles.filter((profile) => profile.active).length },
    runtimeVersions,
    ...(lastSpeedTest ? { lastSpeedTest, lastSpeedTests } : {}),
    runtimeInstalls,
    ...(statuses ? {
      details: {
        nodes: projectedNodes.map((node) => toApiNode(node, runtimeVersions, projectedAt, statuses.get(node.id)!)),
        profiles: profiles.map(toApiModel),
        profileReadiness: profileReadiness(profiles, projectedNodes, projectedAt, deps.env, statuses),
        meshHealth: health
      }
    } : {}),
    ...(desiredVersion !== undefined ? { agentVersion: desiredVersion } : {})
  }, 200, requestId)
}

/** Machine-facing node projection: identity, state, and metrics — never token verifiers or internal ports. */
export function toApiNode(node: NodeRecord, runtimeVersions: RuntimeBinaryVersions, now: number, displayStatus: string) {
  let metrics = node.metrics
  if (metrics?.strataPlacement && (node.runtime !== 'strata' || displayStatus !== 'Serving')) {
    const { strataPlacement: _placement, ...otherMetrics } = metrics
    metrics = otherMetrics
  }
  if (metrics?.strataDecodeSamples !== undefined) {
    const { strataDecodeSamples, ...otherMetrics } = metrics
    // Older heartbeat validators could persist incompatible values for this key.
    const samples = node.runtime === 'strata' && displayStatus === 'Serving' && validStrataDecodeSamples(strataDecodeSamples)
      ? strataDecodeSamples.filter(({ observedAt }) => observedAt <= now && now - observedAt <= 45_000)
      : []
    metrics = samples.length ? { ...otherMetrics, strataDecodeSamples: samples } : otherMetrics
  }
  return {
    id: node.id,
    displayName: node.displayName,
    status: node.status,
    displayStatus,
    meshIp: node.meshIp,
    publicModels: node.publicModels,
    activeProfileIds: node.activeProfileIds,
    capacity: node.capacity,
    inFlight: node.inFlight,
    lastSeenAt: node.lastSeenAt,
    runtime: node.runtime,
    ...(node.runtimeModel !== undefined ? { runtimeModel: node.runtimeModel } : {}),
    ...(node.agentVersion !== undefined ? { agentVersion: node.agentVersion } : {}),
    ...(metrics !== undefined ? { metrics } : {}),
    runtimeInstall: runtimeBinaryStatus(node, runtimeVersions),
    maxVramGbOverride: node.maxVramGbOverride ?? null,
    meshId: nodeMeshId(node),
    deactivated: node.deactivated === true
  }
}

// Automation twins of the console operator settings (POST /admin/settings): read and write
// the fleet-tunable settings via the API, reusing the same shared validation core.
export async function handleApiSettingsGet(deps: RouterDeps, requestId: string): Promise<Response> {
  return json({ offlinePruneSeconds: await offlinePruneSeconds(deps), desiredRuntimeVersions: await desiredRuntimeVersions(deps.store) }, 200, requestId)
}
