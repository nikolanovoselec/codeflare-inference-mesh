import { readFileSync } from 'node:fs'
import { DatabaseSync, type SQLInputValue } from 'node:sqlite'
import { describe, expect, it } from 'vitest'
import { createTokenRecord, hashToken } from './auth'
import { decryptJson, encryptJson, importMeshStateKey, type EncryptedEnvelope } from './mesh-crypto'
import { electSeedIfAbsent, removeNodeMeshTokens, type MeshStateRecord } from './mesh-state'
import { buildCustomProfile, buildDuplicateProfile, DEFAULT_MODEL_PROFILES, nodeMeshId, profileMeshId } from './profiles'
import { bearer, githubReleasesFetcher, heartbeatBody, MESH_STATE_KEY_B64, mintKey, routerFixture } from './router-test-support'
import { desiredRuntimeVersions, handleRuntimeVersionsSelect } from './runtime-versions'
import { StoreScheduler } from './scheduler'
import { D1Store, singleActiveActivation } from './store'
import { MemoryStore, nodeFixture } from './test-helpers'
import type { AuditEvent, ModelProfile, NodeRecord, TokenRecord } from './types'

class FakeD1Database {
  configSelects = 0
  readonly sql = new DatabaseSync(':memory:')
  statementTimeMs = 1_700_000_000_000
  beforeProfileWrite?: () => Promise<void>
  beforeNodeWrite?: () => Promise<void>
  beforeMeshWrite?: () => Promise<void>
  afterFleetRead?: () => Promise<void> | undefined
  afterConfigRead?: (key: string) => Promise<void> | undefined

  pauseConfigRead(key: string, occurrence: number) {
    let entered!: () => void
    let release!: () => void
    const pending = new Promise<void>((resolve) => { entered = resolve })
    const resumed = new Promise<void>((resolve) => { release = resolve })
    this.afterConfigRead = (readKey) => {
      if (readKey !== key || --occurrence !== 0) return
      delete this.afterConfigRead
      entered()
      return resumed
    }
    return { pending, release }
  }

  constructor() {
    // Replace only SQLite's clock; prepare and execute the real D1 query unchanged.
    this.sql.function('unixepoch', (modifier) => {
      if (modifier !== 'subsec') throw new Error('Unsupported test clock modifier')
      return this.statementTimeMs / 1000
    })
    for (const migration of ['0001_initial.sql', '0003_direct_sessions.sql']) {
      this.sql.exec(readFileSync(new URL(`../migrations/${migration}`, import.meta.url), 'utf8'))
    }
  }

  pauseNextProfileWrite() {
    return this.pauseNextWrite('beforeProfileWrite')
  }

  pauseNextNodeWrite() {
    return this.pauseNextWrite('beforeNodeWrite')
  }

  pauseNextMeshWrite() {
    return this.pauseNextWrite('beforeMeshWrite')
  }

  private pauseNextWrite(slot: 'beforeProfileWrite' | 'beforeNodeWrite' | 'beforeMeshWrite') {
    let entered!: () => void
    let release!: () => void
    const pending = new Promise<void>((resolve) => { entered = resolve })
    const resumed = new Promise<void>((resolve) => { release = resolve })
    this[slot] = () => { entered(); return resumed }
    return { pending, release }
  }

  async batch<T = unknown>(statements: FakeD1Statement[]): Promise<D1Result<T>[]> {
    for (const statement of statements) await statement.beforeBatch()
    this.sql.exec('BEGIN')
    try {
      const results = statements.map((statement) => statement.execute<T>())
      this.sql.exec('COMMIT')
      return results
    } catch (error) {
      this.sql.exec('ROLLBACK')
      throw error
    }
  }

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

    if (/^INSERT(?: OR REPLACE)? INTO router_config\b/.test(q)) {
      if (String(values[0]).startsWith('mesh_state:')) await this.waitForWrite('beforeMeshWrite')
      return ok(Number(this.db.sql.prepare(q).run(...values as SQLInputValue[]).changes))
    }
    if (/^(INSERT OR REPLACE INTO (?:tokens|direct_sessions)|UPDATE tokens|INSERT INTO audit_events|DELETE FROM router_config)\b/.test(q)) {
      return ok(Number(this.db.sql.prepare(q).run(...values as SQLInputValue[]).changes))
    }
    if (q.includes('model_profiles')) {
      await this.waitForWrite('beforeProfileWrite')
      return ok(Number(this.db.sql.prepare(q).run(...values as SQLInputValue[]).changes))
    }
    if (/^(INSERT OR REPLACE INTO|UPDATE|DELETE FROM) nodes\b/.test(q)) {
      await this.waitForWrite('beforeNodeWrite')
      return ok(Number(this.db.sql.prepare(q).run(...values as SQLInputValue[]).changes))
    }
    throw new Error(`Unhandled D1 run query: ${q}`)
  }

  async beforeBatch(): Promise<void> {
    if (this.query.startsWith('UPDATE nodes')) await this.waitForWrite('beforeNodeWrite')
    if (this.query.startsWith('INSERT INTO router_config') && String(this.values[0]).startsWith('mesh_state:')) {
      await this.waitForWrite('beforeMeshWrite')
    }
  }

  execute<T>(): D1Result<T> {
    const results = this.db.sql.prepare(this.query).all(...this.values as SQLInputValue[]) as T[]
    const changes = this.query.startsWith('SELECT') ? 0 : Number(this.db.sql.prepare('SELECT changes() AS count').get()?.count)
    return { ...ok(changes), results } as D1Result<T>
  }

  async first<T = unknown>(): Promise<T | null> {
    const rows = (await this.all<T>()).results ?? []
    return rows[0] ?? null
  }

  async all<T = unknown>(): Promise<D1Result<T>> {
    if (this.query.includes('model_profiles')) {
      if (!this.query.startsWith('SELECT')) await this.waitForWrite('beforeProfileWrite')
      return { ...ok(), results: this.db.sql.prepare(this.query).all(...this.values as SQLInputValue[]) as T[] } as D1Result<T>
    }
    if (/\b(FROM|UPDATE) nodes\b/.test(this.query) && !this.query.startsWith('SELECT')) await this.waitForWrite('beforeNodeWrite')
    const results = this.db.sql.prepare(this.query).all(...this.values as SQLInputValue[]) as T[]
    if (this.query === 'SELECT node_json, in_flight FROM nodes ORDER BY id') await this.db.afterFleetRead?.()
    if (this.query === 'SELECT value_json FROM router_config WHERE key = ?') {
      this.db.configSelects += 1
      await this.db.afterConfigRead?.(String(this.values[0]))
    }
    return { ...ok(), results } as D1Result<T>
  }

  private async waitForWrite(slot: 'beforeProfileWrite' | 'beforeNodeWrite' | 'beforeMeshWrite'): Promise<void> {
    const wait = this.db[slot]
    delete this.db[slot]
    await wait?.()
  }
}

function ok(changes = 0): D1Result {
  return { success: true, meta: { changes } } as D1Result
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

  it('REQ-ADM-033 REQ-OBS-006 rolls back all desired runtime versions when their D1 selection audit cannot be inserted', async () => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database)
    const before = { meshllm: 'v0.72.2', llamacpp: 'b9912', vllm: 'v0.27.1', strata: 'v0.2.28' }
    for (const [kind, version] of Object.entries(before)) await store.putConfig(`desired_${kind}_version`, version)
    expect(await desiredRuntimeVersions(store)).toEqual(before)

    const updates = { meshllm: 'v0.73.0', llamacpp: 'b9900', vllm: 'v0.27.0', strata: 'v0.2.29' }
    const fetcher = githubReleasesFetcher([updates.meshllm, updates.llamacpp, updates.vllm])
    const select = () => handleRuntimeVersionsSelect(new Request('https://router.test/admin/runtime-versions', {
      method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(updates)
    }), store, fetcher, 'admin:test')
    const selectionAudits = async () => (await store.listAudit(20)).filter(({ type }) => type === 'runtime_versions_selected')
    db.sql.exec(`CREATE TRIGGER reject_runtime_selection BEFORE INSERT ON audit_events WHEN NEW.type = 'runtime_versions_selected'
      BEGIN SELECT RAISE(ABORT, 'injected runtime selection audit failure'); END`)

    await expect(select()).rejects.toThrow('injected runtime selection audit failure')
    expect.soft(await desiredRuntimeVersions(store)).toEqual(before)
    expect(await selectionAudits()).toEqual([])

    db.sql.exec('DROP TRIGGER reject_runtime_selection')
    const retry = await select()
    expect(retry.status).toBe(200)
    expect(await retry.json()).toMatchObject({ ok: true, desired: updates })
    expect(await desiredRuntimeVersions(store)).toEqual(updates)
    expect(await selectionAudits()).toEqual([expect.objectContaining({ actor: 'admin:test', detail: updates })])
  })

  describe('D1 node directive ownership', () => {
    const meshConfigKey = `mesh_state:${DEFAULT_MODEL_PROFILES[0]!.id}`
    const development = { ...DEFAULT_MODEL_PROFILES[0]!, id: 'dev-meshllm', meshId: 'development', publicAliases: ['codeflare-mesh-development'] }

    async function addDevelopment(store: D1Store) {
      await store.putConfig('meshes', [{ name: 'Development', createdAt: 1 }])
      await store.setProfile(development)
    }

    async function setup() {
      const db = new FakeD1Database()
      let clock = 1_700_000_000_000
      const now = () => clock
      const store = new D1Store(db as unknown as D1Database, now)
      const { router } = routerFixture({ store, now, requestId: () => crypto.randomUUID(), env: { MESH_STATE_KEY: MESH_STATE_KEY_B64 } })
      await store.upsertNode(nodeFixture({ status: 'online', inFlight: 3, nodeTokenVerifier: await hashToken('node-secret') }))
      const postAdmin = (path: string, body?: unknown) => router(new Request(`https://router.test/admin/${path}`, {
        method: 'POST', headers: { ...bearer('admin-secret'), 'content-type': 'application/json' },
        ...(body !== undefined ? { body: JSON.stringify(body) } : {})
      }))
      const operator = (action: string, body?: unknown) => postAdmin(`nodes/node-a/${action}`, body)
      const heartbeat = (fields: Record<string, unknown> = {}) => router(new Request('https://router.test/node/heartbeat', {
        method: 'POST', headers: { ...bearer('node-secret'), 'content-type': 'application/json' }, body: heartbeatBody(fields)
      }))
      const unregister = () => router(new Request('https://router.test/node/unregister', {
        method: 'POST', headers: { ...bearer('node-secret'), 'content-type': 'application/json' }, body: JSON.stringify({ nodeId: 'node-a' })
      }))
      const nonceFrom = async (result: Response | Promise<Response>) => {
        const response = await result
        expect(response.status).toBe(200)
        const { reloadNonce } = await response.json() as { reloadNonce: string }
        expect(reloadNonce).toBeTruthy()
        return reloadNonce
      }
      const advanceClock = () => { db.statementTimeMs = ++clock }
      const meshHealth = async (profileId = DEFAULT_MODEL_PROFILES[0]!.id) => {
        const response = await router(new Request('https://router.test/admin/status', { headers: bearer('admin-secret') }))
        expect(response.status).toBe(200)
        const body = await response.json() as { meshHealth: { profileId: string; tokenCount: number; seedNodeId?: string }[] }
        return body.meshHealth.find((entry) => entry.profileId === profileId)
      }
      const meshTokenCount = async (profileId?: string) => (await meshHealth(profileId))?.tokenCount
      // Let the competing operation complete at the database write boundary, not after a timer.
      async function overlap(write: () => Promise<Response>, competing: () => Promise<unknown>, at: 'node' | 'mesh' = 'node') {
        const boundary = at === 'mesh' ? db.pauseNextMeshWrite() : db.pauseNextNodeWrite()
        const pending = write()
        await Promise.race([boundary.pending, pending.then((response) => {
          throw new Error(`Request finished before reaching the write boundary: ${response.status}`)
        })])
        try {
          await competing()
        } finally {
          boundary.release()
        }
        return pending
      }
      return { db, store, router, postAdmin, operator, heartbeat, unregister, nonceFrom, advanceClock, overlap, meshHealth, meshTokenCount }
    }

    async function setupStrata() {
      const fixture = await setup()
      const modelRef = 'qwen4-35b-a3b:UD-IQ4_XS'
      const add = await fixture.postAdmin('profiles/add', { runtime: 'strata', modelRef, mode: 'single' })
      expect(add.status).toBe(201)
      const { profileId } = await add.json() as { profileId: string }
      expect((await fixture.postAdmin('profiles/activate', { profileId })).status).toBe(200)
      const { version, contextWindow } = (await fixture.store.listProfiles()).find(({ id }) => id === profileId)!
      const ready = (fields: Record<string, unknown> = {}) => fixture.heartbeat({
        runtime: 'strata', runtimeModel: modelRef, activeProfileIds: [profileId],
        metrics: {
          runtimeKind: 'strata', runtimeState: 'ready', activeRequests: 0, apiReady: true, readyModels: [modelRef],
          platform: 'linux', cudaAvailable: true, loadedProfileId: profileId, loadedProfileVersion: version,
          strataContextWindow: contextWindow
        }, ...fields
      })
      const inference = () => fixture.router(new Request('https://router.test/v1/chat/completions', {
        method: 'POST', headers: { ...bearer('provider-secret'), 'content-type': 'application/json' },
        body: JSON.stringify({ model: 'codeflare-mesh', user: 'user:developer-a|session:editor', messages: [{ role: 'user', content: 'hello' }] })
      }))
      expect((await ready()).status).toBe(200)
      expect((await inference()).status).toBe(200)
      return { ...fixture, ready, inference }
    }

    it('REQ-ADM-030: D1 reactivation does not reuse the ready report that received a stop directive', async () => {
      const { operator, ready, inference } = await setupStrata()
      expect((await operator('deactivate')).status).toBe(200)
      const stop = await ready()
      expect(stop.status).toBe(200)
      expect(await stop.json()).toMatchObject({ deactivated: true, desiredProfiles: [] })
      expect((await operator('activate')).status).toBe(200)

      const blocked = await inference()
      expect.soft(blocked.status).toBe(503)
      expect.soft(await blocked.json()).toMatchObject({ error: 'no_healthy_node' })
      expect((await ready()).status).toBe(200)
      expect((await inference()).status).toBe(200)
    })

    it.each(['before withdrawal', 'while withdrawn', 'before mesh round-trip'] as const)(
      'REQ-ADM-030 REQ-SCH-006: D1 keeps the lease but does not restore Strata readiness from a heartbeat started %s', async (timing) => {
        const { db, store, operator, ready, inference, nonceFrom, advanceClock, overlap } = await setupStrata()
        const nonce = await nonceFrom(operator('reload'))
        if (timing === 'while withdrawn') expect((await operator('deactivate')).status).toBe(200)
        if (timing === 'before mesh round-trip') await addDevelopment(store)
        advanceClock()
        let current!: NodeRecord
        const response = await overlap(() => ready({ reloadNonce: nonce, capacity: 7 }), async () => {
          if (timing === 'before mesh round-trip') {
            expect((await operator('config', { meshId: 'development' })).status).toBe(200)
            expect((await operator('config', { meshId: 'default' })).status).toBe(200)
          } else {
            if (timing === 'before withdrawal') expect((await operator('deactivate')).status).toBe(200)
            expect((await operator('activate')).status).toBe(200)
          }
          current = (await store.getNode('node-a'))!
          expect(current.lastSeenAt).toBeLessThan(db.statementTimeMs)
        })
        expect(response.status).toBe(200)
        expect(await response.json()).not.toHaveProperty('reloadNonce')
        expect.soft(await store.getNode('node-a')).toEqual({ ...current, lastSeenAt: db.statementTimeMs, reloadNonce: '' })
        const blocked = await inference()
        expect.soft(blocked.status).toBe(503)
        expect.soft(await blocked.json()).toMatchObject({ error: 'no_healthy_node' })
        expect((await ready()).status).toBe(200)
        expect((await inference()).status).toBe(200)
      }
    )

    it.each(['matching', 'replaced'] as const)(
      'REQ-ADM-030 REQ-SCH-006 REQ-ADM-032: D1 preserves a fresh Strata report when a stale heartbeat with a %s nonce commits last', async (echo) => {
        const { db, store, operator, ready, inference, nonceFrom, advanceClock, overlap } = await setupStrata()
        const nonce = await nonceFrom(operator('reload'))
        advanceClock()
        const staleAt = db.statementTimeMs
        let fresh!: NodeRecord
        let expectedNonce = ''
        const response = await overlap(() => ready({
          reloadNonce: nonce, status: 'draining', meshIp: '100.64.1.11', inferencePort: 11434,
          localDashboardPort: 17778, runtimeModel: 'old-model', publicModels: ['old-alias'], activeProfileIds: [], capacity: 7,
          metrics: { runtimeKind: 'strata', runtimeState: 'starting', activeRequests: 1, apiReady: false }
        }), async () => {
          expect((await operator('deactivate')).status).toBe(200)
          expect((await operator('activate')).status).toBe(200)
          if (echo === 'replaced') expectedNonce = await nonceFrom(operator('reload'))
          advanceClock()
          expect((await ready()).status).toBe(200)
          fresh = (await store.getNode('node-a'))!
          expect(fresh.lastSeenAt).toBeGreaterThan(staleAt)
          expect(fresh.reloadNonce).toBe(expectedNonce || nonce)
          expect((await inference()).status).toBe(200)
        })
        expect(response.status).toBe(200)
        const body = await response.json()
        if (expectedNonce) expect.soft(body).toHaveProperty('reloadNonce', expectedNonce)
        else expect.soft(body).not.toHaveProperty('reloadNonce')
        expect.soft(await store.getNode('node-a')).toEqual({ ...fresh, reloadNonce: expectedNonce })
        // The indexed lease and routing columns must agree with the preserved report.
        expect.soft(db.sql.prepare('SELECT status, mesh_ip, inference_port, capacity, last_seen_at FROM nodes WHERE id = ?').get('node-a')).toEqual({
          status: fresh.status, mesh_ip: fresh.meshIp, inference_port: fresh.inferencePort, capacity: fresh.capacity, last_seen_at: fresh.lastSeenAt
        })
        expect.soft((await inference()).status).toBe(200)
      }
    )

    it('REQ-ADM-032 REQ-NODE-012 delivers a concurrent replacement instead of retiring it on an older echo', async () => {
      const { store, operator, heartbeat, nonceFrom, advanceClock, overlap } = await setup()
      const older = await nonceFrom(operator('reload'))
      expect(await nonceFrom(heartbeat())).toBe(older)
      advanceClock()
      let replacement = ''
      const response = await overlap(() => heartbeat({ reloadNonce: older }), async () => {
        replacement = await nonceFrom(operator('reload'))
      })
      expect(replacement).not.toBe(older)
      expect(await nonceFrom(response)).toBe(replacement)
      expect((await store.getNode('node-a'))?.reloadNonce).toBe(replacement)
      expect(await (await heartbeat({ reloadNonce: replacement })).json()).not.toHaveProperty('reloadNonce')
      expect((await store.getNode('node-a'))?.reloadNonce).toBe('')
    })

    it('REQ-ADM-030 REQ-ADM-032 an overlapping deactivation suppresses delivery and does not restore mesh membership', async () => {
      const { store, operator, heartbeat, nonceFrom, overlap, meshTokenCount } = await setup()
      const nonce = await nonceFrom(operator('reload'))
      const mesh = { meshId: 'mesh-1', meshToken: 'invite-token-value-a' }
      expect(await nonceFrom(heartbeat(mesh))).toBe(nonce)
      expect(await meshTokenCount()).toBe(1)
      const response = await overlap(() => heartbeat(mesh), async () => {
        expect((await operator('deactivate')).status).toBe(200)
      })
      expect(response.status).toBe(200)
      const body = await response.json()
      expect(body).toMatchObject({ deactivated: true, desiredProfiles: [] })
      expect(body).not.toHaveProperty('reloadNonce')
      expect(body).not.toHaveProperty('meshBootstrap')
      expect(await store.getNode('node-a')).toMatchObject({ deactivated: true, reloadNonce: nonce, inFlight: 3 })
      expect(await meshTokenCount()).toBe(0)
    })

    it.each([
      ['deactivate', 'existing invite'], ['revoke', 'existing invite'], ['reassign', 'existing invite'],
      ['deactivate', 'first invite'], ['revoke', 'first invite'], ['reassign', 'first invite']
    ] as const)('REQ-ADM-030 REQ-NODE-011 REQ-SCH-006 a late heartbeat cannot publish after %s (%s)', async (action, scenario) => {
      const { store, operator, heartbeat, nonceFrom, overlap, meshTokenCount } = await setup()
      const nonce = await nonceFrom(operator('reload'))
      const invite = { meshId: 'original-runtime-mesh', meshToken: 'original-invite' }
      if (scenario === 'existing invite') {
        expect(await nonceFrom(heartbeat(invite))).toBe(nonce)
        expect(await meshTokenCount()).toBe(1)
      }
      if (action === 'reassign') await addDevelopment(store)
      const result = await overlap(() => heartbeat({ ...invite, meshToken: 'late-invite' }), async () => {
        const withdrawn = action === 'reassign' ? await operator('config', { meshId: 'development' }) : await operator(action)
        expect(withdrawn.status).toBe(200)
        expect(await meshTokenCount()).toBe(0)
      }, 'mesh')
      expect(await meshTokenCount()).toBe(0)
      const body = await result.json() as { desiredProfiles: ModelProfile[] }
      if (action === 'revoke') {
        expect(result.status).toBe(404)
        expect(body).toMatchObject({ error: 'unknown_node' })
      } else {
        expect(result.status).toBe(200)
        expect(body).not.toHaveProperty('meshBootstrap')
        if (action === 'deactivate') {
          expect(body).toMatchObject({ deactivated: true, desiredProfiles: [] })
          expect(body).not.toHaveProperty('reloadNonce')
        } else {
          expect(body.desiredProfiles.map((profile: ModelProfile) => profile.id)).toEqual([development.id])
        }
      }
    })

    async function atConfigRead(db: FakeD1Database, key: string, occurrence: number, write: () => Promise<Response>, competing: () => Promise<void>) {
      const boundary = db.pauseConfigRead(key, occurrence)
      const pending = write()
      await Promise.race([boundary.pending, pending.then((response) => {
        throw new Error(`Request finished before reading ${key}: ${response.status}`)
      })])
      try {
        await competing()
      } finally {
        boundary.release()
      }
      return pending
    }

    it.each([
      ['deactivate/activate', 'mesh'], ['move away/back', 'mesh'],
      ['deactivate/activate', 'node'], ['move away/back', 'node']
    ] as const)('REQ-ADM-030 REQ-SCH-006 discards first invites across %s at the %s write and admits a fresh report', async (transition, boundary) => {
      const { store, operator, heartbeat, advanceClock, overlap, meshTokenCount } = await setup()
      await addDevelopment(store)
      const result = await overlap(() => heartbeat({ meshToken: 'pre-withdrawal' }), async () => {
        if (transition === 'move away/back') {
          expect((await operator('config', { meshId: 'development' })).status).toBe(200)
          expect((await operator('config', { meshId: 'default' })).status).toBe(200)
        } else {
          expect((await operator('deactivate')).status).toBe(200)
          expect((await operator('activate')).status).toBe(200)
        }
      }, boundary)
      expect(result.status).toBe(200)
      expect(await result.json()).not.toHaveProperty('meshBootstrap')
      expect(await meshTokenCount()).toBe(0)
      expect(await meshTokenCount(development.id)).toBe(0)
      advanceClock()
      expect(await (await heartbeat({ meshToken: 'fresh-invite' })).json()).toMatchObject({ meshBootstrap: { action: 'create' } })
      expect(await meshTokenCount()).toBe(1)
      await store.upsertNode(nodeFixture({ id: 'node-b', nodeTokenVerifier: await hashToken('node-secret') }))
      expect(await (await heartbeat({ nodeId: 'node-b' })).json()).toMatchObject({ meshBootstrap: { action: 'join', joinTokens: ['fresh-invite'] } })
    })

    async function installLegacyMesh(store: D1Store) {
      const state: MeshStateRecord = {
        rotation: 0, meshId: 'old-runtime-mesh', seedNodeId: 'node-a', seedElectedAt: 1_700_000_000_000,
        tokens: [{ nodeId: 'node-a', token: 'legacy-invite', updatedAt: 1_700_000_000_000 }]
      }
      await store.putConfig(meshConfigKey, await encryptJson(await importMeshStateKey(MESH_STATE_KEY_B64), state))
    }

    it.each(['deactivate', 'reassign'] as const)('REQ-ADM-030 REQ-SCH-006 %s removes an unmarked encrypted invite and seed', async (action) => {
      const { store, operator, heartbeat, meshHealth } = await setup()
      await addDevelopment(store)
      await installLegacyMesh(store)
      expect(await (await heartbeat()).json()).toMatchObject({ meshBootstrap: { action: 'create' } })
      expect((await (action === 'deactivate' ? operator('deactivate') : operator('config', { meshId: 'development' }))).status).toBe(200)
      const mesh = await meshHealth()
      expect(mesh).toMatchObject({ tokenCount: 0 })
      expect(mesh).not.toHaveProperty('seedNodeId')
      await store.upsertNode(nodeFixture({ id: 'node-b', nodeTokenVerifier: await hashToken('node-secret') }))
      expect(await (await heartbeat({ nodeId: 'node-b' })).json()).toMatchObject({ meshBootstrap: { action: 'create' } })
    })

    it.each(['deactivate', 'reassign'] as const)('REQ-ADM-030 REQ-SCH-006 retried %s cleanup preserves the replacement invite and seed', async (action) => {
      const { store, operator, heartbeat, advanceClock, overlap, meshHealth } = await setup()
      await addDevelopment(store)
      await installLegacyMesh(store)
      const invite = action === 'deactivate' ? 'legacy-invite' : 'replacement-invite'
      const departed = await overlap(() => action === 'deactivate' ? operator('deactivate') : operator('config', { meshId: 'development' }), async () => {
        expect((await (action === 'deactivate' ? operator('activate') : operator('config', { meshId: 'default' }))).status).toBe(200)
        advanceClock()
        const fresh = await heartbeat({ meshToken: invite, meshId: 'new-runtime-mesh' })
        expect(fresh.status).toBe(200)
        expect(await fresh.json()).toMatchObject({ meshBootstrap: { action: 'create' } })
      }, 'mesh')
      expect(departed.status).toBe(200)
      expect(await meshHealth()).toMatchObject({ tokenCount: 1, seedNodeId: 'node-a' })
      await store.upsertNode(nodeFixture({ id: 'node-b', nodeTokenVerifier: await hashToken('node-secret') }))
      expect(await (await heartbeat({ nodeId: 'node-b' })).json()).toMatchObject({ meshBootstrap: { action: 'join', meshId: 'new-runtime-mesh', joinTokens: [invite] } })
    })

    it.each(['new invite', 'unchanged invite'] as const)('REQ-SCH-006 REQ-ADM-030 suppresses bootstrap if deactivated during the bootstrap read (%s)', async (mode) => {
      const { db, store, operator, heartbeat, nonceFrom } = await setup()
      const nonce = await nonceFrom(operator('reload'))
      await store.upsertNode(nodeFixture({ id: 'node-b', nodeTokenVerifier: await hashToken('node-secret') }))
      expect((await heartbeat({ nodeId: 'node-b', meshToken: 'peer-invite' })).status).toBe(200)
      if (mode === 'unchanged invite') expect((await heartbeat({ meshToken: 'own-invite' })).status).toBe(200)
      const result = await atConfigRead(db, meshConfigKey, 2, () => heartbeat({ meshToken: 'own-invite' }), async () => {
        expect((await operator('deactivate')).status).toBe(200)
      })
      expect(result.status).toBe(200)
      const body = await result.json()
      expect(body).toMatchObject({ ok: true, deactivated: true, desiredProfiles: [] })
      expect(body).not.toHaveProperty('meshBootstrap')
      expect(body).not.toHaveProperty('reloadNonce')
      expect((await store.getNode('node-a'))?.reloadNonce).toBe(nonce)
    })

    it('REQ-SCH-006 REQ-ADM-032 rechecks assignment and nonce after a direct heartbeat without publication', async () => {
      const { db, store, operator, heartbeat, nonceFrom } = await setup()
      await addDevelopment(store)
      await nonceFrom(operator('reload'))
      let replacement = ''
      const result = await atConfigRead(db, 'desired_agent_version', 1, () => heartbeat({ runtime: 'strata' }), async () => {
        expect((await operator('config', { meshId: 'development' })).status).toBe(200)
        replacement = await nonceFrom(operator('reload'))
      })
      expect(result.status).toBe(200)
      const body = await result.json() as { desiredProfiles: ModelProfile[]; reloadNonce?: string }
      expect(body.desiredProfiles.map((profile) => profile.id)).toEqual([development.id])
      expect(body.reloadNonce).toBe(replacement)
      expect(body).not.toHaveProperty('meshBootstrap')
    })

    it.each([
      ['revoke', 404, 'unknown_node'], ['replace enrollment', 401, 'unauthorized'],
      ['revoke legacy credential', 401, 'unauthorized'], ['replace legacy credential with the same bearer', 401, 'unauthorized']
    ] as const)('REQ-SEC-006 validates current enrollment after the bootstrap read (%s)', async (change, status, error) => {
      const { db, store, operator, heartbeat, advanceClock } = await setup()
      await store.upsertNode(nodeFixture({ id: 'node-b', nodeTokenVerifier: await hashToken('node-secret') }))
      expect((await heartbeat({ nodeId: 'node-b', meshToken: 'peer-invite' })).status).toBe(200)
      const legacy = await createTokenRecord('node', 'node-secret', 1, 'node-a')
      const replacesLegacy = change === 'replace legacy credential with the same bearer'
      if (change === 'revoke legacy credential' || replacesLegacy) {
        await store.upsertNode(nodeFixture())
        await store.putToken(legacy)
      }
      advanceClock()
      const result = await atConfigRead(db, meshConfigKey, 2, () => heartbeat({ capacity: 4 }), async () => {
        expect(await store.getNode('node-a')).toMatchObject({ capacity: 4, lastSeenAt: at + 1 })
        if (change === 'replace enrollment') {
          await store.upsertNode(nodeFixture({ nodeTokenVerifier: await hashToken('replacement-secret') }))
        } else if (change === 'revoke legacy credential' || replacesLegacy) {
          await store.revokeToken('node', legacy.id, 2)
          if (replacesLegacy) await store.putToken(await createTokenRecord('node', 'node-secret', 2, 'node-a'))
        } else {
          expect((await operator('revoke')).status).toBe(200)
        }
      })
      expect(result.status).toBe(status)
      expect(await result.json()).toEqual({ error })
      if (replacesLegacy) {
        const fresh = await heartbeat()
        expect(fresh.status).toBe(200)
        expect(await fresh.json()).toMatchObject({ meshBootstrap: { action: 'join', joinTokens: ['peer-invite'] } })
      }
    })

    const meshEnv = { MESH_STATE_KEY: MESH_STATE_KEY_B64 }
    const at = 1_700_000_000_000

    async function readMesh(store: D1Store) {
      const envelope = await store.getConfig<EncryptedEnvelope>(meshConfigKey)
      return envelope && decryptJson<MeshStateRecord>(await importMeshStateKey(MESH_STATE_KEY_B64), envelope)
    }

    async function writeMesh(store: D1Store, state: MeshStateRecord) {
      await store.putConfig(meshConfigKey, await encryptJson(await importMeshStateKey(MESH_STATE_KEY_B64), state))
    }

    it.each(['peer withdrawal', 'membership-only withdrawal', 'rotation', 'profile replacement'] as const)('REQ-SEC-006 REQ-ADM-030 drops selected bootstrap after a committed %s', async (change) => {
      const { db, store, postAdmin, heartbeat } = await setup()
      await store.upsertNode(nodeFixture({ id: 'node-b', nodeTokenVerifier: await hashToken('node-secret') }))
      expect((await heartbeat({ nodeId: 'node-b', meshToken: 'peer-invite' })).status).toBe(200)
      expect(await (await heartbeat()).json()).toMatchObject({ meshBootstrap: { joinTokens: ['peer-invite'] } })
      let reads = 0
      db.afterFleetRead = async () => {
        if (++reads !== 2) return
        delete db.afterFleetRead
        if (change === 'peer withdrawal') {
          expect((await postAdmin('nodes/node-b/deactivate')).status).toBe(200)
        } else if (change === 'membership-only withdrawal') {
          db.beforeMeshWrite = async () => { throw new Error('injected encrypted-state write failure') }
          expect((await postAdmin('nodes/node-b/deactivate')).status).toBe(500)
          expect((await readMesh(store))?.tokens.map(({ token }) => token)).toContain('peer-invite')
        } else if (change === 'rotation') {
          expect((await postAdmin('mesh/rotate', { profileId: DEFAULT_MODEL_PROFILES[0]!.id })).status).toBe(200)
        } else {
          const profile = (await store.getProfileById(DEFAULT_MODEL_PROFILES[0]!.id))!
          await store.deleteProfile(profile.id)
          expect(await store.setProfile(profile)).toBe(true)
        }
      }
      const result = await heartbeat()
      expect(result.status).toBe(200)
      expect(reads).toBe(2)
      expect(await result.json()).not.toHaveProperty('meshBootstrap')
    })

    it('REQ-ADM-030 departure cleanup preserves an unrelated expired seed and surviving invite', async () => {
      const { store } = await setup()
      await store.setProfile(DEFAULT_MODEL_PROFILES[0]!)
      const survivor = { nodeId: 'node-b', token: 'surviving-invite', updatedAt: at + 59_000 }
      const state = { rotation: 7, meshId: 'runtime-mesh', seedNodeId: 'unrelated-seed', seedElectedAt: at,
        tokens: [survivor, { nodeId: 'node-a', token: 'departed-invite', updatedAt: at }] }
      await writeMesh(store, state)
      await removeNodeMeshTokens(store, meshEnv, 'node-a', at + 61_000, { generation: undefined })
      expect(await readMesh(store)).toEqual({ ...state, tokens: [survivor] })
      expect((await store.listAudit(20)).filter(({ type }) => type === 'mesh_state_cleared')).toEqual([])
    })

    it.each(['retains seed', 'elects seed', 'expires seed'] as const)('REQ-OBS-006 election audits committed peer removal and only actual resets (%s)', async (mode) => {
      const { store } = await setup()
      const profile = DEFAULT_MODEL_PROFILES[0]!
      await store.setProfile(profile)
      await store.upsertNode(nodeFixture({ id: 'node-b' }))
      const seedNodeId = mode === 'elects seed' ? null : 'node-b'
      await writeMesh(store, { rotation: 7, meshId: null, seedNodeId,
        seedElectedAt: seedNodeId ? at - (mode === 'expires seed' ? 61_000 : 0) : null,
        tokens: [{ nodeId: 'departed-peer', token: 'departed-invite', updatedAt: at }] })
      expect(await electSeedIfAbsent(store, meshEnv, profile.id, 'node-a', at)).toEqual({
        rotation: 7, seedNodeId: mode === 'retains seed' ? 'node-b' : 'node-a'
      })
      const events = await store.listAudit(20)
      expect(events.filter(({ type }) => type === 'mesh_token_removed')).toEqual([
        expect.objectContaining({ target: 'departed-peer', detail: { profileId: profile.id, nodeId: 'departed-peer', rotation: 7 } })
      ])
      expect(events.filter(({ type }) => type === 'mesh_state_cleared')).toHaveLength(mode === 'expires seed' ? 1 : 0)
    })

    it('REQ-OBS-006 election prunes a departed seed without auditing a reset when an invite survives', async () => {
      const { store, heartbeat } = await setup()
      const profile = DEFAULT_MODEL_PROFILES[0]!
      await store.setProfile(profile)
      await store.upsertNode(nodeFixture({ id: 'node-b' }))
      const survivor = { nodeId: 'node-b', token: 'surviving-invite', updatedAt: at }
      const state = { rotation: 7, meshId: 'runtime-mesh', seedNodeId: 'departed-seed', seedElectedAt: at,
        tokens: [survivor, { nodeId: 'departed-seed', token: 'departed-invite', updatedAt: at }] }
      await writeMesh(store, state)
      expect(await electSeedIfAbsent(store, meshEnv, profile.id, 'node-a', at)).toEqual({ rotation: 7, seedNodeId: null })
      expect(await readMesh(store)).toEqual({ ...state, seedNodeId: null, seedElectedAt: null, tokens: [survivor] })
      expect(await (await heartbeat({ meshId: undefined, meshToken: undefined })).json()).toMatchObject({
        meshBootstrap: { action: 'join', rotation: 7, meshId: 'runtime-mesh', joinTokens: [survivor.token] }
      })
      const events = await store.listAudit(20)
      expect(events.filter(({ type }) => type === 'mesh_token_removed')).toEqual([
        expect.objectContaining({ target: 'departed-seed', detail: { profileId: profile.id, nodeId: 'departed-seed', meshId: 'runtime-mesh', rotation: 7 } })
      ])
      expect(events.filter(({ type }) => type === 'mesh_state_cleared')).toEqual([])
    })

    const electionCases = [['elects seed', 'node-a', 'node-a'], ['sweeps only', 'missing-node', null]] as const

    it.each(electionCases)('REQ-OBS-006 rolls back the election prune and its audit on insert failure (%s)', async (_mode, candidate, seedNodeId) => {
      const { db, store } = await setup()
      const profile = DEFAULT_MODEL_PROFILES[0]!
      await store.setProfile(profile)
      await store.upsertNode(nodeFixture({ id: 'node-b' }))
      const state = { rotation: 7, meshId: 'expired-mesh', seedNodeId: 'node-b', seedElectedAt: at - 61_000,
        tokens: [{ nodeId: 'departed-peer', token: 'departed-invite', updatedAt: at }] }
      await writeMesh(store, state)
      const before = await store.getConfig<EncryptedEnvelope>(meshConfigKey)
      db.sql.exec(`CREATE TRIGGER reject_mesh_clear BEFORE INSERT ON audit_events WHEN NEW.type = 'mesh_state_cleared'
        BEGIN SELECT RAISE(ABORT, 'injected mesh clear audit failure'); END`)
      const elect = () => electSeedIfAbsent(store, meshEnv, profile.id, candidate, at)
      await expect(elect()).rejects.toThrow('injected mesh clear audit failure')
      expect(await store.getConfig<EncryptedEnvelope>(meshConfigKey)).toEqual(before)
      const pruneAudits = async () => (await store.listAudit(20))
        .filter(({ type }) => type === 'mesh_token_removed' || type === 'mesh_state_cleared')
      expect(await pruneAudits()).toEqual([])
      db.sql.exec('DROP TRIGGER reject_mesh_clear')
      expect(await elect()).toEqual({ seedNodeId, rotation: 7 })
      expect(await readMesh(store)).toMatchObject({ seedNodeId, rotation: 7, meshId: null, tokens: [] })
      await elect()
      const audits = await pruneAudits()
      expect(audits).toHaveLength(2)
      expect(audits).toEqual(expect.arrayContaining([
        expect.objectContaining({ type: 'mesh_token_removed', target: 'departed-peer' }),
        expect.objectContaining({ type: 'mesh_state_cleared', target: profile.id })
      ]))
    })

    it.each(electionCases)('REQ-OBS-006 a lost election comparison emits no prune audit (%s)', async (_mode, candidate) => {
      const { db, store } = await setup()
      const profile = DEFAULT_MODEL_PROFILES[0]!
      await store.setProfile(profile)
      await writeMesh(store, { rotation: 7, meshId: 'old-mesh', seedNodeId: 'departed-seed', seedElectedAt: at,
        tokens: [{ nodeId: 'departed-peer', token: 'departed-invite', updatedAt: at }] })
      const winner = { rotation: 8, meshId: null, seedNodeId: null, seedElectedAt: null, tokens: [] }
      const boundary = db.pauseNextMeshWrite()
      const pending = electSeedIfAbsent(store, meshEnv, profile.id, candidate, at)
      await Promise.race([boundary.pending, pending.then(() => { throw new Error('Election completed before attempting the write') })])
      try {
        await writeMesh(store, winner)
      } finally {
        boundary.release()
      }
      await pending
      expect(await readMesh(store)).toEqual(winner)
      expect(await store.listAudit(20)).toEqual([])
    })

    it('REQ-SEC-006 a revoked legacy credential cannot publish at the encrypted write boundary', async () => {
      const { store, heartbeat, overlap, meshTokenCount } = await setup()
      await store.upsertNode(nodeFixture())
      const credential = await createTokenRecord('node', 'node-secret', 1, 'node-a')
      await store.putToken(credential)
      const result = await overlap(() => heartbeat({ meshToken: 'late-legacy-invite' }), async () => {
        await store.revokeToken('node', credential.id, at)
      }, 'mesh')
      expect(result.status).toBe(401)
      expect(await result.json()).toEqual({ error: 'unauthorized' })
      expect(await meshTokenCount()).toBe(0)
    })

    it.each(['replaced', 'expired'] as const)('REQ-NODE-002 REQ-ADM-032 a legacy credential cannot change the heartbeat report or acknowledge reload once %s', async (retirement) => {
      const { db, store, heartbeat, operator, nonceFrom, advanceClock, overlap } = await setup()
      await store.upsertNode(nodeFixture())
      const nonce = await nonceFrom(operator('reload'))
      const persistedNode = () => db.sql.prepare('SELECT * FROM nodes WHERE id = ?').get('node-a')
      const before = persistedNode()
      const expiresAt = at + 2
      const credential = await createTokenRecord('node', 'node-secret', at, 'node-a', expiresAt)
      await store.putToken(credential)
      advanceClock()
      const report = { runtime: 'strata', meshIp: '100.64.1.11', status: 'draining', capacity: 4,
        metrics: { runtimeState: 'starting', activeRequests: 1, apiReady: false }, reloadNonce: nonce }
      const result = await overlap(() => heartbeat(report), async () => {
        expect(persistedNode()).toEqual(before)
        if (retirement === 'replaced') {
          await store.revokeToken('node', credential.id, at + 1)
          await store.putToken(await createTokenRecord('node', 'node-secret', at + 1, 'node-a'))
        } else {
          // The UPDATE is already bound. Expire exactly at execution without advancing the Worker clock.
          db.statementTimeMs = expiresAt
        }
      })
      expect(persistedNode()).toEqual(before)
      expect(result.status).toBe(401)
      expect(await result.json()).toEqual({ error: 'unauthorized' })
      if (retirement === 'expired') {
        advanceClock()
        await store.putToken(await createTokenRecord('node', 'node-secret', expiresAt, 'node-a', expiresAt + 1))
      }
      expect((await heartbeat(report)).status).toBe(200)
      expect(await store.getNode('node-a')).toMatchObject({ runtime: 'strata', meshIp: report.meshIp,
        status: report.status, capacity: report.capacity, metrics: report.metrics, reloadNonce: '',
        lastSeenAt: at + (retirement === 'expired' ? 2 : 1) })
    })

    it.each(['assignment', 'console deactivation', 'API deactivation'] as const)('REQ-ADM-023 REQ-ADM-030 commits %s audit before failed cleanup and retries the exact departure', async (action) => {
      const { db, store, router, operator } = await setup()
      await addDevelopment(store)
      await installLegacyMesh(store)
      const { token } = await mintKey(router)
      const type = action === 'assignment' ? 'node_mesh_assigned' : 'node_deactivated'
      const apply = (route: typeof router) => route(new Request(`https://router.test/${action === 'API deactivation'
        ? 'api/v1/nodes/node-a/deactivate' : `admin/nodes/node-a/${action === 'assignment' ? 'config' : 'deactivate'}`}`, {
        method: 'POST', headers: { ...bearer(action === 'API deactivation' ? token : 'admin-secret'), 'content-type': 'application/json' },
        ...(action === 'assignment' ? { body: JSON.stringify({ meshId: 'development' }) } : {})
      }))
      db.beforeMeshWrite = async () => { throw new Error('injected encrypted-state write failure') }
      expect((await apply(router)).status).toBe(500)
      expect(await store.getNode('node-a')).toMatchObject(action === 'assignment' ? { meshId: 'development' } : { deactivated: true })
      expect((await readMesh(store))?.tokens.map(({ token }) => token)).toEqual(['legacy-invite'])
      const audit = (await store.listAudit(20)).filter((event) => event.type === type)
      const restarted = new D1Store(db as unknown as D1Database, () => at + 1)
      const retry = routerFixture({ store: restarted, now: () => at + 1, requestId: () => crypto.randomUUID(), env: meshEnv }).router
      expect((await apply(retry)).status).toBe(200)
      expect(await readMesh(restarted)).toMatchObject({ seedNodeId: null, tokens: [] })
      expect(audit).toEqual([expect.objectContaining({ at, target: 'node-a', detail: action === 'assignment' ? { from: 'default', to: 'development' } : {} })])
      expect((await restarted.listAudit(20)).filter((event) => event.type === type)).toEqual(audit)
      if (action !== 'assignment') expect((await operator('activate')).status).toBe(200)
    })

    it.each(['assignment', 'deactivation'] as const)('REQ-ADM-023 REQ-ADM-030 retries %s cleanup after the mesh key returns', async (action) => {
      const { db, store } = await setup()
      await addDevelopment(store)
      await installLegacyMesh(store)
      const before = await readMesh(store)
      const { router: withoutKey } = routerFixture({ store, now: () => at, requestId: () => crypto.randomUUID() })
      const path = action === 'assignment' ? 'config' : 'deactivate'
      const apply = (router: typeof withoutKey) => router(new Request(`https://router.test/admin/nodes/node-a/${path}`, {
        method: 'POST', headers: { ...bearer('admin-secret'), 'content-type': 'application/json' },
        ...(action === 'assignment' ? { body: JSON.stringify({ meshId: 'development' }) } : {})
      }))
      const first = await apply(withoutKey)
      expect(first.status).toBe(200)
      expect(await first.json()).toMatchObject(action === 'assignment' ? { ok: true, meshId: 'development' } : { ok: true, deactivated: true })
      expect(await readMesh(store)).toEqual(before)
      const type = action === 'assignment' ? 'node_mesh_assigned' : 'node_deactivated'
      const audit = (await store.listAudit(20)).filter((event) => event.type === type)
      expect(audit).toEqual([expect.objectContaining({ at, target: 'node-a' })])
      const restarted = new D1Store(db as unknown as D1Database, () => at + 1)
      const retry = routerFixture({ store: restarted, now: () => at + 1, requestId: () => crypto.randomUUID(), env: meshEnv }).router
      expect((await apply(retry)).status).toBe(200)
      expect(await readMesh(restarted)).toMatchObject({ seedNodeId: null, meshId: null, tokens: [] })
      expect((await restarted.listAudit(20)).filter((event) => event.type === type)).toEqual(audit)
    })

    it('REQ-OBS-006 recovered departure removes the seed invite without auditing a reset while a peer remains joinable', async () => {
      const { store, operator, heartbeat } = await setup()
      const profile = DEFAULT_MODEL_PROFILES[0]!
      await store.setProfile(profile)
      await store.upsertNode(nodeFixture({ id: 'node-b' }))
      const verifier = await hashToken('node-secret')
      await store.upsertNode(nodeFixture({ id: 'node-c', nodeTokenVerifier: verifier }))
      const survivor = { nodeId: 'node-b', token: 'surviving-invite', updatedAt: at }
      const state = { rotation: 7, meshId: 'runtime-mesh', seedNodeId: 'node-a', seedElectedAt: at,
        tokens: [survivor, { nodeId: 'node-a', token: 'departed-invite', updatedAt: at }] }
      await writeMesh(store, state)
      const { router: withoutKey } = routerFixture({ store, now: () => at, requestId: () => crypto.randomUUID() })
      const first = await withoutKey(new Request('https://router.test/admin/nodes/node-a/deactivate', {
        method: 'POST', headers: bearer('admin-secret')
      }))
      expect(first.status).toBe(200)
      expect(await first.json()).toMatchObject({ ok: true, deactivated: true })
      expect(await readMesh(store)).toEqual(state)
      const transition = await store.listAudit(20)
      expect(transition).toEqual([expect.objectContaining({ type: 'node_deactivated', target: 'node-a' })])

      expect((await operator('deactivate')).status).toBe(200)
      expect(await readMesh(store)).toEqual({ ...state, seedNodeId: null, seedElectedAt: null, tokens: [survivor] })
      const joined = await heartbeat({ nodeId: 'node-c' })
      expect(joined.status).toBe(200)
      expect(await joined.json()).toMatchObject({
        meshBootstrap: { action: 'join', rotation: state.rotation, meshId: state.meshId, joinTokens: [survivor.token] }
      })
      expect((await operator('deactivate')).status).toBe(200)
      const events = await store.listAudit(20)
      expect(events.filter(({ id }) => id === transition[0]!.id)).toEqual(transition)
      expect(events.filter(({ id }) => id !== transition[0]!.id)).toEqual([expect.objectContaining({
        type: 'mesh_token_removed', actor: 'admin', target: 'node-a',
        detail: { profileId: profile.id, nodeId: 'node-a', meshId: state.meshId, rotation: state.rotation }
      })])
    })

    it('REQ-ADM-030 REQ-NODE-011 a late heartbeat cannot overwrite another node’s invite withdrawal', async () => {
      const { store, postAdmin, heartbeat, advanceClock, overlap, meshTokenCount } = await setup()
      await store.upsertNode(nodeFixture({ id: 'node-b', nodeTokenVerifier: await hashToken('node-secret') }))
      expect((await heartbeat({ nodeId: 'node-b', meshToken: 'withdrawn-peer-invite' })).status).toBe(200)
      expect((await heartbeat({ meshToken: 'retained-invite' })).status).toBe(200)
      expect(await meshTokenCount()).toBe(2)
      advanceClock()
      const result = await overlap(() => heartbeat({ meshToken: 'late-invite' }), async () => {
        expect((await postAdmin('nodes/node-b/deactivate')).status).toBe(200)
        expect(await meshTokenCount()).toBe(1)
      }, 'mesh')
      expect(result.status).toBe(200)
      expect(await meshTokenCount()).toBe(1)
      expect(await result.json()).not.toHaveProperty('meshBootstrap.joinTokens')
      await store.upsertNode(nodeFixture({ id: 'node-c', nodeTokenVerifier: await hashToken('node-secret') }))
      const peer = await heartbeat({ nodeId: 'node-c' })
      expect(peer.status).toBe(200)
      expect(await peer.json()).toMatchObject({ meshBootstrap: { action: 'join', joinTokens: ['retained-invite'] } })
    })

    it.each(['console', 'API'] as const)('REQ-SCH-006 the %s commits an explicit assignment that matched the earlier read', async (surface) => {
      const { store, router, operator, heartbeat, advanceClock, overlap, meshTokenCount } = await setup()
      await addDevelopment(store)
      const { token } = await mintKey(router)
      const assignDefault = () => surface === 'console'
        ? operator('config', { meshId: 'default', displayName: 'Renamed' })
        : router(new Request('https://router.test/api/v1/nodes/node-a/reconfigure', {
          method: 'POST', headers: { ...bearer(token), 'content-type': 'application/json' },
          body: JSON.stringify({ meshId: 'default', displayName: 'Renamed' })
        }))
      const result = await overlap(assignDefault, async () => {
        expect((await operator('config', { meshId: 'development' })).status).toBe(200)
        advanceClock()
        expect((await heartbeat({ activeProfileIds: [development.id], meshToken: 'development-invite' })).status).toBe(200)
        expect(await meshTokenCount(development.id)).toBe(1)
      })
      expect(result.status).toBe(200)
      const body = await result.json() as { node?: unknown }
      expect(surface === 'console' ? body : body.node).toMatchObject({ meshId: 'default', displayName: 'Renamed' })
      expect(await store.getNode('node-a')).toMatchObject({ meshId: 'default' })
      expect(await meshTokenCount(development.id)).toBe(0)
      const assignments = (await store.listAudit(20)).filter((event) => event.type === 'node_mesh_assigned' && event.target === 'node-a')
      expect(assignments.map((event) => event.detail)).toEqual(expect.arrayContaining([
        { from: 'default', to: 'development' }, { from: 'development', to: 'default' }
      ]))
      expect(assignments).toHaveLength(2)
    })

    it('REQ-ADM-032 pauses reload delivery, then resumes with the replacement after activation', async () => {
      const { operator, heartbeat, nonceFrom, advanceClock } = await setup()
      const older = await nonceFrom(operator('reload'))
      expect((await operator('deactivate')).status).toBe(200)
      advanceClock()
      const replacement = await nonceFrom(operator('reload'))
      expect(replacement).not.toBe(older)
      const paused = await (await heartbeat({ reloadNonce: older })).json()
      expect(paused).toMatchObject({ deactivated: true, desiredProfiles: [] })
      expect(paused).not.toHaveProperty('reloadNonce')
      expect((await operator('activate')).status).toBe(200)
      expect(await nonceFrom(heartbeat({ reloadNonce: older }))).toBe(replacement)
      expect(await (await heartbeat({ reloadNonce: replacement })).json()).not.toHaveProperty('reloadNonce')
    })

    it('REQ-ADM-032 distinguishes two reload requests at the same clock tick', async () => {
      const { operator, heartbeat, nonceFrom } = await setup()
      const older = await nonceFrom(operator('reload'))
      const replacement = await nonceFrom(operator('reload'))
      expect(replacement).not.toBe(older)
      expect(await nonceFrom(heartbeat({ reloadNonce: older }))).toBe(replacement)
    })

    it.each(['reload', 'deactivate', 'config'])('REQ-ADM-030 REQ-ADM-032 an overlapping operator %s preserves heartbeat fields and nonce retirement', async (action) => {
      const { store, operator, heartbeat, nonceFrom, advanceClock, overlap } = await setup()
      const older = await nonceFrom(operator('reload'))
      advanceClock()
      const response = await overlap(() => operator(action, action === 'config' ? { displayName: 'Renamed' } : undefined), async () => {
        expect((await heartbeat({ reloadNonce: older, runtime: 'strata', runtimeModel: 'reported', capacity: 7 })).status).toBe(200)
      })
      expect(response.status).toBe(200)
      const body = await response.json() as { reloadNonce?: string }
      expect(await store.getNode('node-a')).toMatchObject({ runtime: 'strata', runtimeModel: 'reported', capacity: 7, inFlight: 3,
        reloadNonce: action === 'reload' ? body.reloadNonce : '' })
    })

    it('REQ-ADM-030 REQ-ADM-032 unregister keeps operator changes committed while it was waiting', async () => {
      const { store, operator, unregister, nonceFrom, overlap } = await setup()
      let replacement = ''
      const response = await overlap(unregister, async () => {
        replacement = await nonceFrom(operator('reload'))
        expect((await operator('deactivate')).status).toBe(200)
      })
      expect(response.status).toBe(200)
      expect(await store.getNode('node-a')).toMatchObject({ status: 'offline', inFlight: 0, deactivated: true, reloadNonce: replacement })
    })

    it.each([
      ['heartbeat', 'revoked', 403, 'node_revoked'], ['heartbeat', 'deleted', 404, 'unknown_node'],
      ['unregister', 'revoked', 403, 'node_revoked'], ['unregister', 'deleted', 404, 'unknown_node']
    ] as const)('REQ-SEC-002 rejects an overlapping %s when its node is %s', async (route, change, status, error) => {
      const { store, heartbeat, unregister, overlap } = await setup()
      const write = route === 'heartbeat' ? () => heartbeat({ meshId: 'mesh-1', meshToken: 'invite-token-value-a' }) : unregister
      const response = await overlap(write, () => change === 'revoked' ? store.revokeNode('node-a', 1_700_000_000_000) : store.deleteNode('node-a'))
      expect(response.status).toBe(status)
      expect(await response.json()).toMatchObject({ error })
      const current = await store.getNode('node-a')
      if (change === 'revoked') expect(current).toMatchObject({ status: 'revoked' })
      else expect(current).toBeUndefined()
    })

    it('REQ-NODE-002 preserves legacy metrics omission but does not reuse an omitted Strata report', async () => {
      const { store, heartbeat, overlap } = await setup()
      const metrics = { runtimeState: 'ready', activeRequests: 1, apiReady: true }
      expect((await heartbeat({ metrics })).status).toBe(200)
      expect((await heartbeat({ metrics: undefined })).status).toBe(200)
      expect((await store.getNode('node-a'))?.metrics).toEqual(metrics)
      // The delayed legacy heartbeat originally reads a legacy row, but when it
      // commits it is transitioning away from Strata and must drop its readiness.
      const response = await overlap(() => heartbeat({ metrics: undefined }), async () => {
        expect((await heartbeat({ runtime: 'strata', metrics: { ...metrics, runtimeKind: 'strata' } })).status).toBe(200)
      })
      expect(response.status).toBe(200)
      expect(await store.getNode('node-a')).toMatchObject({ runtime: 'meshllm' })
      expect((await store.getNode('node-a'))?.metrics).toBeUndefined()
    })

    it.each(['reload', 'deactivate'] as const)('REQ-ADM-030 REQ-ADM-032 an overlapping operator %s cannot recreate a deleted node', async (action) => {
      const { store, operator, overlap } = await setup()
      const response = await overlap(() => operator(action), () => store.deleteNode('node-a'))
      expect(response.status).toBe(404)
      expect(await store.getNode('node-a')).toBeUndefined()
    })
  })

  it('REQ-RUN-026 conditionally stores a profile without overwriting a competing generation or recreating a deleted row', async () => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1)
    const modelRef = 'org/conditional-GGUF:IQ4_XS'
    const initial = buildCustomProfile({ modelRef, runtime: 'strata', split: false, existing: [], strata: { modelRef, bindPort: 4800 } })
    const changed = { ...initial, version: 2, displayName: 'Committed edit' }
    expect(await store.setProfileIfCurrent(initial, null)).toBe(true)
    const snapshot = (await store.getProfileById(initial.id))!
    expect(await store.setProfileIfCurrent({ ...initial, displayName: 'Concurrent insert' }, null)).toBe(false)
    expect(await store.setProfileIfCurrent(changed, snapshot)).toBe(true)
    expect(await store.setProfileIfCurrent({ ...changed, displayName: 'Stale edit' }, snapshot)).toBe(false)
    expect(await store.getProfileById(initial.id)).toEqual(changed)
    const edited = (await store.getProfileById(initial.id))!
    await store.deleteProfile(initial.id)
    expect(await store.setProfileIfCurrent({ ...changed, version: 3 }, edited)).toBe(false)
    expect(await store.setProfileIfCurrent(initial, null)).toBe(true)
    expect(await store.setProfileIfCurrent(changed, snapshot)).toBe(false)
    expect(await store.getProfileById(initial.id)).toEqual(initial)
    expect(JSON.parse(JSON.stringify((await store.listProfiles())[0]))).toEqual(initial)
  })

  it.each(['port', 'callable name'] as const)('REQ-RUN-026: D1 rejects a Strata %s claimed before the write commits', async (claim) => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1)
    const concurrent = new D1Store(db as unknown as D1Database, () => 1)
    const modelRef = 'org/claims-GGUF:IQ4_XS'
    const profile = buildCustomProfile({ modelRef, runtime: 'strata', split: false, existing: [], strata: { modelRef, bindPort: 4800 } })
    const legacy = DEFAULT_MODEL_PROFILES[0]!
    const boundary = db.pauseNextProfileWrite()
    const pending = store.setProfileIfCurrent(profile, null)
    await boundary.pending
    await concurrent.setProfile({ ...legacy,
      publicAliases: claim === 'callable name' ? profile.publicAliases : legacy.publicAliases,
      meshllm: { ...legacy.meshllm!, bindPort: claim === 'port' ? 4800 : 4900 }
    })
    boundary.release()
    expect(await pending).toBe(false)
    expect(await store.getProfileById(profile.id)).toBeUndefined()
  })

  describe.each(['API', 'console'] as const)('D1 profile claims through the %s', (surface) => {
    async function setup() {
      const db = new FakeD1Database()
      const store = new D1Store(db as unknown as D1Database, () => 1)
      const { router } = routerFixture({ store, requestId: () => crypto.randomUUID(), strataHubFetcher: async () => Response.json({ sha: 'a'.repeat(40) }) })
      const { token } = await mintKey(router)
      const post = (api: string, admin: string, body: unknown) => router(new Request(`https://router.test${surface === 'API' ? api : admin}`, {
        method: 'POST', headers: { ...bearer(surface === 'API' ? token : 'admin-secret'), 'content-type': 'application/json' }, body: JSON.stringify(body)
      }))
      const add = (body: Record<string, unknown>) => post('/api/v1/models', '/admin/profiles/add', body)
      const config = (id: string, body: Record<string, unknown>) => post(`/api/v1/models/${id}`, '/admin/profiles/config', { profileId: id, ...body })
      const duplicate = (id: string) => post(`/api/v1/models/${id}/duplicate`, '/admin/profiles/duplicate', { profileId: id })
      const activate = (id: string) => post(`/api/v1/models/${id}/enable`, '/admin/profiles/activate', { profileId: id })
      return { db, store, add, config, duplicate, activate }
    }

    it.each([
      ['add', 'port'], ['add', 'callable name'], ['add', 'ID'],
      ['duplicate', 'port'], ['duplicate', 'callable name'], ['duplicate', 'ID'],
      ['config', 'port'], ['config', 'callable name'], ['config', 'ID']
    ] as const)('REQ-RUN-026: delayed legacy %s loses when Strata commits the %s first', async (action, claim) => {
      const { db, store, add, config, duplicate } = await setup()
      const modelRef = 'org/legacy-GGUF:IQ4_XS'
      const initial = await store.listProfiles()
      const legacy = buildCustomProfile({ modelRef, runtime: 'llamacpp', split: false, existing: initial })
      if (action !== 'add') expect((await add({ modelRef, runtime: 'llamacpp' })).status).toBe(201)
      const candidate = action === 'duplicate' ? buildDuplicateProfile(legacy, await store.listProfiles()) : legacy
      const port = action === 'config' ? 4850 : candidate.llamacpp!.bindPort
      const callName = action === 'config' ? 'racing-name' : candidate.publicAliases[1]!
      const configBody = claim === 'port' ? { llamacpp: { bindPort: port } } : claim === 'callable name' ? { callName } : { name: 'Stale legacy edit' }
      const boundary = db.pauseNextProfileWrite()
      const pending = action === 'add' ? add({ modelRef, runtime: 'llamacpp' }) : action === 'duplicate' ? duplicate(legacy.id) : config(legacy.id, configBody)
      await boundary.pending
      try {
        let winnerId = candidate.id
        if (claim === 'ID') {
          if (action === 'add') expect((await add({ modelRef, runtime: 'llamacpp' })).status).toBe(201)
          if (action === 'duplicate') expect((await duplicate(legacy.id)).status).toBe(201)
          expect((await config(candidate.id, { runtime: 'strata', name: 'Committed Strata', modelRef: 'org/committed-GGUF:IQ4_XS' })).status).toBe(200)
        } else {
          const ref = claim === 'callable name' && action === 'add' ? modelRef : 'org/committed-GGUF:IQ4_XS'
          const created = await add({ modelRef: ref, runtime: 'strata', strata: { bindPort: claim === 'port' ? port : 4900 } })
          expect(created.status).toBe(201)
          const { model } = await created.json() as { model: { id: string } }
          winnerId = model.id
          if (claim === 'callable name' && action !== 'add') expect((await config(winnerId, { callName })).status).toBe(200)
        }
        const committed = await store.listProfiles()
        const audit = await store.listAudit(30)
        expect(committed.find(({ id }) => id === winnerId)).toMatchObject({ runtime: 'strata', strata: { resolvedRevision: 'a'.repeat(40) } })
        boundary.release()
        const refused = await pending
        expect(refused.status).toBe(409)
        expect(await refused.json()).toMatchObject(claim === 'ID' && action !== 'config'
          ? { error: 'duplicate_profile', profileId: candidate.id } : { error: 'profile_changed' })
        expect(await store.listProfiles()).toEqual(committed)
        expect(await store.listAudit(30)).toEqual(audit)
      } finally {
        boundary.release()
      }
    })

    it.each(['llamacpp', 'vllm'] as const)('REQ-RUN-026: outgoing Strata conversion to %s rejects an identical replacement incarnation', async (runtime) => {
      const { db, store, add, config } = await setup()
      const body = { runtime: 'strata', modelRef: 'org/original-GGUF:IQ4_XS' }
      const added = await add(body)
      expect(added.status).toBe(201)
      const { model: { id } } = await added.json() as { model: { id: string } }
      const original = await store.getProfileById(id)
      const boundary = db.pauseNextProfileWrite()
      const pending = config(id, { runtime, modelRef: 'org/destination' })
      await boundary.pending
      try {
        await store.deleteProfile(id)
        expect((await add(body)).status).toBe(201)
        expect(await store.getProfileById(id)).toEqual(original)
      } finally {
        boundary.release()
      }
      const refused = await pending
      expect(refused.status).toBe(409)
      expect(await refused.json()).toMatchObject({ error: 'profile_changed' })
      expect(await store.getProfileById(id)).toEqual(original)
      expect((await store.listAudit(30)).filter(({ type }) => type === 'profile_configured')).toEqual([])
    })

    it.each(['port', 'callable name'] as const)('REQ-RUN-026: outgoing Strata conversion checks the destination %s against a committed legacy claim', async (claim) => {
      const { db, store, add, config } = await setup()
      const added = await add({ runtime: 'strata', modelRef: 'org/original-GGUF:IQ4_XS' })
      expect(added.status).toBe(201)
      const { model: { id } } = await added.json() as { model: { id: string } }
      const original = await store.getProfileById(id)
      const boundary = db.pauseNextProfileWrite()
      const pending = config(id, { runtime: 'vllm', modelRef: 'org/destination', vllm: { bindPort: 4800 }, callName: 'destination-name' })
      await boundary.pending
      try {
        const legacy = await add({ runtime: 'vllm', modelRef: 'org/legacy' })
        expect(legacy.status).toBe(201)
        const { model } = await legacy.json() as { model: { id: string } }
        expect((await config(model.id, claim === 'port' ? { vllm: { bindPort: 4800 } } : { callName: 'destination-name' })).status).toBe(200)
      } finally {
        boundary.release()
      }
      const refused = await pending
      expect(refused.status).toBe(409)
      expect(await refused.json()).toMatchObject({ error: 'profile_changed' })
      expect(await store.getProfileById(id)).toEqual(original)
      expect((await store.listAudit(30)).filter(({ type, target }) => type === 'profile_configured' && target === id)).toEqual([])
    })

    it.each([
      ['add', 'port'], ['add', 'callable name'],
      ['duplicate', 'port'], ['duplicate', 'callable name'],
      ['config', 'port'], ['config', 'callable name']
    ] as const)('REQ-RUN-026: delayed legacy %s loses when an outgoing Strata conversion commits the destination %s first', async (action, claim) => {
      const { db, store, add, config, duplicate } = await setup()
      const added = await add({ runtime: 'strata', modelRef: 'org/original-GGUF:IQ4_XS' })
      expect(added.status).toBe(201)
      const { model: { id } } = await added.json() as { model: { id: string } }
      const modelRef = 'org/legacy'
      const legacy = buildCustomProfile({ modelRef, runtime: 'vllm', split: false, existing: await store.listProfiles() })
      if (action !== 'add') expect((await add({ modelRef, runtime: 'vllm' })).status).toBe(201)
      const candidate = action === 'duplicate' ? buildDuplicateProfile(legacy, await store.listProfiles()) : legacy
      const port = action === 'config' ? 4850 : candidate.vllm!.bindPort
      const callName = action === 'config' ? 'destination-name' : candidate.publicAliases[1]!
      const boundary = db.pauseNextProfileWrite()
      const pending = action === 'add' ? add({ modelRef, runtime: 'vllm' }) : action === 'duplicate' ? duplicate(legacy.id)
        : config(legacy.id, claim === 'port' ? { vllm: { bindPort: port } } : { callName })
      await boundary.pending
      try {
        const converted = await config(id, {
          runtime: 'vllm', modelRef: 'org/destination', vllm: { bindPort: claim === 'port' ? port : 5800 },
          ...(claim === 'callable name' ? { callName } : {})
        })
        expect(converted.status).toBe(200)
        const committed = await store.listProfiles()
        const audit = await store.listAudit(30)
        expect(committed.find((profile) => profile.id === id)).toMatchObject({ runtime: 'vllm', vllm: { bindPort: claim === 'port' ? port : 5800 } })
        if (claim === 'callable name') expect(committed.find((profile) => profile.id === id)?.publicAliases).toContain(callName)
        boundary.release()
        const refused = await pending
        expect(refused.status).toBe(409)
        expect(await refused.json()).toMatchObject({ error: 'profile_changed' })
        expect(await store.listProfiles()).toEqual(committed)
        expect(await store.listAudit(30)).toEqual(audit)

        // The conversion does not reserve a port permanently: a later legacy
        // edit can explicitly reuse that now-visible legacy port.
        if (action === 'config' && claim === 'port') {
          expect((await config(legacy.id, { vllm: { bindPort: port } })).status).toBe(200)
          expect(await store.getProfileById(legacy.id)).toMatchObject({ vllm: { bindPort: port } })
        }
      } finally {
        boundary.release()
      }
    })

    it.each([
      ['round trip', 'current'], ['round trip', 'older'],
      ['settings edit', 'current'], ['settings edit', 'older']
    ] as const)('REQ-RUN-026: delayed legacy reuse after a peer %s with a %s row', async (change, row) => {
      const { db, store, add, config } = await setup()
      const port = 4850
      const legacyModel = async (modelRef: string, bindPort: number) => {
        const response = await add({ runtime: 'vllm', modelRef })
        expect(response.status).toBe(201)
        const { model: { id } } = await response.json() as { model: { id: string } }
        expect((await config(id, { vllm: { bindPort } })).status).toBe(200)
        expect(await store.getProfileById(id)).toMatchObject({ vllm: { bindPort } })
        return id
      }
      const editing = await legacyModel('org/editing', 4900)
      const peer = await legacyModel('org/peer', port)
      if (row === 'older') {
        // Pre-incarnation persisted profile fixture.
        db.sql.prepare("UPDATE model_profiles SET profile_json = json_remove(profile_json, '$._incarnation') WHERE id = ?").run(peer)
      }
      const reuse = { vllm: { bindPort: port } }
      const boundary = db.pauseNextProfileWrite()
      const pending = config(editing, reuse)
      await boundary.pending
      try {
        if (change === 'round trip') {
          expect((await config(peer, { runtime: 'strata', modelRef: 'org/peer-GGUF:IQ4_XS', strata: { bindPort: 4950 } })).status).toBe(200)
          expect(await store.getProfileById(peer)).toMatchObject({ runtime: 'strata', strata: { bindPort: 4950 } })
          expect((await config(peer, { runtime: 'vllm', modelRef: 'org/peer', ...reuse })).status).toBe(200)
        } else {
          expect((await config(peer, { name: 'Updated peer settings' })).status).toBe(200)
        }
        expect(await store.getProfileById(peer)).toMatchObject({ runtime: 'vllm', ...reuse })
        const committed = await store.listProfiles()
        const audit = await store.listAudit(30)
        boundary.release()
        const result = await pending
        if (change === 'round trip') {
          expect(result.status).toBe(409)
          expect(await result.json()).toMatchObject({ error: 'profile_changed' })
          expect(await store.listProfiles()).toEqual(committed)
          expect(await store.listAudit(30)).toEqual(audit)
          expect((await config(editing, reuse)).status).toBe(200)
        } else {
          expect(result.status).toBe(200)
        }
        expect(await store.getProfileById(editing)).toMatchObject(reuse)
        expect(await store.getProfileById(peer)).toEqual(committed.find(({ id }) => id === peer))
      } finally {
        boundary.release()
      }
    })

    it('REQ-RUN-026: a nonconflicting legacy edit keeps established port reuse across an unrelated outgoing Strata conversion', async () => {
      const { db, store, add, config } = await setup()
      const added = await add({ runtime: 'strata', modelRef: 'org/original-GGUF:IQ4_XS' })
      expect(added.status).toBe(201)
      const { model: { id } } = await added.json() as { model: { id: string } }
      const first = DEFAULT_MODEL_PROFILES[0]!
      const sibling = { ...first, id: 'legacy-sibling', active: false, rolloutPercent: 0, publicAliases: ['codeflare-mesh', 'sibling'] }
      expect(await store.setProfile(sibling)).toBe(true)
      const boundary = db.pauseNextProfileWrite()
      const pending = config(first.id, { name: 'Committed legacy edit' })
      await boundary.pending
      try {
        expect((await config(id, { runtime: 'vllm', modelRef: 'org/destination', vllm: { bindPort: 5800 } })).status).toBe(200)
      } finally {
        boundary.release()
      }
      expect((await pending).status).toBe(200)
      expect(await store.getProfileById(first.id)).toMatchObject({ displayName: 'Committed legacy edit', active: true, rolloutPercent: 100, meshllm: { bindPort: first.meshllm!.bindPort } })
      expect(await store.getProfileById(sibling.id)).toEqual(sibling)
      expect((await store.listAudit(30)).filter(({ target, type }) => target === first.id && type === 'profile_configured')).toHaveLength(1)
    })

    it('REQ-RUN-009: delayed legacy settings cannot restore rollout after Strata displaces the active model', async () => {
      const { db, store, add, config, activate } = await setup()
      const added = await add({ runtime: 'strata', modelRef: 'org/displacing-GGUF:IQ4_XS' })
      expect(added.status).toBe(201)
      const { model: { id } } = await added.json() as { model: { id: string } }
      const legacy = DEFAULT_MODEL_PROFILES[0]!.id
      expect(await store.getProfileById(legacy)).toMatchObject({ active: true, rolloutPercent: 100 })
      const boundary = db.pauseNextProfileWrite()
      const pending = config(legacy, { name: 'Stale legacy settings' })
      await boundary.pending
      try {
        expect((await activate(id)).status).toBe(200)
        const committed = await store.listProfiles()
        const audit = await store.listAudit(30)
        boundary.release()
        const refused = await pending
        expect(refused.status).toBe(409)
        expect(await refused.json()).toMatchObject({ error: 'profile_changed' })
        expect(await store.listProfiles()).toEqual(committed)
        expect(await store.listAudit(30)).toEqual(audit)
        expect((await store.listProfiles()).filter((profile) => profile.active).map((profile) => profile.id)).toEqual([id])
        expect(await store.getProfileById(legacy)).toMatchObject({ active: false, rolloutPercent: 0 })
        expect(await store.getProfileByPublicModel('codeflare-mesh')).toMatchObject({ id, active: true, rolloutPercent: 100 })
      } finally {
        boundary.release()
      }
    })

    it('REQ-RUN-016: legacy settings can reassign an active model, leaving it inactive in the new mesh', async () => {
      const { store, config } = await setup()
      await store.putConfig('meshes', [{ name: 'Development', createdAt: 1 }])
      const legacy = DEFAULT_MODEL_PROFILES[0]!
      expect((await config(legacy.id, { meshId: 'development' })).status).toBe(200)
      expect(await store.getProfileById(legacy.id)).toMatchObject({
        meshId: 'development', active: false, rolloutPercent: 0, publicAliases: ['codeflare-mesh-development', ...legacy.publicAliases.slice(1)]
      })
      expect(await store.getProfileByPublicModel('codeflare-mesh')).toBeUndefined()
      expect((await store.listAudit(30)).filter(({ target, type }) => target === legacy.id && type === 'model_mesh_assigned')).toHaveLength(1)
    })
  })

  it.each(['round trip', 'settings edit'] as const)('REQ-RUN-026: MemoryStore matches legacy port reuse after a peer %s', async (change) => {
    const store = new MemoryStore()
    const editing = buildCustomProfile({ modelRef: 'org/editing', runtime: 'vllm', split: false, existing: [] })
    const peer = buildCustomProfile({ modelRef: 'org/peer', runtime: 'vllm', split: false, existing: [editing] })
    const reuse = { ...editing, version: 2, vllm: { ...editing.vllm!, bindPort: peer.vllm!.bindPort } }
    expect(await store.setProfile(editing)).toBe(true)
    expect(await store.setProfile(peer)).toBe(true)
    const catalog = await store.listProfiles()
    const expected = catalog.find(({ id }) => id === editing.id)!
    const other = catalog.find(({ id }) => id === peer.id)!
    if (change === 'round trip') {
      const modelRef = 'org/peer-GGUF:IQ4_XS'
      const strata = buildCustomProfile({ modelRef, runtime: 'strata', split: false, existing: catalog, strata: { modelRef, bindPort: 4800 } })
      expect(await store.setProfileIfCurrent({ ...strata, id: peer.id, version: 2 }, other, catalog)).toBe(true)
      const checked = await store.listProfiles()
      expect(await store.setProfileIfCurrent({ ...peer, version: 3 }, checked.find(({ id }) => id === peer.id)!, checked)).toBe(true)
    } else {
      expect(await store.setProfileIfCurrent({ ...other, displayName: 'Updated peer settings', version: 2 }, other, catalog)).toBe(true)
    }
    if (change === 'round trip') {
      const fresh = await store.listProfiles()
      expect(await store.setProfileIfCurrent(reuse, expected, catalog)).toBe(false)
      expect(await store.listProfiles()).toEqual(fresh)
      expect(await store.setProfileIfCurrent(reuse, fresh.find(({ id }) => id === editing.id)!, fresh)).toBe(true)
    } else {
      expect(await store.setProfileIfCurrent(reuse, expected, catalog)).toBe(true)
    }
    expect((await store.listProfiles()).find(({ id }) => id === editing.id)).toEqual(reuse)
  })

  it('REQ-RUN-026: D1 preserves shared mesh aliases and legacy-only port reuse', async () => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1)
    const first = DEFAULT_MODEL_PROFILES[0]!
    const second = { ...first, id: 'legacy-sibling', publicAliases: ['codeflare-mesh', 'sibling'] }
    const modelRef = 'org/shared-mesh-GGUF:IQ4_XS'
    const strata = buildCustomProfile({ modelRef, runtime: 'strata', split: false, existing: [], strata: { modelRef, bindPort: 4800 } })
    await store.setProfile(first)
    expect(await store.setProfileIfCurrent(strata, null)).toBe(true)
    await store.setProfile(second)
    expect(await store.listProfiles()).toEqual([strata, second, first])
  })

  it.each(['api-enable', 'api-disable', 'admin-activate', 'admin-rollout', 'legacy-enable', 'legacy-rollout'] as const)('REQ-RUN-026: D1 %s preserves a newer Strata pin and settings', async (action) => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1)
    const { router } = routerFixture({ store, requestId: () => crypto.randomUUID(), strataHubFetcher: async () => Response.json({ sha: 'a'.repeat(40) }) })
    const { token } = await mintKey(router)
    const post = (path: string, body: unknown, credential = token) => router(new Request(`https://router.test${path}`, {
      method: 'POST', headers: { ...bearer(credential), 'content-type': 'application/json' }, body: JSON.stringify(body)
    }))
    const added = await post('/api/v1/models', { runtime: 'strata', modelRef: 'org/rollout-GGUF:IQ4_XS' })
    expect(added.status).toBe(201)
    const { model: { id } } = await added.json() as { model: { id: string } }
    const legacy = DEFAULT_MODEL_PROFILES[0]!.id
    const modelPath = `/api/v1/models/${id}`
    const activatesLegacy = action === 'legacy-enable' || action === 'legacy-rollout'
    if (action === 'api-disable' || activatesLegacy) {
      expect((await post(`${modelPath}/enable`, {})).status).toBe(200)
    }
    const boundary = db.pauseNextProfileWrite()
    const pending = action === 'admin-rollout' || action === 'legacy-rollout'
      ? post('/admin/profiles/rollout', { profileId: activatesLegacy ? legacy : id, rolloutPercent: 30 }, 'admin-secret')
      : action === 'admin-activate' ? post('/admin/profiles/activate', { profileId: id }, 'admin-secret')
      : action === 'legacy-enable' ? post(`/api/v1/models/${legacy}/enable`, {})
      : post(`${modelPath}/${action === 'api-enable' ? 'enable' : 'disable'}`, {})
    await boundary.pending
    const edited = await post(modelPath, { name: 'Committed settings', strata: { revision: 'b'.repeat(40), vision: 'off' } })
    boundary.release()
    expect(edited.status).toBe(200)
    const response = await pending
    expect(response.status).toBe(200)
    const rollout = action === 'api-disable' || activatesLegacy ? 0 : action === 'admin-rollout' ? 30 : 100
    expect(await store.getProfileById(id)).toMatchObject({
      displayName: 'Committed settings', active: rollout > 0, rolloutPercent: rollout,
      strata: { resolvedRevision: 'b'.repeat(40), vision: 'off' }
    })
    const expectedActive = activatesLegacy ? [legacy] : rollout > 0 ? [id] : []
    expect((await store.listProfiles()).filter((profile) => profile.active).map((profile) => profile.id)).toEqual(expectedActive)
    expect((await store.listAudit(20)).filter((event) => event.type === 'profile_configured' && event.target === id)).toHaveLength(1)
  })

  it('REQ-RUN-016: D1 activation of a concurrently removed target leaves the current active profile untouched', async () => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1)
    const { router } = routerFixture({ store, requestId: () => crypto.randomUUID() })
    const { token } = await mintKey(router)
    const active = DEFAULT_MODEL_PROFILES[0]!
    const target = { ...active, id: 'target', active: false, rolloutPercent: 0 }
    await store.setProfile(target)
    const boundary = db.pauseNextProfileWrite()
    const pending = router(new Request('https://router.test/api/v1/models/target/enable', { method: 'POST', headers: bearer(token) }))
    await boundary.pending
    await store.deleteProfile(target.id)
    boundary.release()
    const response = await pending
    expect(response.status).toBe(404)
    expect(await response.json()).toMatchObject({ error: 'unknown_profile' })
    expect(await store.listProfiles()).toEqual([active])
    expect((await store.listAudit(20)).filter((event) => event.type === 'profile_activated')).toHaveLength(0)
  })

  it('REQ-RUN-016: D1 concurrent activations preserve exclusivity without losing disjoint mesh actives', async () => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1)
    const { router } = routerFixture({ store, requestId: () => crypto.randomUUID() })
    const { token } = await mintKey(router)
    const base = DEFAULT_MODEL_PROFILES[0]!
    await store.setProfile({ ...base, id: 'target-a', active: false, rolloutPercent: 0 })
    await store.setProfile({ ...base, id: 'target-b', active: false, rolloutPercent: 0 })
    await store.setProfile({ ...base, id: 'disjoint', meshId: 'development', publicAliases: ['codeflare-mesh-development', 'disjoint'] })
    const enable = (id: string) => router(new Request(`https://router.test/api/v1/models/${id}/enable`, { method: 'POST', headers: bearer(token) }))
    const boundary = db.pauseNextProfileWrite()
    const pending = enable('target-a')
    await boundary.pending
    const second = await enable('target-b')
    boundary.release()
    expect(second.status).toBe(200)
    expect((await pending).status).toBe(200)
    expect((await store.listProfiles()).filter((profile) => profile.active).map((profile) => profile.id)).toEqual(['disjoint', 'target-a'])
  })

  it('REQ-RUN-016: D1 activation displaces cross-mesh alias overlaps and same-mesh actives but preserves disjoint actives', async () => {
    const db = new FakeD1Database()
    const store = new D1Store(db as unknown as D1Database, () => 1)
    const base = DEFAULT_MODEL_PROFILES[0]!
    const target = { ...base, id: 'target', active: false, rolloutPercent: 0, publicAliases: ['codeflare-mesh', 'shared'] }
    await store.setProfile(target)
    await store.setProfile({ ...base, id: 'same-mesh', publicAliases: ['same'] })
    await store.setProfile({ ...base, id: 'overlapping', meshId: 'operations', publicAliases: ['codeflare-mesh-operations', 'shared'] })
    const disjoint = { ...base, id: 'disjoint', meshId: 'development', publicAliases: ['codeflare-mesh-development', 'other'] }
    await store.setProfile(disjoint)
    expect(await store.setActiveProfile(target.id, 100)).toEqual(['overlapping', 'same-mesh'])
    expect(await store.getProfileByPublicModel('shared')).toMatchObject({ id: target.id, active: true, rolloutPercent: 100 })
    for (const id of ['same-mesh', 'overlapping']) {
      expect(await store.getProfileById(id)).toMatchObject({ active: false, rolloutPercent: 0, version: base.version + 1 })
    }
    expect(await store.getProfileById(disjoint.id)).toEqual(disjoint)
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
