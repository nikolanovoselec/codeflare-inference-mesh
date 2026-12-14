import { DEFAULT_MESH_ID, meshAliasFor } from './meshes'
import { nodeMeshId, normalizeModelProfile, profileMeshId, STABLE_PUBLIC_MODEL } from './profiles'
import { membershipGeneration } from './types'
import type { EncryptedEnvelope } from './mesh-crypto'
import type { AuditEvent, CredentialKind, DirectSessionRecord, LegacyNodeCredential, MeshBootstrapFence, MeshStateReporter, ModelProfile, NodeDirectiveSnapshot, NodeHeartbeatUpdate, NodeOperatorPatch, NodeRecord, OperatorAudit, PendingMeshDeparture, Store, TokenRecord } from './types'

// The host gate reads these two config keys on every request; cache them
// per D1 binding with a short TTL so the hot path avoids two D1 round-trips.
// putConfig invalidates the cached entry, keeping same-isolate reads exact.
// default_profiles_seeded is checked on every request by seedDefaultProfiles;
// caching it keeps the seed-once guard from costing a D1 read per request.
const GATE_CONFIG_KEYS = new Set(['setup_state', 'custom_domain', 'default_profiles_seeded'])
const GATE_CONFIG_TTL_MS = 5000
const gateConfigCache = new WeakMap<D1Database, Map<string, { at: number; value: unknown }>>()

/**
 * Internal per-heartbeat bookkeeping audit types excluded from the operational
 * events feed (the console suppresses the same set). The API events endpoint is
 * for operational events, not internal mesh-state churn.
 */
export const OPERATIONAL_EVENT_CHURN_TYPES = ['mesh_state_stored', 'mesh_state_cleared', 'mesh_token_rotated', 'mesh_token_removed'] as const

type StoredProfile = ModelProfile & { readonly _incarnation?: string | null }
const profileSnapshots = new WeakMap<ModelProfile, { readonly json: string; readonly incarnation: string | null }>()

// Only the persisted JSON carries the incarnation. Raw profile consumers (including
// node assignments) see the public shape; the store keeps the exact read separately.
function profileFromJson(json: string): ModelProfile {
  const { _incarnation, ...data } = parseJson<StoredProfile>(json)
  const profile = normalizeModelProfile(data)
  profileSnapshots.set(profile, { json, incarnation: _incarnation ?? null })
  return profile
}

// Strata claims are exclusive, including on an outgoing conversion. For a
// validated legacy write, reject only competing legacy claims that appeared
// after validation, not legacy reuse that the caller already saw in the same
// incarnation. IS also matches two NULLs for older rows. The stable alias is
// deliberately shared when it is the stable alias of both profiles.
const PROFILE_CLAIMS_AVAILABLE = `NOT EXISTS (
  SELECT 1 FROM model_profiles AS other
  LEFT JOIN json_each(?) AS known ON known.key = other.id AND json_extract(other.profile_json, '$.runtime') IS NOT 'strata'
    AND json_extract(other.profile_json, '$._incarnation') IS json_extract(known.value, '$.incarnation')
  WHERE other.id <> ? AND (? = 1 OR json_extract(other.profile_json, '$.runtime') = 'strata')
    AND EXISTS (SELECT 1 FROM json_each(?) AS proposed
      WHERE proposed.value NOT IN (SELECT value FROM json_each(known.value, '$.claims'))
        AND CASE WHEN proposed.type = 'text' THEN EXISTS (
          SELECT 1 FROM json_each(other.profile_json, '$.publicAliases') AS alias
          WHERE alias.value = proposed.value AND (alias.value <> ? OR alias.value <> CASE coalesce(json_extract(other.profile_json, '$.meshId'), '${DEFAULT_MESH_ID}')
            WHEN '${DEFAULT_MESH_ID}' THEN '${STABLE_PUBLIC_MODEL}'
            ELSE '${STABLE_PUBLIC_MODEL}-' || json_extract(other.profile_json, '$.meshId') END)
        ) ELSE proposed.value IN (json_extract(other.profile_json, '$.strata.bindPort'), json_extract(other.profile_json, '$.llamacpp.bindPort'),
          json_extract(other.profile_json, '$.vllm.bindPort'), json_extract(other.profile_json, '$.meshllm.bindPort')) END
    )
)`

export function overlappingProfileClaims(profile: ModelProfile, other: ModelProfile): (number | string)[] {
  const claims: (number | string)[] = profile.publicAliases.filter((alias) => other.publicAliases.includes(alias) &&
    (alias !== meshAliasFor(profile.meshId) || alias !== meshAliasFor(other.meshId)))
  const port = profile[profile.runtime]?.bindPort
  if (port !== undefined && [other.strata?.bindPort, other.llamacpp?.bindPort, other.vllm?.bindPort, other.meshllm?.bindPort].includes(port)) claims.push(port)
  return claims
}

function profileClaims(profile: ModelProfile, expected?: ModelProfile | null, catalog?: readonly ModelProfile[]) {
  const exclusive = profile.runtime === 'strata' || expected?.runtime === 'strata'
  const known = exclusive ? [] : (catalog ?? []).flatMap((other) => {
    if (other.id === profile.id || other.runtime === 'strata') return []
    const snapshot = profileSnapshots.get(other)
    if (!snapshot) return []
    const claims = overlappingProfileClaims(profile, other)
    return claims.length ? [[other.id, { incarnation: snapshot.incarnation, claims }] as const] : []
  })
  const port = profile[profile.runtime]?.bindPort
  return [JSON.stringify(Object.fromEntries(known)), profile.id, exclusive || catalog !== undefined ? 1 : 0,
    JSON.stringify(port === undefined ? profile.publicAliases : [port, ...profile.publicAliases]), meshAliasFor(profile.meshId)]
}

// The authenticated legacy record is checked against the live credential table, not re-resolved
// by bearer value. Modern credentials still use the verifier on the node itself.
function legacyNodeCredentialCurrent(expiryClock = '?') {
  return `EXISTS (SELECT 1 FROM tokens WHERE kind = 'node'
    AND id = ? AND verifier = ? AND created_at = ? AND node_id = ? AND active = 1
    AND (expires_at IS NULL OR expires_at > ${expiryClock}))`
}

function legacyCredentialBindings(legacy: LegacyNodeCredential, nodeId: string) {
  return [legacy.id, legacy.verifier, legacy.createdAt, nodeId] as const
}

function departureKeyPrefix(nodeId: string): string {
  return `mesh_departure:${encodeURIComponent(nodeId)}:`
}

export function nodeMembershipTransition(node: NodeRecord, patch: NodeOperatorPatch, audit: OperatorAudit) {
  const from = nodeMeshId(node)
  const moved = patch.meshId !== undefined && patch.meshId !== from
  const taintChanged = patch.deactivated !== undefined && patch.deactivated !== (node.deactivated === true)
  if (!moved && !taintChanged) return undefined
  const id = crypto.randomUUID()
  const generation = node[membershipGeneration]
  const departure: PendingMeshDeparture | undefined = taintChanged && patch.deactivated ? { id, generation }
    : moved ? { id, generation, meshId: from } : undefined
  const events: AuditEvent[] = []
  if (moved) events.push({ ...audit, id: crypto.randomUUID(), target: node.id, type: 'node_mesh_assigned', detail: { from, to: patch.meshId } })
  if (taintChanged) events.push({ ...audit, id: crypto.randomUUID(), target: node.id, type: patch.deactivated ? 'node_deactivated' : 'node_activated', detail: {} })
  return { id, departure, events }
}

export function matchesMeshMembers(nodes: readonly NodeRecord[], fence: MeshBootstrapFence): boolean {
  const byId = new Map(nodes.map((node) => [node.id, node]))
  return fence.members.every(({ nodeId, generation }) => {
    const node = byId.get(nodeId)
    return node && node.status !== 'revoked' && node.deactivated !== true &&
      node[membershipGeneration] === generation && nodeMeshId(node) === profileMeshId(fence.profile)
  })
}

export class D1Store implements Store {
  constructor(private readonly db: D1Database, private readonly now: () => number = Date.now) {}

  // Seed-once (REQ-RUN-002): the starter catalog is written only while the seeded
  // marker is absent, so deleting a starter profile sticks instead of resurrecting
  // on the next request. Existing rows are never refreshed or retired.
  async seedDefaultProfiles(profiles: readonly ModelProfile[]): Promise<void> {
    if (await this.getConfig<boolean>(DEFAULT_PROFILES_SEEDED_KEY)) return
    const existingProfiles = await this.listProfiles()
    for (const profile of profiles) {
      if (existingProfiles.some((item) => item.id === profile.id)) continue
      await this.setProfile(seedDefaultActivation(profile, existingProfiles, profiles))
    }
    await this.putConfig(DEFAULT_PROFILES_SEEDED_KEY, true)
  }

  async getProfileByPublicModel(publicModel: string): Promise<ModelProfile | undefined> {
    const rows = await this.db.prepare('SELECT profile_json FROM model_profiles WHERE active = 1').all<{ profile_json: string }>()
    for (const row of rows.results ?? []) {
      const profile = profileFromJson(row.profile_json)
      if (profile.publicAliases.includes(publicModel)) return profile
    }
    return undefined
  }

  async getProfileById(profileId: string): Promise<ModelProfile | undefined> {
    const row = await this.db.prepare('SELECT profile_json FROM model_profiles WHERE id = ?').bind(profileId).first<{ profile_json: string }>()
    return row ? profileFromJson(row.profile_json) : undefined
  }

  async listProfiles(): Promise<readonly ModelProfile[]> {
    const rows = await this.db.prepare('SELECT profile_json FROM model_profiles ORDER BY id').all<{ profile_json: string }>()
    return (rows.results ?? []).map((row) => profileFromJson(row.profile_json))
  }

  async setProfile(profile: ModelProfile): Promise<boolean> {
    const normalized = normalizeModelProfile(profile)
    // The seed upsert has no validated catalog snapshot and only checks Strata claims.
    const result = await this.db.prepare(`INSERT INTO model_profiles (id, profile_json, active, rollout_percent, version, updated_at)
      SELECT ?, ?, ?, ?, ?, ? WHERE ${PROFILE_CLAIMS_AVAILABLE}
      ON CONFLICT(id) DO UPDATE SET profile_json = json_set(excluded.profile_json, '$._incarnation',
        json_extract(model_profiles.profile_json, '$._incarnation')),
        active = excluded.active, rollout_percent = excluded.rollout_percent, version = excluded.version, updated_at = excluded.updated_at
      WHERE json_extract(model_profiles.profile_json, '$.runtime') IS NOT 'strata'`)
      .bind(normalized.id, JSON.stringify({ ...normalized, _incarnation: crypto.randomUUID() }), normalized.active ? 1 : 0, normalized.rolloutPercent, normalized.version, this.now(), ...profileClaims(normalized))
      .run()
    return result.meta.changes === 1
  }

  async setProfileIfCurrent(profile: ModelProfile, expected: ModelProfile | null, catalog?: readonly ModelProfile[]): Promise<boolean> {
    const snapshot = expected ? profileSnapshots.get(expected) : undefined
    if (expected && (!snapshot || expected.id !== profile.id)) return false
    const normalized = normalizeModelProfile(profile)
    // A conversion out of Strata acquires fresh legacy claims. Ordinary edits
    // keep the incarnation, including NULL on profiles predating the marker.
    const incarnation = !snapshot || (expected?.runtime === 'strata' && normalized.runtime !== 'strata')
      ? crypto.randomUUID() : snapshot.incarnation
    const values = [JSON.stringify({ ...normalized, _incarnation: incarnation }), normalized.active ? 1 : 0,
      normalized.rolloutPercent, normalized.version, this.now()]
    const claims = profileClaims(normalized, expected, catalog)
    // The exact saved bytes include any incarnation marker. Both the row
    // snapshot and the other rows' claims are checked by the write itself.
    const result = snapshot
      ? await this.db.prepare(`UPDATE model_profiles SET profile_json = ?, active = ?, rollout_percent = ?, version = ?, updated_at = ?
          WHERE id = ? AND profile_json = ? AND ${PROFILE_CLAIMS_AVAILABLE}`).bind(...values, profile.id, snapshot.json, ...claims).run()
      : await this.db.prepare(`INSERT INTO model_profiles (id, profile_json, active, rollout_percent, version, updated_at)
          SELECT ?, ?, ?, ?, ?, ? WHERE ${PROFILE_CLAIMS_AVAILABLE} ON CONFLICT(id) DO NOTHING`).bind(profile.id, ...values, ...claims).run()
    return result.meta.changes === 1
  }

  async setActiveProfile(profileId: string, rolloutPercent: number): Promise<readonly string[] | undefined> {
    const active = rolloutPercent > 0 ? 1 : 0
    // Patch only rollout fields. Determine displaced actives from the same current
    // rows as the UPDATE so an activation cannot race an edit or a second rollout.
    const { results } = await this.db.prepare(`UPDATE model_profiles AS profile SET
      profile_json = json_set(profile_json, '$.active', json(CASE WHEN profile.id = ? AND ? = 1 THEN 'true' ELSE 'false' END),
        '$.rolloutPercent', CASE WHEN profile.id = ? THEN ? ELSE 0 END, '$.version', version + 1),
      active = CASE WHEN profile.id = ? THEN ? ELSE 0 END,
      rollout_percent = CASE WHEN profile.id = ? THEN ? ELSE 0 END,
      version = version + 1, updated_at = ?
      WHERE profile.id = ? OR (? = 1 AND profile.active = 1 AND EXISTS (
        SELECT 1 FROM model_profiles AS target WHERE target.id = ? AND (
          coalesce(json_extract(profile.profile_json, '$.meshId'), 'default') = coalesce(json_extract(target.profile_json, '$.meshId'), 'default')
          OR EXISTS (SELECT 1 FROM json_each(profile.profile_json, '$.publicAliases') AS alias
                     JOIN json_each(target.profile_json, '$.publicAliases') AS target_alias ON alias.value = target_alias.value)
        )
      )) RETURNING id`)
      .bind(profileId, active, profileId, rolloutPercent, profileId, active, profileId, rolloutPercent,
        this.now(), profileId, active, profileId).all<{ id: string }>()
    const ids = results.map((row) => row.id)
    return ids.includes(profileId) ? ids.filter((id) => id !== profileId).sort() : undefined
  }

  async deleteProfile(profileId: string): Promise<void> {
    await this.db.prepare('DELETE FROM model_profiles WHERE id = ?').bind(profileId).run()
  }

  async listNodes(now: number): Promise<readonly NodeRecord[]> {
    const rows = await this.db.prepare('SELECT node_json, in_flight FROM nodes ORDER BY id').all<NodeRow>()
    // A revoked node is a tombstone: its credentials are stripped and it is on its way out.
    // Exclude it from every fleet listing so it never reappears in the console or API, even
    // when a mid-revoke failure leaves the row behind (deleteNode is the last, non-fail-closed step).
    return (rows.results ?? []).map((row) => materializeNode(nodeFromRow(row), now)).filter((node) => node.status !== 'revoked')
  }

  async getNode(nodeId: string): Promise<NodeRecord | undefined> {
    const row = await this.db.prepare('SELECT node_json, in_flight FROM nodes WHERE id = ?').bind(nodeId).first<NodeRow>()
    return row ? nodeFromRow(row) : undefined
  }

  async upsertNode(node: NodeRecord): Promise<void> {
    await this.db.prepare('INSERT OR REPLACE INTO nodes (id, node_json, status, mesh_ip, inference_port, in_flight, capacity, last_seen_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)')
      .bind(node.id, JSON.stringify({ ...node, _membershipGeneration: node[membershipGeneration] }), node.status, node.meshIp, node.inferencePort, node.inFlight, node.capacity, node.lastSeenAt, this.now())
      .run()
  }

  async patchNodeOperator(nodeId: string, patch: NodeOperatorPatch, audit: OperatorAudit): Promise<NodeRecord | undefined> {
    const changesMembership = patch.meshId !== undefined || patch.deactivated !== undefined
    for (;;) {
      const current = changesMembership ? await this.getNode(nodeId) : undefined
      if (changesMembership && (!current || current.status === 'revoked')) return undefined
      const transition = current && nodeMembershipTransition(current, patch, audit)
      const fields = transition ? { ...patch, _membershipGeneration: transition.id } : patch
      // Match the source generation at commit, not just its mesh: an overlapping
      // withdrawal may have returned to the same mesh since the read. Invalidate
      // Strata telemetry from the row being updated, not the earlier snapshot.
      const write = this.db.prepare(`UPDATE nodes SET node_json = json_patch(
        CASE WHEN ? = 1 AND (json_extract(node_json, '$.runtime') = 'strata'
            OR json_extract(node_json, '$.metrics.runtimeKind') = 'strata')
          THEN json_remove(node_json, '$.metrics') ELSE node_json END, ?), updated_at = ?
        WHERE id = ? AND status <> 'revoked' AND (? = 0 OR (
          json_extract(node_json, '$._membershipGeneration') IS ?
          AND json_extract(node_json, '$.nodeTokenVerifier') IS ?))
        RETURNING node_json, in_flight`)
        .bind(transition ? 1 : 0, JSON.stringify(fields), this.now(), nodeId, changesMembership ? 1 : 0,
          current?.[membershipGeneration] ?? null, current?.nodeTokenVerifier ?? null)
      if (!transition) {
        const row = await write.first<NodeRow>()
        if (row) return nodeFromRow(row)
        if (!changesMembership) return undefined
        continue
      }
      // The new generation identifies this specific successful CAS inside the same D1
      // transaction. The pending departure survives retries, reactivation and row replacement.
      const committed = `EXISTS (SELECT 1 FROM nodes WHERE id = ? AND json_extract(node_json, '$._membershipGeneration') = ?)`
      const statements = [write, ...transition.events.map((event) => this.db.prepare(`INSERT INTO audit_events (id, event_json, type, at, actor, target)
        SELECT ?, ?, ?, ?, ?, ? WHERE ${committed}`)
        .bind(event.id, JSON.stringify(event), event.type, event.at, event.actor, nodeId, nodeId, transition.id))]
      if (transition.departure) statements.push(this.db.prepare(`INSERT INTO router_config (key, value_json, updated_at)
        SELECT ?, ?, ? WHERE ${committed}`)
        .bind(departureKeyPrefix(nodeId) + transition.id, JSON.stringify(transition.departure), this.now(), nodeId, transition.id))
      const [result] = await this.db.batch<NodeRow>(statements)
      const row = result?.results[0]
      if (row) return nodeFromRow(row)
    }
  }

  async listMeshDepartures(nodeId: string): Promise<readonly PendingMeshDeparture[]> {
    const prefix = departureKeyPrefix(nodeId)
    // The exclusive upper bound replaces the terminal colon with its ASCII successor.
    const rows = await this.db.prepare('SELECT value_json FROM router_config WHERE key >= ? AND key < ? ORDER BY updated_at, key')
      .bind(prefix, `${prefix.slice(0, -1)};`).all<{ value_json: string }>()
    return rows.results.map(({ value_json }) => parseJson<PendingMeshDeparture>(value_json))
  }

  async completeMeshDeparture(nodeId: string, id: string): Promise<void> {
    await this.db.prepare('DELETE FROM router_config WHERE key = ?').bind(departureKeyPrefix(nodeId) + id).run()
  }

  async readNodeDirectives(nodeId: string, _now: number, legacy?: LegacyNodeCredential, bootstrap?: MeshBootstrapFence): Promise<NodeDirectiveSnapshot> {
    const statements = [
      this.db.prepare(`SELECT node_json, in_flight, ${legacy ? legacyNodeCredentialCurrent() : '1'} AS credential_current FROM nodes WHERE id = ?`)
        .bind(...(legacy ? [...legacyCredentialBindings(legacy, nodeId), this.now()] : []), nodeId),
      this.db.prepare('SELECT profile_json FROM model_profiles ORDER BY id')
    ]
    if (bootstrap) statements.push(
      this.db.prepare('SELECT value_json FROM router_config WHERE key = ?').bind(`mesh_state:${bootstrap.profile.id}`),
      this.db.prepare('SELECT node_json, in_flight FROM nodes WHERE id IN (SELECT value FROM json_each(?))')
        .bind(JSON.stringify(bootstrap.members.map(({ nodeId }) => nodeId)))
    )
    // D1 batch is transactional; these reads must not observe different membership,
    // profile, credential or rotation commits while authorizing the same response.
    const [nodes, catalog, mesh, members] = await this.db.batch(statements)
    if (!nodes || !catalog) throw new Error('incomplete node directive snapshot')
    const row = nodes.results[0] as (NodeRow & { credential_current: number }) | undefined
    const profiles = (catalog.results as { profile_json: string }[]).map(({ profile_json }) => profileFromJson(profile_json))
    const currentProfile = bootstrap && profiles.find(({ id }) => id === bootstrap.profile.id)
    const expectedProfile = bootstrap && profileSnapshots.get(bootstrap.profile)
    const envelopeJson = (mesh?.results[0] as { value_json: string } | undefined)?.value_json
    return {
      node: row && nodeFromRow(row), profiles, legacyCredentialCurrent: row?.credential_current === 1,
      bootstrapCurrent: Boolean(bootstrap && currentProfile && expectedProfile && mesh && members &&
        profileSnapshots.get(currentProfile)?.json === expectedProfile.json && envelopeJson === JSON.stringify(bootstrap.envelope) &&
        matchesMeshMembers((members.results as NodeRow[]).map(nodeFromRow), bootstrap))
    }
  }

  async updateNodeHeartbeat(update: NodeHeartbeatUpdate, verifier: string | undefined, generation: string | undefined, legacy?: LegacyNodeCredential): Promise<NodeRecord | undefined> {
    const { id, displayName, metrics, reloadNonceEcho, lastSeenAt, ...fields } = update
    const strataReport = update.runtime === 'strata' || metrics?.runtimeKind === 'strata'
    const metricsJson = metrics === undefined ? null : JSON.stringify(metrics)
    const now = this.now()
    // An obsolete Strata heartbeat may renew the lease and acknowledge reload,
    // but cannot change the current report. Evaluate both against the row at
    // execution and use the same lease for the JSON and the indexed column.
    const row = await this.db.prepare(`UPDATE nodes SET
      (node_json, status, mesh_ip, inference_port, capacity, last_seen_at, updated_at) = (
        SELECT json_set(json_patch(
          CASE WHEN stale THEN node_json ELSE json_patch(
            CASE WHEN ? IS NOT NULL THEN json_set(node_json, '$.metrics', json(?))
              WHEN ? = 'strata' OR json_extract(node_json, '$.runtime') = 'strata'
                OR json_extract(node_json, '$.metrics.runtimeKind') = 'strata' THEN json_remove(node_json, '$.metrics')
              ELSE node_json END,
            json_patch(?, json_object('displayName', coalesce(nullif(json_extract(node_json, '$.displayName'), ''), ?)))
          ) END,
          CASE WHEN json_extract(node_json, '$.reloadNonce') = ? THEN '{"reloadNonce":""}' ELSE '{}' END
        ), '$.lastSeenAt', lease),
        CASE WHEN stale THEN status ELSE ? END,
        CASE WHEN stale THEN mesh_ip ELSE ? END,
        CASE WHEN stale THEN inference_port ELSE ? END,
        CASE WHEN stale THEN capacity ELSE ? END,
        lease, ?
        FROM (
          SELECT stale, CASE WHEN stale THEN max(last_seen_at, reported_at) ELSE reported_at END AS lease
          FROM (SELECT ? AS reported_at, ? = 1 AND (
            json_extract(node_json, '$._membershipGeneration') IS NOT ? OR json_extract(node_json, '$.deactivated') IS 1
          ) AS stale)
        )
      )
      WHERE id = ? AND status <> 'revoked' AND json_extract(node_json, '$.nodeTokenVerifier') IS ?
        ${legacy ? `AND ${legacyNodeCredentialCurrent("CAST(ROUND(unixepoch('subsec') * 1000) AS INTEGER)")}` : ''}
      RETURNING node_json, in_flight`)
      .bind(metricsJson, metricsJson, update.runtime, JSON.stringify(fields), displayName, reloadNonceEcho || null,
        update.status, update.meshIp, update.inferencePort, update.capacity, now, lastSeenAt, strataReport ? 1 : 0, generation ?? null,
        id, verifier ?? null, ...(legacy ? legacyCredentialBindings(legacy, id) : []))
      .first<NodeRow>()
    return row ? nodeFromRow(row) : undefined
  }

  async unregisterNode(nodeId: string, now: number, verifier: string | undefined): Promise<boolean> {
    const result = await this.db.prepare(`UPDATE nodes SET
        node_json = json_set(node_json, '$.status', 'offline', '$.inFlight', 0, '$.lastSeenAt', ?),
        status = 'offline', in_flight = 0, last_seen_at = ?, updated_at = ?
      WHERE id = ? AND status <> 'revoked' AND json_extract(node_json, '$.nodeTokenVerifier') IS ?`)
      .bind(now, now, this.now(), nodeId, verifier ?? null).run()
    return result.meta.changes === 1
  }

  async getDirectSession(affinityKey: string): Promise<DirectSessionRecord | undefined> {
    const row = await this.db.prepare('SELECT affinity_key, profile_id, public_model, node_id, user_hash, session_hash, created_at, updated_at, expires_at, failover_count FROM direct_sessions WHERE affinity_key = ?')
      .bind(affinityKey)
      .first<DirectSessionRow>()
    return row ? directSessionFromRow(row) : undefined
  }

  async putDirectSession(session: DirectSessionRecord): Promise<void> {
    await this.db.prepare('INSERT OR REPLACE INTO direct_sessions (affinity_key, profile_id, public_model, node_id, user_hash, session_hash, created_at, updated_at, expires_at, failover_count) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)')
      .bind(session.affinityKey, session.profileId, session.publicModel, session.nodeId, session.userHash, session.sessionHash, session.createdAt, session.updatedAt, session.expiresAt, session.failoverCount)
      .run()
  }

  async revokeNode(nodeId: string, now: number): Promise<NodeRecord | undefined> {
    const row = await this.db.prepare(`UPDATE nodes SET node_json = json_remove(
        json_set(node_json, '$.status', 'revoked', '$.failurePenaltyUntil', ?), '$.nodeTokenVerifier', '$.upstreamTokenVerifier'),
      status = 'revoked', updated_at = ? WHERE id = ? RETURNING node_json, in_flight`)
      .bind(now + 31536000000, this.now(), nodeId).first<NodeRow>()
    return row ? nodeFromRow(row) : undefined
  }

  async deleteNode(nodeId: string): Promise<void> {
    await this.db.prepare('DELETE FROM nodes WHERE id = ?').bind(nodeId).run()
  }

  async getToken(kind: CredentialKind, id: string): Promise<TokenRecord | undefined> {
    const row = await this.db.prepare('SELECT id, kind, verifier, active, node_id, created_at, expires_at FROM tokens WHERE kind = ? AND id = ?').bind(kind, id).first<TokenRow>()
    return row ? tokenFromRow(row) : undefined
  }

  async putToken(token: TokenRecord): Promise<void> {
    await this.db.prepare('INSERT OR REPLACE INTO tokens (kind, id, verifier, active, node_id, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)')
      .bind(token.kind, token.id, token.verifier, token.active ? 1 : 0, token.nodeId ?? null, token.createdAt, token.expiresAt ?? null)
      .run()
  }

  async revokeToken(kind: CredentialKind, id: string, _now: number): Promise<void> {
    await this.db.prepare('UPDATE tokens SET active = 0 WHERE kind = ? AND id = ?').bind(kind, id).run()
  }

  async listTokens(kind?: CredentialKind): Promise<readonly TokenRecord[]> {
    const stmt = kind
      ? this.db.prepare('SELECT id, kind, verifier, active, node_id, created_at, expires_at FROM tokens WHERE kind = ? ORDER BY created_at DESC').bind(kind)
      : this.db.prepare('SELECT id, kind, verifier, active, node_id, created_at, expires_at FROM tokens ORDER BY created_at DESC')
    const rows = await stmt.all<TokenRow>()
    return (rows.results ?? []).map(tokenFromRow)
  }

  async putMeshStateIfCurrent(profileId: string, value: EncryptedEnvelope, expected: EncryptedEnvelope | undefined, reporter?: MeshStateReporter, pruneAudit: readonly AuditEvent[] = []): Promise<boolean> {
    const key = `mesh_state:${profileId}`
    const now = this.now()
    const eligibility = reporter ? `AND EXISTS (SELECT 1 FROM nodes
      WHERE id = ? AND status <> 'revoked' AND last_seen_at = ?
        AND json_extract(node_json, '$.deactivated') IS NOT 1
        AND json_extract(node_json, '$.nodeTokenVerifier') IS ?
        AND json_extract(node_json, '$._membershipGeneration') IS ?
        AND json_extract(node_json, '$.runtime') = 'meshllm'
        AND coalesce(json_extract(node_json, '$.meshId'), '${DEFAULT_MESH_ID}') = ?
        AND EXISTS (SELECT 1 FROM json_each(node_json, '$.activeProfileIds') WHERE value = ?)
        ${reporter.legacyCredential ? `AND ${legacyNodeCredentialCurrent()}` : ''})` : ''
    // Encryption can yield between reading and writing. Compare its original envelope and
    // the reporting node in the same statement that publishes the replacement.
    const write = this.db.prepare(`INSERT INTO router_config (key, value_json, updated_at)
      SELECT ?, ?, ? WHERE (SELECT value_json FROM router_config WHERE key = ?) IS ? ${eligibility}
      ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`)
      .bind(key, JSON.stringify(value), now, key, expected === undefined ? null : JSON.stringify(expected),
        ...(reporter ? [reporter.id, reporter.lastSeenAt, reporter.nodeTokenVerifier ?? null, reporter[membershipGeneration] ?? null, reporter.meshId, profileId] : []),
        ...(reporter?.legacyCredential ? [...legacyCredentialBindings(reporter.legacyCredential, reporter.id), now] : []))
    if (!pruneAudit.length) return (await write.run()).meta.changes === 1
    // changes() refers to the immediately preceding CAS in the same D1 batch.
    // Insert all prune records together so any failure rolls back the state too.
    const audit = this.db.prepare(`INSERT INTO audit_events (id, event_json, type, at, actor, target)
      SELECT json_extract(value, '$.id'), value, json_extract(value, '$.type'),
        json_extract(value, '$.at'), json_extract(value, '$.actor'), json_extract(value, '$.target')
      FROM json_each(?) WHERE changes() = 1`).bind(JSON.stringify(pruneAudit))
    const [result] = await this.db.batch([write, audit])
    return result?.meta.changes === 1
  }

  private configWrite(key: string, value: unknown, now: number): D1PreparedStatement {
    return this.db.prepare('INSERT OR REPLACE INTO router_config (key, value_json, updated_at) VALUES (?, ?, ?)')
      .bind(key, JSON.stringify(value), now)
  }

  async putConfig(key: string, value: unknown): Promise<void> {
    await this.configWrite(key, value, this.now()).run()
    if (GATE_CONFIG_KEYS.has(key)) gateConfigCache.get(this.db)?.delete(key)
  }

  async putConfigsWithAudit(entries: readonly (readonly [string, unknown])[], audit: AuditEvent): Promise<void> {
    const now = this.now()
    await this.db.batch([...entries.map(([key, value]) => this.configWrite(key, value, now)), this.auditWrite(audit)])
    for (const [key] of entries) if (GATE_CONFIG_KEYS.has(key)) gateConfigCache.get(this.db)?.delete(key)
  }

  async getConfig<T>(key: string): Promise<T | undefined> {
    const cacheable = GATE_CONFIG_KEYS.has(key)
    if (cacheable) {
      const cached = gateConfigCache.get(this.db)?.get(key)
      if (cached && this.now() - cached.at < GATE_CONFIG_TTL_MS) return cached.value as T | undefined
    }
    const row = await this.db.prepare('SELECT value_json FROM router_config WHERE key = ?').bind(key).first<{ value_json: string }>()
    const value = row ? parseJson<T>(row.value_json) : undefined
    if (cacheable) {
      const perDb = gateConfigCache.get(this.db) ?? new Map<string, { at: number; value: unknown }>()
      perDb.set(key, { at: this.now(), value })
      gateConfigCache.set(this.db, perDb)
    }
    return value
  }

  private auditWrite(event: AuditEvent): D1PreparedStatement {
    return this.db.prepare('INSERT INTO audit_events (id, event_json, type, at, actor, target) VALUES (?, ?, ?, ?, ?, ?)')
      .bind(event.id, JSON.stringify(event), event.type, event.at, event.actor, event.target ?? null)
  }

  async appendAudit(event: AuditEvent): Promise<void> {
    await this.auditWrite(event).run()
  }

  async listAudit(limit: number): Promise<readonly AuditEvent[]> {
    const rows = await this.db.prepare('SELECT event_json FROM audit_events ORDER BY at DESC LIMIT ?').bind(limit).all<{ event_json: string }>()
    return (rows.results ?? []).map((row) => parseJson<AuditEvent>(row.event_json))
  }

  async listEventsSince(sinceMs: number, sinceId: string, types: readonly string[] | undefined, limit: number): Promise<readonly AuditEvent[]> {
    const churnClause = `type NOT IN (${OPERATIONAL_EVENT_CHURN_TYPES.map(() => '?').join(', ')})`
    const clauses = sinceId ? ['(at > ? OR (at = ? AND id > ?))', churnClause] : ['at > ?', churnClause]
    const binds: unknown[] = sinceId ? [sinceMs, sinceMs, sinceId, ...OPERATIONAL_EVENT_CHURN_TYPES] : [sinceMs, ...OPERATIONAL_EVENT_CHURN_TYPES]
    if (types && types.length > 0) {
      clauses.push(`type IN (${types.map(() => '?').join(', ')})`)
      binds.push(...types)
    }
    binds.push(limit)
    const rows = await this.db
      .prepare(`SELECT event_json FROM audit_events WHERE ${clauses.join(' AND ')} ORDER BY at ASC, id ASC LIMIT ?`)
      .bind(...binds)
      .all<{ event_json: string }>()
    return (rows.results ?? []).map((row) => parseJson<AuditEvent>(row.event_json))
  }
}

interface NodeRow {
  readonly node_json: string
  readonly in_flight: number
}

interface DirectSessionRow {
  readonly affinity_key: string
  readonly profile_id: string
  readonly public_model: string
  readonly node_id: string
  readonly user_hash: string
  readonly session_hash: string
  readonly created_at: number
  readonly updated_at: number
  readonly expires_at: number
  readonly failover_count: number
}

interface TokenRow {
  readonly id: string
  readonly kind: CredentialKind
  readonly verifier: string
  readonly active: number
  readonly node_id: string | null
  readonly created_at: number
  readonly expires_at: number | null
}

function directSessionFromRow(row: DirectSessionRow): DirectSessionRecord {
  return {
    affinityKey: row.affinity_key,
    profileId: row.profile_id,
    publicModel: row.public_model,
    nodeId: row.node_id,
    userHash: row.user_hash,
    sessionHash: row.session_hash,
    createdAt: row.created_at,
    updatedAt: row.updated_at,
    expiresAt: row.expires_at,
    failoverCount: row.failover_count
  }
}

function tokenFromRow(row: TokenRow): TokenRecord {
  return {
    id: row.id,
    kind: row.kind,
    verifier: row.verifier,
    active: row.active === 1,
    createdAt: row.created_at,
    ...(row.node_id !== null ? { nodeId: row.node_id } : {}),
    ...(row.expires_at !== null ? { expiresAt: row.expires_at } : {})
  }
}

function nodeFromRow(row: NodeRow): NodeRecord {
  const { _membershipGeneration, ...node } = parseJson<NodeRecord & { _membershipGeneration?: string }>(row.node_json)
  return { ...node, inFlight: row.in_flight, ...(_membershipGeneration ? { [membershipGeneration]: _membershipGeneration } : {}) }
}

export const DEFAULT_PROFILES_SEEDED_KEY = 'default_profiles_seeded'

export function seedDefaultActivation(profile: ModelProfile, existing: readonly ModelProfile[], defaults: readonly ModelProfile[]): ModelProfile {
  if (!profile.active) return profile
  const defaultIds = new Set(defaults.map((item) => item.id))
  const claimed = existing.some((item) => item.active && !defaultIds.has(item.id) && item.publicAliases.some((alias) => profile.publicAliases.includes(alias)))
  return claimed ? { ...profile, active: false, rolloutPercent: 0 } : profile
}

// Per-mesh single-active activation (REQ-RUN-016): activating one model deactivates
// the other actives in ITS mesh, plus any alias-overlapping active anywhere — the
// alias-exclusive invariant must hold globally or getProfileByPublicModel resolves
// a shared alias arbitrarily. Other meshes' disjoint active models stay untouched.
export function singleActiveActivation(profiles: readonly ModelProfile[], profileId: string, rolloutPercent = 100): { readonly activated: ModelProfile; readonly deactivated: readonly ModelProfile[] } | undefined {
  const target = profiles.find((profile) => profile.id === profileId)
  if (!target) return undefined
  const targetMesh = target.meshId ?? 'default'
  return {
    activated: { ...target, active: rolloutPercent > 0, rolloutPercent, version: target.version + 1 },
    deactivated: profiles
      .filter((profile) => rolloutPercent > 0 && profile.id !== target.id && profile.active
        && ((profile.meshId ?? 'default') === targetMesh || profile.publicAliases.some((alias) => target.publicAliases.includes(alias))))
      .map((profile) => ({ ...profile, active: false, rolloutPercent: 0, version: profile.version + 1 }))
  }
}

export function materializeNode(node: NodeRecord, now: number): NodeRecord {
  const status = node.status === 'online' && now - node.lastSeenAt > 45_000 ? 'offline' : node.status
  return status === node.status ? node : { ...node, status }
}

function parseJson<T>(text: string): T {
  return JSON.parse(text) as T
}

/** @specanchor Target for the spec and documentation source anchors; deliberately has no runtime importer. */
export const STORE_ANCHORS = {
  REQ_SCH_001: 'REQ-SCH-001',
  REQ_RUN_002: 'REQ-RUN-002'
} as const
