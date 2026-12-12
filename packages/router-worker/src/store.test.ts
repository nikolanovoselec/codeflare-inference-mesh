import { describe, expect, it } from 'vitest'
import { DEFAULT_MODEL_PROFILES, nodeMeshId, profileMeshId } from './profiles'
import { StoreScheduler } from './scheduler'
import { D1Store, singleActiveActivation } from './store'
import { MemoryStore, nodeFixture } from './test-helpers'
import type { AuditEvent, ModelProfile, TokenRecord } from './types'

type Row = Record<string, unknown>

class FakeD1Database {
  configSelects = 0
  readonly config = new Map<string, Row>()
  readonly tokens = new Map<string, Row>()
  readonly profiles = new Map<string, Row>()
  readonly nodes = new Map<string, Row>()
  audit: readonly Row[] = []

  prepare(query: string): FakeD1Statement {
    return new FakeD1Statement(this, query)
  }
}

class FakeD1Statement {
  private readonly query: string

  constructor(private readonly db: FakeD1Database, query: string, private readonly values: readonly unknown[] = []) {
    this.query = query.replace(/\s+/g, ' ').trim()
  }

  bind(...values: readonly unknown[]): FakeD1Statement {
    return new FakeD1Statement(this.db, this.query, values)
  }

  async run(): Promise<D1Result> {
    const q = this.query
    const values = this.values

    if (q.startsWith('INSERT OR REPLACE INTO router_config')) {
      this.db.config.set(text(values[0]), { value_json: text(values[1]), updated_at: number(values[2]) })
      return ok()
    }
    if (q.startsWith('INSERT OR REPLACE INTO tokens')) {
      const row = {
        kind: text(values[0]),
        id: text(values[1]),
        verifier: text(values[2]),
        active: number(values[3]),
        node_id: nullableText(values[4]),
        created_at: number(values[5]),
        expires_at: nullableNumber(values[6])
      }
      this.db.tokens.set(tokenKey(row.kind, row.id), row)
      return ok()
    }
    if (q.startsWith('UPDATE tokens SET active = 0')) {
      const key = tokenKey(text(values[0]), text(values[1]))
      const row = this.db.tokens.get(key)
      if (row) this.db.tokens.set(key, { ...row, active: 0 })
      return ok()
    }
    if (q.startsWith('INSERT OR REPLACE INTO model_profiles') || q.startsWith('INSERT INTO model_profiles')) {
      if (q.endsWith('ON CONFLICT(id) DO NOTHING') && this.db.profiles.has(text(values[0]))) return ok(0)
      this.db.profiles.set(text(values[0]), { profile_json: text(values[1]), active: number(values[2]), rollout_percent: number(values[3]), version: number(values[4]), updated_at: number(values[5]) })
      return ok(1)
    }
    if (q.startsWith('UPDATE model_profiles SET')) {
      const id = text(values[5])
      if (this.db.profiles.get(id)?.profile_json !== values[6]) return ok(0)
      this.db.profiles.set(id, { profile_json: text(values[0]), active: number(values[1]), rollout_percent: number(values[2]), version: number(values[3]), updated_at: number(values[4]) })
      return ok(1)
    }
    if (q === 'DELETE FROM model_profiles WHERE id = ?') return ok(this.db.profiles.delete(text(values[0])) ? 1 : 0)
    if (q.startsWith('INSERT OR REPLACE INTO nodes')) {
      this.db.nodes.set(text(values[0]), { node_json: text(values[1]), status: text(values[2]), mesh_ip: text(values[3]), inference_port: number(values[4]), in_flight: number(values[5]), capacity: number(values[6]), last_seen_at: number(values[7]), updated_at: number(values[8]) })
      return ok()
    }
    if (q.startsWith('UPDATE nodes SET')) {
      const id = text(values[7])
      const existing = this.db.nodes.get(id)
      const inFlight = number(existing?.in_flight ?? 0)
      this.db.nodes.set(id, { node_json: text(values[0]), status: text(values[1]), mesh_ip: text(values[2]), inference_port: number(values[3]), capacity: number(values[4]), last_seen_at: number(values[5]), updated_at: number(values[6]), in_flight: inFlight })
      return ok()
    }
    if (q.startsWith('INSERT INTO audit_events')) {
      this.db.audit = [...this.db.audit, { id: text(values[0]), event_json: text(values[1]), type: text(values[2]), at: number(values[3]), actor: text(values[4]), target: nullableText(values[5]) }]
      return ok()
    }

    throw new Error(`Unhandled D1 run query: ${q}`)
  }

  async first<T = unknown>(): Promise<T | null> {
    const rows = (await this.all<T>()).results ?? []
    return rows[0] ?? null
  }

  async all<T = unknown>(): Promise<D1Result<T>> {
    return { ...ok(), results: this.selectRows() as T[] } as D1Result<T>
  }

  private selectRows(): readonly Row[] {
    const q = this.query
    const values = this.values

    if (q === 'SELECT value_json FROM router_config WHERE key = ?') {
      this.db.configSelects += 1
      return maybe(this.db.config.get(text(values[0])), ['value_json'])
    }
    if (q === 'SELECT id, kind, verifier, active, node_id, created_at, expires_at FROM tokens WHERE kind = ? AND id = ?') {
      return maybe(this.db.tokens.get(tokenKey(text(values[0]), text(values[1]))))
    }
    if (q === 'SELECT id, kind, verifier, active, node_id, created_at, expires_at FROM tokens WHERE kind = ? ORDER BY created_at DESC') {
      return [...this.db.tokens.values()].filter((row) => row.kind === text(values[0])).sort(desc('created_at'))
    }
    if (q === 'SELECT id, kind, verifier, active, node_id, created_at, expires_at FROM tokens ORDER BY created_at DESC') {
      return [...this.db.tokens.values()].sort(desc('created_at'))
    }
    if (q === 'SELECT profile_json FROM model_profiles WHERE active = 1') {
      return [...this.db.profiles.values()].filter((row) => row.active === 1).map((row) => pick(row, ['profile_json']))
    }
    if (q === 'SELECT profile_json FROM model_profiles WHERE id = ?') {
      return maybe(this.db.profiles.get(text(values[0])), ['profile_json'])
    }
    if (q === 'SELECT profile_json FROM model_profiles ORDER BY id') {
      return [...this.db.profiles.entries()].sort(([left], [right]) => left.localeCompare(right)).map(([, row]) => pick(row, ['profile_json']))
    }
    if (q === 'SELECT node_json, in_flight FROM nodes ORDER BY id') {
      return [...this.db.nodes.entries()].sort(([left], [right]) => left.localeCompare(right)).map(([, row]) => pick(row, ['node_json', 'in_flight']))
    }
    if (q === 'SELECT node_json, in_flight FROM nodes WHERE id = ?') {
      return maybe(this.db.nodes.get(text(values[0])), ['node_json', 'in_flight'])
    }
    if (q === 'SELECT event_json FROM audit_events ORDER BY at DESC LIMIT ?') {
      return [...this.db.audit].sort(desc('at')).slice(0, number(values[0])).map((row) => pick(row, ['event_json']))
    }

    throw new Error(`Unhandled D1 select query: ${q}`)
  }
}

function ok(changes = 0): D1Result {
  return { success: true, meta: { changes } } as D1Result
}

function tokenKey(kind: string, id: string): string {
  return `${kind}:${id}`
}

function text(value: unknown): string {
  return String(value)
}

function nullableText(value: unknown): string | null {
  return value === null || value === undefined ? null : String(value)
}

function number(value: unknown): number {
  return Number(value)
}

function nullableNumber(value: unknown): number | null {
  return value === null || value === undefined ? null : Number(value)
}

function maybe(row: Row | undefined, keys?: readonly string[]): readonly Row[] {
  return row ? [keys ? pick(row, keys) : row] : []
}

function pick(row: Row, keys: readonly string[]): Row {
  return Object.fromEntries(keys.map((key) => [key, row[key]]))
}

function desc(key: string): (left: Row, right: Row) => number {
  return (left, right) => number(right[key]) - number(left[key])
}

describe('D1 store behavioral contracts', () => {
  it('REQ-SCH-001 REQ-SCH-002 persists durable router state and reselects the eligible node from D1', async () => {
    const db = new FakeD1Database()
    const writer = new D1Store(db as unknown as D1Database, () => 1_700_000_000_000)
    // The starter smoke profile: the single shipped default, active, so it is the
    // one getProfileByPublicModel('codeflare-mesh') (WHERE active = 1) resolves to.
    const profile = DEFAULT_MODEL_PROFILES[0]!
    const node = nodeFixture({ nodeTokenVerifier: 'sha256:node-token', upstreamTokenVerifier: 'sha256:upstream-token' })
    const config = { setupComplete: true, defaultPublicModel: 'codeflare-mesh', resources: { d1DatabaseId: 'd1-a', workerName: 'router-a' } }
    const providerToken: TokenRecord = { kind: 'provider', id: 'provider-a', verifier: 'sha256:provider', active: true, createdAt: 1_700_000_000_001 }
    const adminToken: TokenRecord = { kind: 'admin', id: 'admin-a', verifier: 'sha256:admin', active: true, createdAt: 1_700_000_000_002 }
    const setupToken: TokenRecord = { kind: 'setup', id: 'setup-a', verifier: 'sha256:setup', active: true, nodeId: 'node-a', createdAt: 1_700_000_000_003, expiresAt: 1_700_000_060_000 }
    const audit: AuditEvent = { id: 'audit-a', type: 'setup.completed', at: 1_700_000_000_010, actor: 'admin', target: 'router', detail: { workerName: 'router-a' } }

    await writer.putConfig('setup', config)
    await writer.putToken(providerToken)
    await writer.putToken(adminToken)
    await writer.putToken(setupToken)
    await writer.setProfile(profile)
    await writer.upsertNode(node)
    await writer.appendAudit(audit)

    const reader = new D1Store(db as unknown as D1Database, () => 1_700_000_000_020)
    // A fresh scheduler over the same D1 reloads state and reselects the persisted, eligible node.
    const selection = await new StoreScheduler(reader).selectEntryNode({ publicModel: 'codeflare-mesh', now: 1_700_000_000_020 })

    expect(await reader.getConfig('setup')).toEqual(config)
    expect(await reader.getToken('provider', 'provider-a')).toEqual(providerToken)
    expect(await reader.getToken('admin', 'admin-a')).toEqual(adminToken)
    expect(await reader.getToken('setup', 'setup-a')).toEqual(setupToken)
    expect(await reader.getProfileByPublicModel('codeflare-mesh')).toEqual(profile)
    expect(await reader.listProfiles()).toEqual([profile])
    expect(await reader.getNode('node-a')).toEqual(node)
    expect(await reader.listAudit(1)).toEqual([audit])
    expect(selection.node?.id).toBe('node-a')
    expect(selection.profile?.upstreamModel).toBe(profile.upstreamModel)
  })

  it('REQ-RUN-026 conditionally stores a profile without overwriting a competing generation or recreating a deleted row', async () => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1)
    const initial = { ...DEFAULT_MODEL_PROFILES[0]!, id: 'strata-conditional', version: 1 }
    const changed = { ...initial, version: 2, displayName: 'Committed edit' }
    expect(await store.setProfileIfCurrent(initial, null)).toBe(true)
    expect(await store.setProfileIfCurrent({ ...initial, displayName: 'Concurrent insert' }, null)).toBe(false)
    expect(await store.setProfileIfCurrent(changed, initial)).toBe(true)
    expect(await store.setProfileIfCurrent({ ...changed, displayName: 'Stale edit' }, initial)).toBe(false)
    expect(await store.getProfileById(initial.id)).toMatchObject(changed)
    await store.deleteProfile(initial.id)
    expect(await store.setProfileIfCurrent({ ...changed, version: 3 }, changed)).toBe(false)
    const recreated = { ...initial, displayName: 'New profile' }
    expect(await store.setProfileIfCurrent(recreated, null)).toBe(true)
    expect(await store.setProfileIfCurrent(changed, initial)).toBe(false)
    expect(await store.getProfileById(initial.id)).toMatchObject(recreated)
  })

  it('REQ-SEC-002 listNodes excludes revoked tombstone rows that getNode can still reach', async () => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1_700_000_000_000)
    await store.upsertNode(nodeFixture({ id: 'live', status: 'online' }))
    await store.upsertNode(nodeFixture({ id: 'ghost', status: 'online' }))
    await store.revokeNode('ghost', 1_700_000_000_000)

    // The revoked row is still persisted (getNode reaches it for idempotent cleanup) ...
    expect((await store.getNode('ghost'))?.status).toBe('revoked')
    // ... but listNodes drops it, so it never reappears in any fleet listing.
    expect((await store.listNodes(1_700_000_000_000)).map((node) => node.id)).toEqual(['live'])
  })

  it('REQ-RUN-016 coerces stored profiles and nodes without meshId to the default mesh', async () => {
    const store = new MemoryStore()
    const { meshId: _meshId, ...legacy } = DEFAULT_MODEL_PROFILES[0]!
    void _meshId
    await store.setProfile(legacy as ModelProfile)

    expect((await store.listProfiles())[0]?.meshId).toBe('default')
    expect(profileMeshId(legacy as ModelProfile)).toBe('default')
    expect(nodeMeshId(nodeFixture({}))).toBe('default')
    expect(nodeMeshId({ ...nodeFixture({}), meshId: 'development' })).toBe('development')
  })

  it('REQ-RUN-021 round-trips a stored vllm profile without meshllm repatriation', async () => {
    // The unknown-runtime fallback rewrites profiles to meshllm on read; a stored
    // vllm profile crossing it would be silently converted into a mesh profile —
    // the data-loss path a router rollback after vllm profiles exist would take.
    // The vllm normalize arm must run before that fallback. REQ-RUN-021.
    const vllmProfile: ModelProfile = {
      id: 'custom-org-model-vllm',
      displayName: 'Direct vLLM',
      publicAliases: ['codeflare-mesh', 'org-model'],
      upstreamModel: 'org/model',
      sourceMode: 'vllm-hf',
      contextWindow: 32768,
      runtime: 'vllm',
      vllm: { hfRepo: 'org/model', bindPort: 4400, contextWindow: 32768 },
      version: 1,
      rolloutPercent: 100,
      active: true,
      meshId: 'default'
    }
    const db = new FakeD1Database()
    await new D1Store(db as unknown as D1Database, () => 1_700_000_000_000).setProfile(vllmProfile)

    const read = (await new D1Store(db as unknown as D1Database, () => 1_700_000_000_010).listProfiles())[0]!
    expect(read.runtime).toBe('vllm')
    expect(read.sourceMode).toBe('vllm-hf')
    expect(read.vllm).toMatchObject({ hfRepo: 'org/model', bindPort: 4400, contextWindow: 32768 })
    expect(read.meshllm).toBeUndefined()
    expect((await new D1Store(db as unknown as D1Database, () => 1_700_000_000_020).getProfileByPublicModel('org-model'))?.runtime).toBe('vllm')
  })

  it('REQ-RUN-002 ships only the starter profile and seeds it exactly once', async () => {
    expect(DEFAULT_MODEL_PROFILES.map((profile) => profile.id)).toEqual(['mesh-smoke-qwen25-1.5b'])

    const store = new MemoryStore()
    await store.seedDefaultProfiles(DEFAULT_MODEL_PROFILES)
    expect((await store.listProfiles()).map((profile) => profile.id)).toEqual(['mesh-smoke-qwen25-1.5b'])

    // Deleting the starter sticks: the seeded marker blocks resurrection on later boots.
    await store.deleteProfile('mesh-smoke-qwen25-1.5b')
    await store.seedDefaultProfiles(DEFAULT_MODEL_PROFILES)
    expect(await store.listProfiles()).toEqual([])
  })

  it('REQ-RUN-002 first seed yields an inactive starter when an active custom already owns its alias', async () => {
    const store = new MemoryStore()
    const custom: ModelProfile = { ...DEFAULT_MODEL_PROFILES[0]!, id: 'custom-owner', publicAliases: ['codeflare-mesh', 'owner'], version: 3 }
    await store.setProfile(custom)
    await store.seedDefaultProfiles(DEFAULT_MODEL_PROFILES)

    const starter = (await store.listProfiles()).find((profile) => profile.id === 'mesh-smoke-qwen25-1.5b')
    expect(starter).toMatchObject({ active: false, rolloutPercent: 0 })
    expect((await store.getProfileByPublicModel('codeflare-mesh'))?.id).toBe('custom-owner')
  })

  it('REQ-RUN-016 activation deactivates only same-mesh and alias-overlapping actives', () => {
    const base = DEFAULT_MODEL_PROFILES[0]!
    const profiles: readonly ModelProfile[] = [
      { ...base, id: 'a', publicAliases: ['codeflare-mesh', 'shared'], active: false, rolloutPercent: 0, meshId: 'default', version: 1 },
      { ...base, id: 'a2', publicAliases: ['codeflare-mesh', 'other'], active: true, rolloutPercent: 100, meshId: 'default', version: 1 },
      { ...base, id: 'b', publicAliases: ['codeflare-mesh-development', 'b'], active: true, rolloutPercent: 100, meshId: 'development', version: 1 },
      { ...base, id: 'c', publicAliases: ['codeflare-mesh-operations', 'shared'], active: true, rolloutPercent: 100, meshId: 'operations', version: 1 }
    ]

    const activation = singleActiveActivation(profiles, 'a')!
    expect(activation.activated).toMatchObject({ id: 'a', active: true, rolloutPercent: 100, version: 2 })
    // a2 shares the mesh; c shares the 'shared' alias from another mesh; b is untouched.
    expect(activation.deactivated.map((profile) => profile.id).sort()).toEqual(['a2', 'c'])
    expect(activation.deactivated.every((profile) => !profile.active && profile.rolloutPercent === 0 && profile.version === 2)).toBe(true)
  })

  it('gate config cache elides D1 reads within the TTL and invalidates on write', async () => {
    const db = new FakeD1Database()
    let now = 1_700_000_000_000
    const store = new D1Store(db as unknown as D1Database, () => now)
    await store.putConfig('setup_state', { phase: 'claimed' })

    expect(await store.getConfig('setup_state')).toEqual({ phase: 'claimed' })
    expect(await store.getConfig('setup_state')).toEqual({ phase: 'claimed' })
    expect(db.configSelects).toBe(1)

    await store.putConfig('setup_state', { phase: 'complete' })
    expect(await store.getConfig('setup_state')).toEqual({ phase: 'complete' })
    expect(db.configSelects).toBe(2)

    now += 5001
    expect(await store.getConfig('setup_state')).toEqual({ phase: 'complete' })
    expect(db.configSelects).toBe(3)

    await store.getConfig('setup')
    await store.getConfig('setup')
    expect(db.configSelects).toBe(5)
  })
})
