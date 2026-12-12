import { readFileSync } from 'node:fs'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { bearer, heartbeatBody, mintKey, routerFixture } from './router-test-support'

const baseline = 'v0.2.29'
const published = 'v0.2.28'
const mismatched = 'v0.2.30'
const publisher = 'Niko1221/Strata'
const feedName = 'strata-feed.json'
const signatureName = `${feedName}.sig`

// Public github.com/Niko1221/Strata v0.2.28 assets (847042464 and 847042412).
// Feed bytes are exact; only the signature envelope’s line ending is normalized.
const feed = new Uint8Array(readFileSync(new URL(`./test-fixtures/strata-v0.2.28/${feedName}`, import.meta.url)))
const signature = new Uint8Array(readFileSync(new URL(`./test-fixtures/strata-v0.2.28/${signatureName}`, import.meta.url)))
// Add only JSON whitespace: the decoded metadata is unchanged, but its signed bytes are not.
const tamperedFeed = new Uint8Array(feed.length + 1)
tamperedFeed.set(feed)
tamperedFeed[feed.length] = 0x0a

function strataReleaseFetcher(options: { tag?: string; tampered?: boolean; draft?: boolean; prerelease?: boolean; publishedAt?: string | null } = {}): typeof fetch {
  const { tag = published, tampered = false, draft = false, prerelease = false, publishedAt = '2026-12-05T09:01:02Z' } = options
  const bytes = tampered ? tamperedFeed : feed
  const assets = [
    { name: feedName, id: 847042464, bytes },
    { name: signatureName, id: 847042412, bytes: signature }
  ].map((asset) => ({
    ...asset,
    size: asset.bytes.length,
    url: `https://api.github.com/repos/${publisher}/releases/assets/${asset.id}`,
    browser_download_url: `https://github.com/${publisher}/releases/download/${tag}/${asset.name}`
  }))
  const release = {
    tag_name: tag, draft, prerelease, published_at: publishedAt,
    assets: assets.map(({ bytes: _bytes, ...asset }) => asset)
  }
  return async (input) => {
    const url = new URL(input instanceof Request ? input.url : input)
    if (url.hostname === 'api.github.com' && url.pathname === `/repos/${publisher}/releases`) return Response.json([release])
    const asset = assets.find(({ url: apiUrl, browser_download_url: download }) => url.href === apiUrl || url.href === download)
    if (asset) return new Response(asset.bytes, { headers: { 'content-length': String(asset.size), 'content-type': 'application/json' } })
    if (url.hostname === 'api.github.com' && url.pathname === '/repos/ggml-org/llama.cpp/releases') return Response.json([{ tag_name: 'b9900' }])
    return new Response(null, { status: 404 })
  }
}

const versionRoutes = [
  { path: '/admin/runtime-versions', method: 'POST' },
  { path: '/api/v1/runtime-versions', method: 'PUT' }
] as const

function jsonWrite(path: string, method: 'POST' | 'PUT', token: string, body: unknown): Request {
  return new Request(`https://router.test${path}`, {
    method, headers: { ...bearer(token), 'content-type': 'application/json' }, body: JSON.stringify(body)
  })
}

describe('Strata release bundle parity', () => {
  afterEach(() => { vi.restoreAllMocks() })

  async function warmReleaseCache(path: string, method: 'POST' | 'PUT', unavailable: (url: URL) => boolean, status = 503) {
    const fetchedAt = Date.UTC(2026, 11, 6)
    let now = fetchedAt
    vi.spyOn(Date, 'now').mockImplementation(() => now)
    const healthy = strataReleaseFetcher()
    const { router, store } = routerFixture({
      now: () => now,
      releasesFetcher: async (input, init) => {
        const url = new URL(input instanceof Request ? input.url : input)
        if (now !== fetchedAt && unavailable(url)) return new Response(null, { status })
        return healthy(input, init)
      }
    })
    const token = method === 'POST' ? 'admin-secret' : (await mintKey(router)).token
    const list = async () => {
      const response = await router(new Request(`https://router.test${path}`, { headers: bearer(token) }))
      expect(response.status).toBe(200)
      return await response.json()
    }
    const write = (body: unknown) => router(jsonWrite(path, method, token, body))
    const initial = await list()
    expect(initial).toMatchObject({
      llamacpp: { tags: ['b9900'], desired: 'b9912' },
      strata: { tags: [baseline, published], stale: false, fetchedAt, desired: baseline }
    })
    now += 11 * 60 * 1000
    return { list, write, store, fetchedAt }
  }

  it('REQ-ADM-033 reports remaining Strata list freshness on the Worker clock', async () => {
    const fetchedAt = Date.UTC(2026, 11, 6)
    const expiresAt = fetchedAt + 10 * 60 * 1000
    let now = fetchedAt
    vi.spyOn(Date, 'now').mockImplementation(() => now)
    const healthy = strataReleaseFetcher()
    const { router } = routerFixture({ now: () => now, releasesFetcher: async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : input)
      if (now >= expiresAt && url.pathname === `/repos/${publisher}/releases`) return new Response(null, { status: 503 })
      return healthy(input, init)
    } })
    const list = async () => {
      const response = await router(new Request('https://router.test/admin/runtime-versions', { headers: bearer('admin-secret') }))
      expect(response.status).toBe(200)
      return await response.json()
    }
    expect.soft(await list()).toMatchObject({ strata: { stale: false, freshForMs: 600_000 } })
    now = expiresAt - 1_000
    expect.soft(await list()).toMatchObject({ strata: { stale: false, freshForMs: 1_000 } })
    now = expiresAt
    expect(await list()).toMatchObject({ strata: { stale: true, freshForMs: 0 } })
  })

  it.each(versionRoutes)('REQ-ADM-033 REQ-API-010 lists only compatible published bundle tags and selects the signed alternative at $path', async ({ path, method }) => {
    const { router } = routerFixture({ releasesFetcher: strataReleaseFetcher() })
    const token = method === 'POST' ? 'admin-secret' : (await mintKey(router)).token
    const getVersions = () => router(new Request(`https://router.test${path}`, { headers: bearer(token) }))

    const listed = await getVersions()
    expect(listed.status).toBe(200)
    const initial = await listed.json() as { strata?: { tags: string[]; desired: string } }
    expect(initial.strata?.desired).toBe(baseline)
    expect(initial.strata?.tags.slice().sort()).toEqual([published, baseline])

    const selected = await router(jsonWrite(path, method, token, { strata: published }))
    expect(selected.status).toBe(200)
    expect(await selected.json()).toMatchObject({ ok: true, desired: { strata: published } })

    const otherRuntime = await router(jsonWrite(path, method, token, { llamacpp: 'b9900' }))
    expect(otherRuntime.status).toBe(200)
    expect(await otherRuntime.json()).toMatchObject({ ok: true, desired: { llamacpp: 'b9900', strata: published } })
    const current = await getVersions()
    expect(current.status).toBe(200)
    expect(await current.json()).toMatchObject({ llamacpp: { desired: 'b9900' }, strata: { desired: published } })
  })

  it.each(versionRoutes)('REQ-ADM-033 REQ-API-010 rejects a mixed selection at $path when the verified Strata cache expires and the release list is down', async ({ path, method }) => {
    const { list, write, store, fetchedAt } = await warmReleaseCache(path, method, (url) =>
      url.hostname === 'api.github.com' && url.pathname === `/repos/${publisher}/releases`)

    const rejected = await write({ llamacpp: 'b9900', strata: published })
    expect.soft(rejected.status).toBe(400)
    expect.soft(await rejected.json()).toMatchObject({ error: 'unknown_strata_version', version: published })
    expect.soft(await list()).toMatchObject({
      llamacpp: { desired: 'b9912' },
      strata: { tags: [baseline, published], desired: baseline, stale: true, fetchedAt }
    })
    expect((await store.listAudit(20)).filter(({ type }) => type === 'runtime_versions_selected')).toEqual([])
  })

  it.each(versionRoutes)('REQ-ADM-033 REQ-API-010 rejects a Strata cache that expires during mixed validation at $path', async ({ path, method }) => {
    const fetchedAt = Date.UTC(2026, 11, 6)
    let now = fetchedAt
    let writing = false
    vi.spyOn(Date, 'now').mockImplementation(() => now)
    const healthy = strataReleaseFetcher()
    const { router, store } = routerFixture({
      now: () => now,
      releasesFetcher: async (input, init) => {
        const url = new URL(input instanceof Request ? input.url : input)
        if (url.pathname === '/repos/ggml-org/llama.cpp/releases') {
          if (!writing) return new Response(null, { status: 503 })
          now += 2_000
        }
        if (writing && url.pathname === `/repos/${publisher}/releases`) return new Response(null, { status: 503 })
        return healthy(input, init)
      }
    })
    const token = method === 'POST' ? 'admin-secret' : (await mintKey(router)).token
    const list = async () => {
      const response = await router(new Request(`https://router.test${path}`, { headers: bearer(token) }))
      expect(response.status).toBe(200)
      return await response.json()
    }
    expect(await list()).toMatchObject({ strata: { tags: [baseline, published], stale: false, fetchedAt } })
    now += 10 * 60 * 1000 - 1_000
    writing = true
    const rejected = await router(jsonWrite(path, method, token, { llamacpp: 'b9900', strata: published }))
    expect.soft(rejected.status).toBe(400)
    expect.soft(await rejected.json()).toMatchObject({ error: 'unknown_strata_version', version: published })
    expect.soft(await list()).toMatchObject({ llamacpp: { desired: 'b9912' }, strata: { desired: baseline, stale: true, fetchedAt } })
    expect((await store.listAudit(20)).filter(({ type }) => type === 'runtime_versions_selected')).toEqual([])
  })

  it('REQ-ADM-033 removes a previously verified alternate when the refreshed feed is definitively missing', async () => {
    const { list, write, store } = await warmReleaseCache('/admin/runtime-versions', 'POST', (url) =>
      url.href === `https://github.com/${publisher}/releases/download/${published}/${feedName}`, 404)

    expect(await list()).toMatchObject({ strata: { tags: [baseline], desired: baseline, stale: false } })
    const rejected = await write({ strata: published })
    expect(rejected.status).toBe(400)
    expect(await rejected.json()).toMatchObject({ error: 'unknown_strata_version', version: published })
    expect((await store.listAudit(20)).filter(({ type }) => type === 'runtime_versions_selected')).toEqual([])
  })

  it.each([feedName, signatureName])('REQ-ADM-033 preserves the verified list as stale, without selection authority, when %s is temporarily unavailable', async (asset) => {
    const { list, write, store, fetchedAt } = await warmReleaseCache('/admin/runtime-versions', 'POST', (url) =>
      url.href === `https://github.com/${publisher}/releases/download/${published}/${asset}`)

    const stale = { tags: [baseline, published], desired: baseline, stale: true, fetchedAt }
    expect.soft(await list()).toMatchObject({ strata: stale })
    const rejected = await write({ strata: published })
    expect.soft(rejected.status).toBe(400)
    expect.soft(await rejected.json()).toMatchObject({ error: 'unknown_strata_version', version: published })
    expect.soft(await list()).toMatchObject({ strata: stale })
    expect((await store.listAudit(20)).filter(({ type }) => type === 'runtime_versions_selected')).toEqual([])
  })

  it.each([
    { reason: 'signed metadata belongs to a different tag', tag: mismatched },
    { reason: 'signed bytes have been tampered with', tampered: true },
    { reason: 'release is a draft', draft: true },
    { reason: 'release is a prerelease', prerelease: true },
    { reason: 'release is unpublished', publishedAt: null }
  ])('REQ-ADM-033 rejects an advertised Strata candidate when $reason', async ({ reason: _reason, ...candidate }) => {
    const { router } = routerFixture({ releasesFetcher: strataReleaseFetcher(candidate) })
    const path = '/admin/runtime-versions'
    const token = 'admin-secret'
    const listed = await router(new Request(`https://router.test${path}`, { headers: bearer(token) }))
    expect(listed.status).toBe(200)
    expect.soft(await listed.json()).toMatchObject({ strata: { tags: [baseline], desired: baseline } })

    const invalid = await router(jsonWrite(path, 'POST', token, { llamacpp: 'b9900', strata: candidate.tag ?? published }))
    expect.soft(invalid.status).toBe(400)
    const current = await router(new Request(`https://router.test${path}`, { headers: bearer(token) }))
    expect(current.status).toBe(200)
    expect(await current.json()).toMatchObject({ llamacpp: { desired: 'b9912' }, strata: { desired: baseline } })
  })

  it('REQ-ADM-033 caps publisher feed downloads and ignores advertised asset URLs', async () => {
    const downloads: string[] = []
    const unrelated = 'https://unrelated.example/asset'
    const assets = [feedName, signatureName].map((name) => ({ name, browser_download_url: unrelated }))
    const tags = Array.from({ length: 10 }, (_, index) => `v0.2.${40 - index}`)
    const releasesFetcher: typeof fetch = async (input) => {
      const url = new URL(input instanceof Request ? input.url : input)
      if (url.pathname === `/repos/${publisher}/releases`) return Response.json(tags.map((tag_name) => ({
        tag_name, draft: false, prerelease: false, published_at: '2026-12-05T09:01:02Z', assets
      })))
      if (url.hostname !== 'api.github.com') downloads.push(url.href)
      return new Response(null, { status: 404 })
    }
    const { router } = routerFixture({ releasesFetcher })
    const response = await router(new Request('https://router.test/admin/runtime-versions', { headers: bearer('admin-secret') }))
    expect(response.status).toBe(200)
    expect(await response.json()).toMatchObject({ strata: { tags: [baseline], desired: baseline } })
    // Five candidates max; each may request a feed and detached signature.
    expect(downloads.length).toBeGreaterThan(0)
    expect(downloads.length).toBeLessThanOrEqual(10)
    expect(downloads.every((url) => url.startsWith(`https://github.com/${publisher}/releases/download/`))).toBe(true)
  })

  it('REQ-NODE-013 distributes the selected signed Strata tag on claim and heartbeat', async () => {
    const { router } = routerFixture({ releasesFetcher: strataReleaseFetcher() })
    const selected = await router(jsonWrite('/admin/runtime-versions', 'POST', 'admin-secret', { strata: published }))
    expect(selected.status).toBe(200)

    const setup = await router(new Request('https://router.test/admin/setup-tokens', { method: 'POST', headers: bearer('admin-secret') }))
    expect(setup.status).toBe(201)
    const { setupToken } = await setup.json() as { setupToken: string }
    const claim = await router(jsonWrite('/node/claim', 'POST', setupToken, {
      displayName: 'Strata node', meshIp: '100.64.1.10', inferencePort: 8080, publicModels: [], activeProfileIds: [], capacity: 1
    }))
    expect(claim.status).toBe(201)
    const claimed = await claim.json() as { nodeId: string; nodeToken: string; desiredRuntimeVersions?: Record<string, string> }
    expect.soft(claimed.desiredRuntimeVersions?.strata).toBe(published)

    const heartbeat = await router(new Request('https://router.test/node/heartbeat', {
      method: 'POST', headers: { ...bearer(claimed.nodeToken), 'content-type': 'application/json' },
      body: heartbeatBody({ nodeId: claimed.nodeId, runtime: 'strata', activeProfileIds: [] })
    }))
    expect(heartbeat.status).toBe(200)
    expect(await heartbeat.json()).toMatchObject({ desiredRuntimeVersions: { strata: published } })
  })
})
