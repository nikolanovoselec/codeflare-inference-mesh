import { describe, expect, it } from 'vitest'
import { buildCustomProfile } from './profiles'
import { bearer, mintKey, routerFixture } from './router-test-support'
import { nodeFixture } from './test-helpers'

async function fixture(promptTokens = 262144, complete = true, busy = false, overlap = true) {
  const model = 'qwen4-35b-a3b-compact'
  const forwarded: { prompt: string; maxTokens: number }[] = []
  const encoder = new TextEncoder()
  const sse = (v: unknown) => encoder.encode(`data: ${JSON.stringify(v)}\n\n`)
  const text = sse({ choices: [{ delta: { content: 'abc' } }] })
  const mesh = {
    fetch: async (_url: string, init: RequestInit) => {
      const body = JSON.parse(String(init.body))
      forwarded.push({ prompt: body.messages[0].content, maxTokens: body.max_tokens })
      const offset = overlap ? 0 : (forwarded.length - 1) * 40
      return new Response(new ReadableStream<Uint8Array>({
        start(controller) {
          if (offset === 0) controller.enqueue(text)
          else setTimeout(() => controller.enqueue(text), offset)
          setTimeout(() => {
            controller.enqueue(text)
            if (complete) {
              controller.enqueue(sse({ choices: [{ finish_reason: 'length' }], usage: { prompt_tokens: promptTokens, completion_tokens: 512, prompt_tokens_details: { cached_tokens: 0 } } }))
              controller.enqueue(encoder.encode('data: [DONE]\n\n'))
            }
            controller.close()
          }, offset + (overlap ? 45 : 10))
        }
      }))
    }
  } as unknown as Fetcher
  const { router, store } = routerFixture({ mesh })
  const profile = { ...buildCustomProfile({ modelRef: 'qwen4-35b-a3b:Compact', split: false, runtime: 'strata', strata: { modelRef: 'qwen4-35b-a3b:Compact', contextWindow: 280576, bindPort: 4600, parallel: 4, kv: 'int8' }, existing: [] }), active: true, rolloutPercent: 100, version: 22 }
  expect(await store.setProfile(profile)).toBe(true)
  await store.upsertNode(nodeFixture({ runtime: 'strata', runtimeModel: profile.upstreamModel, publicModels: profile.publicAliases, activeProfileIds: [profile.id], metrics: { runtimeKind: 'strata', runtimeState: 'ready', activeRequests: busy ? 1 : 0, apiReady: true, loadedProfileId: profile.id, loadedProfileVersion: 22, platform: 'linux', cudaAvailable: true, readyModels: [profile.upstreamModel], strataContextWindow: 280576 } }))
  const key = await mintKey(router)
  const test = (longContext: unknown, token = key.token, path = '/api/v1/speed-test') => router(new Request(`https://router.test${path}`, { method: 'POST', headers: { ...bearer(token), 'content-type': 'application/json' }, body: JSON.stringify({ model, longContext }) }))
  return { forwarded, test, store }
}

const options = { promptChars: 1_760_000, streams: 4 }

describe('long-context speed test', () => {
  it('REQ-API-009 rejects unsafe long-context submissions before inference', async () => {
    const { test, forwarded } = await fixture(262144, true, true)
    expect((await test(options, 'provider-secret')).status).toBe(401)
    for (const invalid of [null, { ...options, streams: 32 }, { ...options, promptChars: 9_000_000 }, { ...options, prompt: 'custom payload' }]) {
      expect((await test(invalid)).status).toBe(400)
    }
    expect((await test(options)).status).toBe(409)
    expect(forwarded).toEqual([])
  })

  it('REQ-API-009 qualifies only observed four-stream long-context overlap', async () => {
    const { test, forwarded, store } = await fixture()
    const res = await test(options)
    expect(res.status).toBe(200)
    const result = await res.json() as { results: unknown[]; overlapMs: number }
    expect(result).toMatchObject({ qualified: true, nodeId: 'node-a', profileVersion: 22, promptChars: options.promptChars })
    expect(result.results).toHaveLength(4)
    for (const stream of result.results) expect(stream).toMatchObject({ status: 200, complete: true, tokens: { prompt: 262144, completion: 512, promptEstimated: false }, cacheTokens: 0 })
    expect(result.overlapMs).toBeGreaterThan(0)
    expect(forwarded.map(x => x.prompt.length)).toEqual(Array(4).fill(options.promptChars))
    expect(new Set(forwarded.map(x => x.prompt.slice(0, 100))).size).toBe(4)
    expect(await store.getConfig('last_speed_tests')).toBeUndefined()
  })

  it('REQ-API-009 returns calibration without qualifying a single stream', async () => {
    const { test, forwarded } = await fixture()
    const res = await test({ promptChars: 8192, streams: 1 })
    expect(await res.json()).toMatchObject({ qualified: false, streams: 1, results: [{ complete: true, tokens: { prompt: 262144 } }] })
    expect(forwarded.map(x => [x.prompt.length, x.maxTokens])).toEqual([[8192, 512]])
  })

  it('REQ-API-009 does not qualify incomplete, under-target or non-overlapping streams', async () => {
    for (const [tokens, complete, overlap] of [[262144, false, true], [262100, true, true], [262144, true, false]] as const) {
      const { test, store } = await fixture(tokens, complete, false, overlap)
      const res = await test(options, 'admin-secret', '/admin/playground/speed-test')
      expect(res.status).toBe(200)
      expect(await res.json()).toMatchObject({ qualified: false })
      expect(await store.getConfig('last_speed_tests')).toBeUndefined()
    }
  })
})
