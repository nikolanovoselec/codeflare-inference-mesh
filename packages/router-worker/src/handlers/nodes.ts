/** Operating individual agents: revoke, deactivate, reload, reconfigure, decommission. */
import { desiredRuntimeVersions } from '../runtime-versions'
import { INVALID_MAX_VRAM, INVALID_NODE_NAME, nodeConfigPatch, type NodeConfigBody } from '../profile-config'
import { json, readJson } from '../http'
import { listMeshes } from '../meshes'
import { nodeMeshId } from '../profiles'
import { membershipGeneration, type NodeRecord } from '../types'
import { removeNodeMeshTokens } from '../mesh-state'
import type { RouterDeps } from '../deps'
import { observeNodeStatuses, toApiNode, unobservedNodeDisplayStatus } from './status'
import { materializeNode } from '../store'

// handleNodeRevoke removes a machine outright: it revokes the node's credentials
// and mesh tokens (so a still-running agent is rejected on its next heartbeat and
// cannot rejoin) and then deletes the node row so the machine disappears from the
// console immediately. The node_revoked audit event preserves the record; a real
// re-enrollment mints a fresh row.
export async function handleNodeRevoke(deps: RouterDeps, url: URL, requestId: string, now: number, actor: string): Promise<Response> {
  const nodeId = decodeURIComponent(url.pathname.split('/')[3] ?? '')
  // Neutralize the node first so a failure mid-sequence fails closed: revokeNode marks it
  // revoked and strips its verifier, and the heartbeat/unregister handlers reject a revoked
  // node with 403 before any token check (the status gate is the primary stop). Then revoke
  // tokens, clear mesh tokens, and delete the row so the node also disappears from the console.
  const revoked = await deps.store.revokeNode(nodeId, now)
  const nodeTokens = await deps.store.listTokens('node')
  await Promise.all(nodeTokens.filter((token) => token.nodeId === nodeId && token.active).map((token) => deps.store.revokeToken('node', token.id, now)))
  await removeNodeMeshTokens(deps.store, deps.env, nodeId, now, { generation: revoked?.[membershipGeneration] })
  await deps.store.deleteNode(nodeId)
  await deps.store.appendAudit({ id: requestId, type: 'node_revoked', at: now, actor, target: nodeId, detail: {} })
  return json({ ok: true }, 200, requestId)
}

export async function setNodeDeactivated(deps: RouterDeps, nodeId: string, deactivated: boolean, actor: string, requestId: string, now: number): Promise<Response> {
  const updated = await changeNodeDeactivation(deps, nodeId, deactivated, actor, now)
  if (!updated) return json({ error: 'unknown_node', requestId }, 404, requestId)
  return json({ ok: true, deactivated }, 200, requestId)
}

// Force Reload records the latest one-shot request for the selected managed
// runtime. Delivery pauses while deactivated; the node echoes acceptance, not
// completion, so the router can retire the matching nonce. REQ-NODE-012.
export async function requestNodeReload(deps: RouterDeps, nodeId: string, actor: string, requestId: string, now: number): Promise<Response> {
  const reloadNonce = crypto.randomUUID()
  if (!await deps.store.patchNodeOperator(nodeId, { reloadNonce }, { actor, at: now })) return json({ error: 'unknown_node', requestId }, 404, requestId)
  await deps.store.appendAudit({ id: requestId, type: 'node_reload_requested', at: now, actor, target: nodeId, detail: { reloadNonce } })
  return json({ ok: true, reloadNonce }, 200, requestId)
}

// handleNodeConfig updates operator-owned node settings from the admin console. The display name
// is stored in the node JSON row and preserved across future heartbeats; blank/`null` VRAM override
// reverts to the model default while a non-negative number caps this node.
export async function handleNodeConfig(request: Request, deps: RouterDeps, url: URL, requestId: string, now: number, actor: string): Promise<Response> {
  const nodeId = decodeURIComponent(url.pathname.split('/').at(-2) ?? '')
  const node = await deps.store.getNode(nodeId)
  if (!node || node.status === 'revoked') return json({ error: 'unknown_node', requestId }, 404, requestId)
  const body = await readJson<NodeConfigBody>(request)
  const result = await reconfigureNode(deps, node, body, actor, requestId, now)
  if (result instanceof Response) return result
  return json({ ok: true, id: nodeId, displayName: result.displayName, maxVramGbOverride: result.maxVramGbOverride ?? null, meshId: nodeMeshId(result) }, 200, requestId)
}

// Shared node-reconfigure core (admin console + automation twin). A mesh reassignment
// is validated against the registry, drops the node's invite tokens from its old mesh's
// profiles (its running process is foreign there now — the next heartbeat's mesh gate
// keeps the token from being re-added), and is audited with the from/to groups.
async function reconfigureNode(deps: RouterDeps, node: NodeRecord, body: NodeConfigBody | undefined, actor: string, requestId: string, now: number): Promise<NodeRecord | Response> {
  let patch = nodeConfigPatch(body)
  if (patch === INVALID_MAX_VRAM) return json({ error: 'invalid_max_vram', requestId }, 400, requestId)
  if (patch === INVALID_NODE_NAME) return json({ error: 'invalid_display_name', requestId }, 400, requestId)
  if (body?.meshId !== undefined) {
    if (typeof body.meshId !== 'string' || !(await listMeshes(deps.store)).some((mesh) => mesh.id === body.meshId)) {
      return json({ error: 'unknown_mesh', requestId }, 400, requestId)
    }
    patch = { ...patch, meshId: body.meshId }
  }
  const committed = await deps.store.patchNodeOperator(node.id, patch, { actor, at: now })
  if (!committed) return json({ error: 'unknown_node', requestId }, 404, requestId)
  if (patch.meshId !== undefined) await finishMeshDepartures(deps, node.id, now)
  await deps.store.appendAudit({ id: requestId, type: 'node_reconfigured', at: now, actor, target: node.id, detail: { displayName: committed.displayName, maxVramGbOverride: committed.maxVramGbOverride ?? null, meshId: nodeMeshId(committed) } })
  return committed
}

export async function handleApiNodeList(deps: RouterDeps, url: URL, requestId: string, now: number): Promise<Response> {
  const statusFilter = url.searchParams.get('status') ?? undefined
  const query = (url.searchParams.get('q') ?? '').trim().toLowerCase()
  const limitParam = Number(url.searchParams.get('limit') ?? '100')
  const limit = Number.isFinite(limitParam) && limitParam > 0 ? Math.min(Math.floor(limitParam), 1000) : 100
  const cursor = url.searchParams.get('cursor') ?? ''
  let nodes = [...await deps.store.listNodes(now)].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
  if (query.length > 0) nodes = nodes.filter((node) => node.id.toLowerCase().includes(query) || node.displayName.toLowerCase().includes(query))
  if (cursor) nodes = nodes.filter((node) => node.id > cursor)
  const matchingAt = (at: number) => nodes.map(node => materializeNode(node, at))
    .filter(node => !statusFilter || node.status === statusFilter)
  const runtimeVersions = await desiredRuntimeVersions(deps.store)
  const profiles = nodes.some(node => node.runtime === 'strata') ? await deps.store.listProfiles() : []
  const initial = matchingAt((deps.now ?? Date.now)())
  const page = initial.slice(0, limit)
  const readiness = { profiles, now }
  const fullFleet = !statusFilter && !query && !cursor && initial.length <= limit
  const subsetKey = !fullFleet && page.length > 1 ? JSON.stringify([statusFilter, query, cursor, limit]) : undefined
  const observation = await observeNodeStatuses(deps, page, readiness, fullFleet, subsetKey)
  try {
    const projectedAt = (deps.now ?? Date.now)()
    const statuses = observation.project(projectedAt)
    const matching = matchingAt(projectedAt)
    const finalPage = matching.slice(0, limit)
    const nextCursor = matching.length > limit ? finalPage[finalPage.length - 1]!.id : null
    return json({ nodes: finalPage.map(node => toApiNode(node, runtimeVersions, projectedAt,
      statuses.get(node.id) ?? unobservedNodeDisplayStatus(node, { profiles, now: projectedAt }, deps.env))), nextCursor }, 200, requestId)
  } finally { observation.release() }
}

export async function handleApiNodeGet(deps: RouterDeps, url: URL, requestId: string, now: number): Promise<Response> {
  const nodeId = decodeURIComponent(url.pathname.split('/')[4] ?? '')
  const node = (await deps.store.listNodes(now)).find((candidate) => candidate.id === nodeId)
  if (!node) return json({ error: 'not_found', requestId }, 404, requestId)
  return json({ node: await apiNodeWithReadiness(deps, node, now) }, 200, requestId)
}

async function apiNodeWithReadiness(deps: RouterDeps, node: NodeRecord, now: number) {
  const runtimeVersions = await desiredRuntimeVersions(deps.store)
  const readiness = { profiles: node.runtime === 'strata' ? await deps.store.listProfiles() : [], now }
  const observation = await observeNodeStatuses(deps, [node], readiness, false)
  try {
    const projectedAt = (deps.now ?? Date.now)()
    return toApiNode(materializeNode(node, projectedAt), runtimeVersions, projectedAt, observation.project(projectedAt).get(node.id)!)
  } finally { observation.release() }
}

/** Decommission a node: revoke it and its node/mesh tokens so it must re-enroll. */
// handleApiNodeReconfigure updates a node's operator-owned settings for an automation caller,
// mirroring the admin console control so MDM/fleet tooling can rename or cap weaker nodes.
export async function handleApiNodeReconfigure(request: Request, deps: RouterDeps, url: URL, requestId: string, now: number, actor: string): Promise<Response> {
  const nodeId = decodeURIComponent(url.pathname.split('/').at(-2) ?? '')
  const node = await deps.store.getNode(nodeId)
  if (!node || node.status === 'revoked') return json({ error: 'unknown_node', requestId }, 404, requestId)
  const body = await readJson<NodeConfigBody>(request)
  const result = await reconfigureNode(deps, node, body, actor, requestId, now)
  if (result instanceof Response) return result
  return json({ ok: true, node: await apiNodeWithReadiness(deps, result, now) }, 200, requestId)
}

export async function handleApiNodeDecommission(deps: RouterDeps, url: URL, requestId: string, now: number, actor: string): Promise<Response> {
  const nodeId = decodeURIComponent(url.pathname.split('/')[4] ?? '')
  // getNode (not listNodes) so decommission can still reach — and reap — a node whose row is
  // already a revoked tombstone: listNodes now hides revoked nodes, but the delete must remain
  // reachable so a lingering tombstone from a mid-revoke failure can be cleaned up idempotently.
  const node = await deps.store.getNode(nodeId)
  if (!node) return json({ error: 'not_found', requestId }, 404, requestId)
  // Neutralize the credential first (fail-closed), then revoke tokens, clear mesh tokens,
  // and delete the node record so it also disappears from the fleet.
  const revoked = await deps.store.revokeNode(nodeId, now)
  const nodeTokens = await deps.store.listTokens('node')
  await Promise.all(nodeTokens.filter((token) => token.nodeId === nodeId && token.active).map((token) => deps.store.revokeToken('node', token.id, now)))
  await removeNodeMeshTokens(deps.store, deps.env, nodeId, now, { generation: revoked?.[membershipGeneration] })
  await deps.store.deleteNode(nodeId)
  await deps.store.appendAudit({ id: requestId, type: 'node_revoked', at: now, actor: actor, target: nodeId, detail: {} })
  return json({ ok: true, id: nodeId }, 200, requestId)
}

// The automation twin of setNodeDeactivated. Same state change, different response contract:
// this one returns the machine-facing node projection the /api/v1 surface promises.
export async function apiSetNodeDeactivated(deps: RouterDeps, nodeId: string, deactivated: boolean, requestId: string, now: number, actor: string): Promise<Response> {
  const updated = await changeNodeDeactivation(deps, nodeId, deactivated, actor, now)
  if (!updated) return json({ error: 'unknown_node', requestId }, 404, requestId)
  return json({ ok: true, node: await apiNodeWithReadiness(deps, updated, now) }, 200, requestId)
}


async function changeNodeDeactivation(deps: RouterDeps, nodeId: string, deactivated: boolean, actor: string, now: number): Promise<NodeRecord | undefined> {
  const node = await deps.store.patchNodeOperator(nodeId, { deactivated }, { actor, at: now })
  if (node) await finishMeshDepartures(deps, nodeId, now)
  return node
}

// A retry (including a no-op) picks up the committed departure, not the current
// membership. CAS and the departed generation make competing retries harmless.
async function finishMeshDepartures(deps: RouterDeps, nodeId: string, now: number): Promise<void> {
  for (const departure of await deps.store.listMeshDepartures(nodeId)) {
    if (!await removeNodeMeshTokens(deps.store, deps.env, nodeId, now, departure)) return
    await deps.store.completeMeshDeparture(nodeId, departure.id)
  }
}
