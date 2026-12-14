/**
 * control-plane API: node listing and lifecycle.
 *
 * One slice of the control-plane suite; shared fixtures live in
 * `./router-test-support`.
 */
import { bearer, heartbeatBody, makeMesh, mintKey, routerFixture } from './router-test-support'
import { createTokenRecord, hashToken } from './auth'
import { describe, expect, it } from 'vitest'
import { buildCustomProfile } from './profiles'
import { nodeFixture } from './test-helpers'
import type { NodeMetrics } from './types'

describe('control-plane API: node listing and lifecycle', () => {
  it('REQ-API-002 exposes per-node runtime install status to automation callers', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.putConfig('desired_llamacpp_version', 'b9912')
    await store.upsertNode({
      ...nodeFixture(),
      runtime: 'llamacpp',
      metrics: { runtimeKind: 'llamacpp', runtimeState: 'dependency-missing', activeRequests: 0, lastError: 'llama-server checksum mismatch' }
    })

    const status = await router(new Request('https://router.test/api/v1/status', { headers: bearer(key.token) }))
    const nodes = await router(new Request('https://router.test/api/v1/nodes', { headers: bearer(key.token) }))
    const statusBody = await status.json() as { runtimeInstalls: Array<Record<string, unknown>> }
    const nodesBody = await nodes.json() as { nodes: Array<{ runtimeInstall?: Record<string, unknown> }> }

    expect(statusBody.runtimeInstalls).toContainEqual(expect.objectContaining({ nodeId: 'node-a', runtime: 'llamacpp', desiredVersion: 'b9912', installedVersion: null, state: 'failed', error: 'llama-server checksum mismatch' }))
    expect(nodesBody.nodes[0]?.runtimeInstall).toMatchObject({ runtime: 'llamacpp', desiredVersion: 'b9912', installedVersion: null, state: 'failed', error: 'llama-server checksum mismatch' })
  })

  it.each([true, false])('REQ-ADM-033 projects the installed Strata bundle only when an authenticated heartbeat reports its release tag (%s)', async (reportsReleaseTag) => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ nodeTokenVerifier: await hashToken('node-secret') }))
    const metrics = { strataControlVersion: '0.1.78', strataEngineVersion: '0.1.77' }
    const observed = reportsReleaseTag ? { ...metrics, strataReleaseVersion: 'v0.2.28' } : metrics
    const heartbeat = await router(new Request('https://router.test/node/heartbeat', {
      method: 'POST',
      headers: { ...bearer('node-secret'), 'content-type': 'application/json' },
      body: heartbeatBody({ runtime: 'strata', activeProfileIds: [], metrics: { runtimeKind: 'strata', runtimeState: 'ready', activeRequests: 0, ...observed } })
    }))
    expect(heartbeat.status).toBe(200)

    const admin = await router(new Request('https://router.test/admin/status', { headers: bearer('admin-secret') }))
    const status = await router(new Request('https://router.test/api/v1/status', { headers: bearer(key.token) }))
    const node = await router(new Request('https://router.test/api/v1/nodes/node-a', { headers: bearer(key.token) }))
    expect([admin.status, status.status, node.status]).toEqual([200, 200, 200])
    const expectedInstall = { runtime: 'strata', desiredVersion: 'v0.2.29', installedVersion: reportsReleaseTag ? 'v0.2.28' : null, state: reportsReleaseTag ? 'installed' : 'pending', error: null }
    const adminBody = await admin.json() as { nodes: unknown[] }
    expect(adminBody.nodes).toContainEqual(expect.objectContaining({ id: 'node-a', runtimeInstall: expectedInstall, metrics: expect.objectContaining(observed) }))
    const statusBody = await status.json() as { runtimeInstalls: unknown[] }
    expect(statusBody.runtimeInstalls).toContainEqual({ nodeId: 'node-a', ...expectedInstall })
    expect(await node.json()).toMatchObject({ node: { id: 'node-a', runtimeInstall: expectedInstall, metrics: observed } })
  })

  it('REQ-OBS-015 projects Strata recovery in authenticated status', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ nodeTokenVerifier: await hashToken('node-secret') }))
    const heartbeat = async (strataRecovery: string, apiReady?: boolean) => router(new Request('https://router.test/node/heartbeat', {
      method: 'POST', headers: { ...bearer('node-secret'), 'content-type': 'application/json' },
      body: heartbeatBody({ runtime: 'strata', activeProfileIds: [], metrics: { runtimeKind: 'strata', runtimeState: 'starting', activeRequests: 0, apiReady, strataRecovery } })
    }))
    expect((await heartbeat('restarting', false)).status).toBe(200)
    expect((await heartbeat('assumed-cuda-fault')).status).toBe(400)
    const status = await router(new Request('https://router.test/api/v1/status?detail=full', { headers: bearer(key.token) }))
    expect(status.status).toBe(200)
    expect(await status.json()).toMatchObject({ details: { nodes: [{ id: 'node-a', metrics: { apiReady: false, strataRecovery: 'restarting' } }] } })
    for (const strataRecovery of ['unloaded', 'failed', 'recovered']) {
      const apiReady = strataRecovery === 'unloaded' ? undefined : strataRecovery === 'recovered'
      expect((await heartbeat(strataRecovery, apiReady)).status).toBe(200)
      const detail = await router(new Request('https://router.test/api/v1/status?detail=full', { headers: bearer(key.token) }))
      const body = await detail.json() as { details: { nodes: Array<{ id: string; metrics: Record<string, unknown> }> } }
      const metrics = body.details.nodes.find((node) => node.id === 'node-a')?.metrics
      expect(metrics).toMatchObject({ strataRecovery })
      if (apiReady === undefined) expect(metrics).not.toHaveProperty('apiReady')
      else expect(metrics).toHaveProperty('apiReady', apiReady)
    }
  })

  it('REQ-OBS-016 validates and projects ready Strata placement', async () => {
    let now = 1_700_000_000_000
    const { router, store } = routerFixture({ now: () => now })
    const profile = { ...buildCustomProfile({ modelRef: 'qwen4-35b-a3b:Compact', split: false, runtime: 'strata', strata: { modelRef: 'qwen4-35b-a3b:Compact', contextWindow: 280576, bindPort: 4600 }, existing: [] }), active: true, rolloutPercent: 100, version: 14 }
    expect(await store.setProfile(profile)).toBe(true)
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ nodeTokenVerifier: await hashToken('node-secret') }))
    const base = { runtimeKind: 'strata', runtimeState: 'ready', activeRequests: 0, apiReady: true, loadedProfileId: profile.id, loadedProfileVersion: 14, platform: 'linux', cudaAvailable: true, readyModels: [profile.upstreamModel], strataContextWindow: 327680, strataVision: 'cpu', strataDrafting: 'mtp' }
    const placement = { vramExperts: 8000, nonVramExperts: 2240, pinnedRamExperts: 2000, ssdExperts: 240, effectiveReserveMib: 2480 }
    const heartbeat = async (metrics: Record<string, unknown>) => router(new Request('https://router.test/node/heartbeat', {
      method: 'POST', headers: { ...bearer('node-secret'), 'content-type': 'application/json' },
      body: heartbeatBody({ runtime: 'strata', activeProfileIds: [profile.id], publicModels: profile.publicAliases, metrics })
    }))
    expect((await heartbeat({ ...base, strataPlacement: placement })).status).toBe(200)
    for (const strataPlacement of [{}, { ...placement, log: 'private raw log' }, { ...placement, pinnedRamExperts: -1 }, { ...placement, ssdExperts: 5000 }]) {
      const rejected = await heartbeat({ ...base, strataPlacement })
      expect(rejected.status).toBe(400)
      expect(await rejected.json()).toMatchObject({ error: 'invalid_heartbeat', fields: ['metrics'] })
    }
    expect((await heartbeat({ ...base, apiReady: false, strataPlacement: placement })).status).toBe(400)
    const get = (path: string) => router(new Request(`https://router.test${path}`, { headers: bearer(key.token) }))
    type Projection = { id: string; displayStatus: string; metrics: Record<string, unknown> }
    const projections = async () => {
      const detail = await (await get('/api/v1/nodes/node-a')).json() as { node: Projection }
      const list = await (await get('/api/v1/nodes')).json() as { nodes: Projection[] }
      const status = await (await get('/api/v1/status?detail=full')).json() as { details: { nodes: Projection[] } }
      return [detail.node, list.nodes.find((n) => n.id === 'node-a')!, status.details.nodes.find((n) => n.id === 'node-a')!]
    }
    const checkPlacement = async (want: unknown, serving?: boolean) => {
      for (const { displayStatus, metrics } of await projections()) {
        expect(metrics.loadedProfileVersion).toBe(14)
        if (serving !== undefined) expect(displayStatus === 'Serving').toBe(serving)
        if (want === undefined) expect(metrics).not.toHaveProperty('strataPlacement')
        else expect(metrics.strataPlacement).toEqual(want)
      }
    }
    await checkPlacement(placement, true)
    expect((await router(new Request('https://router.test/api/v1/nodes/node-a'))).status).toBe(401)
    const partial = { effectiveReserveMib: 0 }
    expect((await heartbeat({ ...base, strataPlacement: partial })).status).toBe(200)
    await checkPlacement(partial, true)
    expect((await heartbeat(base)).status).toBe(200)
    await checkPlacement(undefined, true)
    expect((await heartbeat({ ...base, strataPlacement: placement })).status).toBe(200)
    now += 60_000
    await checkPlacement(undefined, false)
    expect((await heartbeat({ ...base, strataPlacement: placement })).status).toBe(200)
    await checkPlacement(placement, true)
    const current = (await store.listProfiles()).find((p) => p.id === profile.id)!
    expect(await store.setProfileIfCurrent({ ...current, version: 15 }, current)).toBe(true)
    await checkPlacement(undefined, false)
  })

  it('REQ-ADM-020 reports ready Strata with a rejected destination as Disconnected without dispatch', async () => {
    const capture: { request?: Request } = {}
    const { router, store } = routerFixture({ mesh: { fetch: async (input: RequestInfo | URL, init?: RequestInit) => {
      capture.request = new Request(input, init)
      return new Response(null, { status: 401 })
    } } as Fetcher })
    const profile = { ...buildCustomProfile({ modelRef: 'qwen4-35b-a3b:Compact', split: false, runtime: 'strata', strata: { modelRef: 'qwen4-35b-a3b:Compact', contextWindow: 280576, bindPort: 4600 }, existing: [] }), active: true, rolloutPercent: 100, version: 14 }
    expect(await store.setProfile(profile)).toBe(true)
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ runtime: 'strata', inferencePort: 9000, activeProfileIds: [profile.id], publicModels: profile.publicAliases,
      metrics: { runtimeKind: 'strata', runtimeState: 'ready', activeRequests: 0, apiReady: true, loadedProfileId: profile.id, loadedProfileVersion: 14, platform: 'linux', cudaAvailable: true, readyModels: [profile.upstreamModel], strataContextWindow: 327680 } }))
    for (const [path, token] of [['/api/v1/nodes/node-a', key.token], ['/admin/status', 'admin-secret']] as const) {
      const response = await router(new Request(`https://router.test${path}`, { headers: bearer(token) }))
      const body = await response.json() as { node?: unknown; nodes?: unknown[] }
      expect(body.node ?? body.nodes?.[0]).toMatchObject({ status: 'online', displayStatus: 'Disconnected' })
    }
    expect(capture.request).toBeUndefined()
  })

  it('REQ-ADM-020 reconfigures an expired node without probing or restoring Serving', async () => {
    let probes = 0
    const transport = makeMesh()
    const { router, store } = routerFixture({ mesh: { fetch: async (input: RequestInfo | URL, init?: RequestInit) => {
      probes++
      return transport.fetch(input, init)
    } } as Fetcher })
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ lastSeenAt: 1_700_000_000_000 - 45_001 }))
    const url = 'https://router.test/api/v1/nodes/node-a'
    const changed = await router(new Request(`${url}/reconfigure`, { method: 'POST', headers: { ...bearer(key.token), 'content-type': 'application/json' }, body: JSON.stringify({ displayName: 'Renamed' }) }))
    const detail = await router(new Request(url, { headers: bearer(key.token) }))
    for (const response of [changed, detail]) {
      expect(response.status).toBe(200)
      expect(await response.json()).toMatchObject({ node: { displayName: 'Renamed', status: 'offline', displayStatus: 'Offline' } })
    }
    expect(probes).toBe(0)
  })

  it('REQ-OBS-017 bounds decode observations to fresh authenticated serving projections', async () => {
    let now = 1_700_000_000_000
    let probeDelay = 0
    const transport = makeMesh()
    const { router, store } = routerFixture({ now: () => now, mesh: { fetch: async (input: RequestInfo | URL, init?: RequestInit) => {
      now += probeDelay
      return transport.fetch(input, init)
    } } as Fetcher })
    const profile = { ...buildCustomProfile({ modelRef: 'qwen4-35b-a3b:Compact', split: false, runtime: 'strata', strata: { modelRef: 'qwen4-35b-a3b:Compact', contextWindow: 280576, bindPort: 4600 }, existing: [] }), active: true, rolloutPercent: 100, version: 14 }
    expect(await store.setProfile(profile)).toBe(true)
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ nodeTokenVerifier: await hashToken('node-secret') }))
    const base = { runtimeKind: 'strata', runtimeState: 'ready', activeRequests: 0, apiReady: true, loadedProfileId: profile.id, loadedProfileVersion: 14, platform: 'linux', cudaAvailable: true, readyModels: [profile.upstreamModel], strataContextWindow: 327680 }
    const heartbeat = async (metrics: Record<string, unknown>) => router(new Request('https://router.test/node/heartbeat', {
      method: 'POST', headers: { ...bearer('node-secret'), 'content-type': 'application/json' },
      body: heartbeatBody({ runtime: 'strata', activeProfileIds: [profile.id], publicModels: profile.publicAliases, metrics })
    }))
    const sample = { observedAt: now - 10_000, gpuUtilPercent: 0, gpuPcieRxMiBPerSecond: 52.3, hostDiskReadMiBPerSecond: 0 }
    const newer = { observedAt: now - 1000, hostDiskReadMiBPerSecond: 5.3 }
    expect((await heartbeat({ ...base, strataDecodeSamples: [sample, newer] })).status).toBe(200)
    for (const strataDecodeSamples of [[], [newer, sample], [sample, sample], [{ observedAt: now }], [{ ...sample, raw: 'private' }], [{ ...sample, gpuUtilPercent: 101 }], [{ ...sample, hostDiskReadMiBPerSecond: -1 }], Array.from({ length: 13 }, (_, i) => ({ ...sample, observedAt: sample.observedAt + i }))]) {
      const rejected = await heartbeat({ ...base, strataDecodeSamples })
      expect(rejected.status).toBe(400)
      expect(await rejected.json()).toMatchObject({ error: 'invalid_heartbeat', fields: ['metrics'] })
    }
    expect((await heartbeat({ ...base, apiReady: false, strataDecodeSamples: [newer] })).status).toBe(400)
    const get = (path: string, token = key.token) => router(new Request(`https://router.test${path}`, { headers: bearer(token) }))
    const detail = async () => (await (await get('/api/v1/nodes/node-a')).json() as { node: { metrics: Record<string, unknown> } }).node.metrics
    expect((await detail()).strataDecodeSamples).toEqual([sample, newer])
    expect(await (await get('/api/v1/nodes')).json()).toMatchObject({ nodes: [{ id: 'node-a', metrics: { strataDecodeSamples: [sample, newer] } }] })
    expect(await (await get('/api/v1/status?detail=full')).json()).toMatchObject({ details: { nodes: [{ id: 'node-a', metrics: { strataDecodeSamples: [sample, newer] } }] } })
    expect((await router(new Request('https://router.test/api/v1/nodes/node-a'))).status).toBe(401)
    const console = await get('/admin/status', 'admin-secret')
    expect(console.status).toBe(200)
    expect((await console.json() as { nodes: Array<{ metrics: unknown }> }).nodes[0]?.metrics).not.toHaveProperty('strataDecodeSamples')
    now += 35_000
    probeDelay = 1
    expect((await detail()).strataDecodeSamples).toEqual([newer])
    const current = (await store.listProfiles()).find((p) => p.id === profile.id)!
    expect(await store.setProfileIfCurrent({ ...current, version: 15 }, current)).toBe(true)
    expect(await detail()).not.toHaveProperty('strataDecodeSamples')
  })

  it('REQ-OBS-017 omits malformed stored decode observations without breaking serving projections', async () => {
    const { router, store } = routerFixture()
    const profile = { ...buildCustomProfile({ modelRef: 'qwen4-35b-a3b:Compact', split: false, runtime: 'strata', strata: { modelRef: 'qwen4-35b-a3b:Compact', contextWindow: 280576, bindPort: 4600 }, existing: [] }), active: true, rolloutPercent: 100, version: 14 }
    expect(await store.setProfile(profile)).toBe(true)
    const key = await mintKey(router)
    const node = nodeFixture({ runtime: 'strata', runtimeModel: profile.upstreamModel, publicModels: profile.publicAliases, activeProfileIds: [profile.id] })
    const metrics = { runtimeKind: 'strata', runtimeState: 'ready', activeRequests: 0, apiReady: true, loadedProfileId: profile.id, loadedProfileVersion: 14, platform: 'linux', cudaAvailable: true, readyModels: [profile.upstreamModel], strataContextWindow: 327680 }
    const routes = ['/api/v1/nodes/node-a', '/api/v1/nodes', '/api/v1/status?detail=full']
    type Projection = { id: string; displayStatus: string; metrics: Record<string, unknown> }
    for (const legacy of [{ observedAt: node.lastSeenAt, gpuUtilPercent: 10 }, [null], [{ observedAt: node.lastSeenAt, raw: 'private' }], false]) {
      // Older heartbeat validation passed through unknown fields to storage.
      await store.upsertNode({ ...node, metrics: { ...metrics, strataDecodeSamples: legacy } as unknown as NodeMetrics })
      for (const path of routes) {
        const res = await router(new Request(`https://router.test${path}`, { headers: bearer(key.token) }))
        expect(res.status, path).toBe(200)
        const body = await res.json() as { node?: Projection; nodes?: Projection[] | { total: number; online: number }; details?: { nodes: Projection[] } }
        const list = body.details?.nodes ?? (Array.isArray(body.nodes) ? body.nodes : [])
        const projected = body.node ?? list.find((n) => n.id === node.id)
        expect(projected).toMatchObject({ id: node.id, displayStatus: 'Serving', metrics })
        expect(projected?.metrics).not.toHaveProperty('strataDecodeSamples')
      }
    }
  })

  it('REQ-API-002 REQ-ADM-030 deactivates and reactivates a node over the automation API', async () => {
    const { router, store } = routerFixture()
    await store.upsertNode(nodeFixture())
    const key = await mintKey(router)

    const off = await router(new Request('https://router.test/api/v1/nodes/node-a/deactivate', { method: 'POST', headers: bearer(key.token) }))
    expect(off.status).toBe(200)
    expect((await off.json() as { node: { deactivated: boolean } }).node.deactivated).toBe(true)
    // The machine-facing node projection surfaces the taint so fleet tooling can read it back.
    const got = await router(new Request('https://router.test/api/v1/nodes/node-a', { headers: bearer(key.token) }))
    expect((await got.json() as { node: { deactivated: boolean } }).node.deactivated).toBe(true)

    const on = await router(new Request('https://router.test/api/v1/nodes/node-a/activate', { method: 'POST', headers: bearer(key.token) }))
    expect(on.status).toBe(200)
    expect((await on.json() as { node: { deactivated: boolean } }).node.deactivated).toBe(false)
    expect(store.audit.some((event) => event.type === 'node_activated' && event.target === 'node-a')).toBe(true)
  })

  it('REQ-API-004 lists nodes as projections without token verifiers', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'node-x', nodeTokenVerifier: 'node-verifier-hash', upstreamTokenVerifier: 'up-verifier-hash' }))
    const res = await router(new Request('https://router.test/api/v1/nodes', { headers: bearer(key.token) }))
    expect(res.status).toBe(200)
    const body = await res.json() as { nodes: Array<{ id: string }>; nextCursor: string | null }
    expect(body.nodes.map((node) => node.id)).toContain('node-x')
    const serialized = JSON.stringify(body)
    expect(serialized).not.toContain('node-verifier-hash')
    expect(serialized).not.toContain('up-verifier-hash')
    expect(serialized).not.toContain('inferencePort')
  })

  it('REQ-API-012 filters the node list by status and search', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'node-fresh', displayName: 'Alpha', status: 'online' }))
    await store.upsertNode(nodeFixture({ id: 'node-stale', displayName: 'Beta', status: 'offline' }))
    const online = await (await router(new Request('https://router.test/api/v1/nodes?status=online', { headers: bearer(key.token) }))).json() as { nodes: Array<{ id: string }> }
    expect(online.nodes.map((node) => node.id)).toEqual(['node-fresh'])
    const offline = await (await router(new Request('https://router.test/api/v1/nodes?status=offline', { headers: bearer(key.token) }))).json() as { nodes: Array<{ id: string }> }
    expect(offline.nodes.map((node) => node.id)).toEqual(['node-stale'])
    const bySearch = await (await router(new Request('https://router.test/api/v1/nodes?q=alph', { headers: bearer(key.token) }))).json() as { nodes: Array<{ id: string }> }
    expect(bySearch.nodes.map((node) => node.id)).toEqual(['node-fresh'])
  })

  it('REQ-API-012 filters and pages on the heartbeat status at projection time', async () => {
    const start = 1_700_000_000_000 + 45_000
    let now = start
    const transport = makeMesh()
    const { router, store } = routerFixture({ now: () => now, mesh: { fetch: async (input: RequestInfo | URL, init?: RequestInit) => {
      now = start + 1
      return transport.fetch(input, init)
    } } as Fetcher })
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'a-expiring' }))
    await store.upsertNode(nodeFixture({ id: 'b-live', lastSeenAt: start }))
    const list = async (status: string) => await (await router(new Request(`https://router.test/api/v1/nodes?status=${status}&limit=1`, { headers: bearer(key.token) }))).json()
    expect(await list('online')).toMatchObject({ nodes: [{ id: 'b-live', status: 'online', displayStatus: 'Preparing' }], nextCursor: null })
    expect(await list('offline')).toMatchObject({ nodes: [{ id: 'a-expiring', status: 'offline', displayStatus: 'Offline' }], nextCursor: null })
  })

  it('REQ-API-012 paginates the node list by id cursor', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    for (const suffix of ['a', 'b', 'c']) await store.upsertNode(nodeFixture({ id: `node-${suffix}` }))
    const first = await (await router(new Request('https://router.test/api/v1/nodes?limit=2', { headers: bearer(key.token) }))).json() as { nodes: Array<{ id: string }>; nextCursor: string | null }
    expect(first.nodes.map((node) => node.id)).toEqual(['node-a', 'node-b'])
    expect(first.nextCursor).toBe('node-b')
    const second = await (await router(new Request('https://router.test/api/v1/nodes?limit=2&cursor=node-b', { headers: bearer(key.token) }))).json() as { nodes: Array<{ id: string }>; nextCursor: string | null }
    expect(second.nodes.map((node) => node.id)).toEqual(['node-c'])
    expect(second.nextCursor).toBeNull()
  })

  it('REQ-API-004 returns a single node and 404 for an unknown node', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'node-solo' }))
    const found = await router(new Request('https://router.test/api/v1/nodes/node-solo', { headers: bearer(key.token) }))
    expect(found.status).toBe(200)
    expect((await found.json() as { node: { id: string } }).node.id).toBe('node-solo')
    const missing = await router(new Request('https://router.test/api/v1/nodes/node-ghost', { headers: bearer(key.token) }))
    expect(missing.status).toBe(404)
  })

  it('REQ-API-004 decommissions a node and revokes its credentials', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'node-doomed' }))
    await store.putToken(await createTokenRecord('node', 'node-secret', 1_700_000_000_000, 'node-doomed'))
    const res = await router(new Request('https://router.test/api/v1/nodes/node-doomed', { method: 'DELETE', headers: bearer(key.token) }))
    expect(res.status).toBe(200)
    // Decommission removes the node from the store, not just soft-revokes it.
    expect(await store.getNode('node-doomed')).toBeUndefined()
    // The node's credential is revoked so it can no longer authenticate.
    const nodeTokens = await store.listTokens('node')
    expect(nodeTokens.filter((token) => token.nodeId === 'node-doomed' && token.active)).toHaveLength(0)
    const event = store.audit.find((entry) => entry.type === 'node_revoked' && entry.target === 'node-doomed')
    expect(event?.actor).toBe(`automation:${key.id}`)
    // Decommissioning an unknown node is a 404.
    expect((await router(new Request('https://router.test/api/v1/nodes/node-ghost', { method: 'DELETE', headers: bearer(key.token) }))).status).toBe(404)
  })

  it('REQ-SEC-002 hides a revoked tombstone node from every fleet listing', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'node-live', status: 'online' }))
    await store.upsertNode(nodeFixture({ id: 'node-tombstone', status: 'online' }))
    // Simulate a mid-revoke failure (or a legacy revoke): the row is marked revoked but the
    // deleteNode step never ran, so the tombstone lingers in storage.
    await store.revokeNode('node-tombstone', 1_700_000_000_000)
    expect(await store.getNode('node-tombstone')).toBeDefined()

    // A revoked tombstone must not surface in listNodes or in the automation node list.
    const listed = await store.listNodes(1_700_000_000_000)
    expect(listed.map((node) => node.id)).toEqual(['node-live'])
    const api = await router(new Request('https://router.test/api/v1/nodes', { headers: bearer(key.token) }))
    expect(((await api.json()) as { nodes: { id: string }[] }).nodes.map((node) => node.id)).toEqual(['node-live'])
    // The single-node GET treats the tombstone as gone too (404, not the projection).
    expect((await router(new Request('https://router.test/api/v1/nodes/node-tombstone', { headers: bearer(key.token) }))).status).toBe(404)
  })

  it('REQ-API-004 decommission reaps a lingering revoked tombstone row', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'node-tombstone', status: 'online' }))
    // Leave a revoked-but-undeleted tombstone (deleteNode never ran).
    await store.revokeNode('node-tombstone', 1_700_000_000_000)
    expect(await store.getNode('node-tombstone')).toBeDefined()
    // Decommission must still reach it (getNode, not the revoked-filtered listNodes) and hard-delete it.
    const res = await router(new Request('https://router.test/api/v1/nodes/node-tombstone', { method: 'DELETE', headers: bearer(key.token) }))
    expect(res.status).toBe(200)
    expect(await store.getNode('node-tombstone')).toBeUndefined()
  })

  it('REQ-ADM-023 refuses reconfigure and admin config for a revoked node', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'node-tombstone', status: 'online' }))
    await store.revokeNode('node-tombstone', 1_700_000_000_000)
    // A revoked node is treated as gone: the reconfigure/config endpoints refuse it as unknown
    // (matching GET's 404), even though getNode can still reach it for decommission cleanup.
    const res = await router(new Request('https://router.test/api/v1/nodes/node-tombstone/reconfigure', { method: 'POST', headers: { ...bearer(key.token), 'content-type': 'application/json' }, body: JSON.stringify({ maxVramGbOverride: 6 }) }))
    expect(res.status).toBe(404)
    // The admin console config path (handleNodeConfig) refuses it identically.
    const adminConfig = await router(new Request('https://router.test/admin/nodes/node-tombstone/config', { method: 'POST', headers: { ...bearer('admin-secret'), 'content-type': 'application/json' }, body: JSON.stringify({ maxVramGbOverride: 6 }) }))
    expect(adminConfig.status).toBe(404)
  })

  it('REQ-ADM-023 reconfigures node name and VRAM override through the automation API', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture({ id: 'node-weak' }))
    const res = await router(new Request('https://router.test/api/v1/nodes/node-weak/reconfigure', { method: 'POST', headers: { ...bearer(key.token), 'content-type': 'application/json' }, body: JSON.stringify({ displayName: 'Mac mini', maxVramGbOverride: 6 }) }))
    expect(res.status).toBe(200)
    expect((await res.json() as { node: { displayName: string; maxVramGbOverride: number } }).node).toMatchObject({ displayName: 'Mac mini', maxVramGbOverride: 6 })
    expect((await store.getNode('node-weak'))).toMatchObject({ displayName: 'Mac mini', maxVramGbOverride: 6 })
    // Unknown node is 404; a request without an automation key is 401.
    expect((await router(new Request('https://router.test/api/v1/nodes/node-ghost/reconfigure', { method: 'POST', headers: { ...bearer(key.token), 'content-type': 'application/json' }, body: JSON.stringify({ maxVramGbOverride: 6 }) }))).status).toBe(404)
    expect((await router(new Request('https://router.test/api/v1/nodes/node-weak/reconfigure', { method: 'POST', headers: { ...bearer('nope'), 'content-type': 'application/json' }, body: JSON.stringify({ maxVramGbOverride: 6 }) }))).status).toBe(401)
  })

  it('REQ-ADM-032 REQ-API-004 force reloads a node over the automation API', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    await store.upsertNode(nodeFixture())
    const res = await router(new Request('https://router.test/api/v1/nodes/node-a/reload', { method: 'POST', headers: bearer(key.token) }))
    expect(res.status).toBe(200)
    const { reloadNonce } = await res.json() as { reloadNonce: string }
    expect(reloadNonce).toBeTruthy()
    // The directive lands on the node record so the next heartbeat carries it, and the request is audited.
    expect((await store.getNode('node-a'))?.reloadNonce).toBe(reloadNonce)
    expect(store.audit.some((event) => event.type === 'node_reload_requested' && event.target === 'node-a' && event.actor.startsWith('automation:'))).toBe(true)
    // Unknown node is 404; a request without an automation key is 401.
    expect((await router(new Request('https://router.test/api/v1/nodes/node-ghost/reload', { method: 'POST', headers: bearer(key.token) }))).status).toBe(404)
    expect((await router(new Request('https://router.test/api/v1/nodes/node-a/reload', { method: 'POST', headers: bearer('nope') }))).status).toBe(401)
  })

})
