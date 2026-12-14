import { describe, expect, it, vi } from 'vitest'
import { buildCustomProfile } from './profiles'
import { bearer, mintKey, routerFixture } from './router-test-support'
import { nodeFixture } from './test-helpers'

type Evidence = { waitForAbort?: boolean; strataTiming?: unknown; reasoningOnly?: boolean; contentOverflow?: 'content' | 'mixed' | 'empty-content' | 'carried-reasoning'; finalizationDelayMs?: number; timingFrames?: readonly Record<string, number>[]; singleContent?: boolean; promptRate?: number; legacyAdmission?: boolean; generationRate?: number;  earlyDone?: boolean; earlierCache?: number; quiet?: boolean; crossing?: boolean;  noDone?: boolean; noUsage?: boolean; completion?: number; cache?: unknown; timingCache?: unknown; oversized?: boolean; disconnect?: boolean; denied?: boolean }

async function fixture(promptTokens = 262144, complete = true, busy = false, overlap = true, evidence: Evidence = {}) {
  const model = 'qwen4-35b-a3b-compact'
  const admissions: { method: string | undefined; id: string | null }[] = []
  const forwarded: { prompt: string; maxTokens: number }[] = []
  const encoder = new TextEncoder()
  const sse = (v: unknown) => encoder.encode(`data: ${JSON.stringify(v)}\n\n`)
  const upstreamAborted = new Set<number>()
  let expectedDispatches = 0
  let allDispatched = Promise.resolve()
  let dispatchReady: (() => void) | undefined
  const text = sse({ choices: [{ delta: evidence.reasoningOnly ? { reasoning_content: 'abc' } : { content: 'abc' } }] })
  const mesh = {
    fetch: async (_url: string, init: RequestInit) => {
      if (new URL(_url).pathname === '/internal/long-context') {
        if (evidence.denied) return new Response(null, { status: 404 })
        const headers = new Headers(init.headers)
        const id = headers.get('x-inference-mesh-batch')
        admissions.push({ method: init.method, id })
        if (init.method === 'GET') return new Response(null, { status: 204 })
        if (init.method === 'DELETE' && evidence.strataTiming !== undefined) return Response.json(evidence.strataTiming)
        if (init.method === 'PUT' && (headers.get('x-inference-mesh-batch-profile') !== profile.id || headers.get('x-inference-mesh-batch-version') !== String(profile.version))) {
          return new Response(null, { status: 409 })
        }
        if (init.method === 'PUT') {
          expectedDispatches = forwarded.length + Number(headers.get('x-inference-mesh-batch-streams'))
          allDispatched = new Promise<void>(resolve => { dispatchReady = resolve })
        }
        return new Response(null, { status: 204, ...(!evidence.legacyAdmission && id ? { headers: { 'x-inference-mesh-batch-verified': id, ...(evidence.strataTiming === undefined ? {} : { 'x-inference-mesh-batch-timing': '1' }) } } : {}) })
      }
      const body = JSON.parse(String(init.body))
      forwarded.push({ prompt: body.messages[0].content, maxTokens: body.max_tokens })
      if (forwarded.length === expectedDispatches) dispatchReady?.()
      if (evidence.waitForAbort) {
        const stream = forwarded.length
        return new Response(new ReadableStream<Uint8Array>({ start(controller) {
          const abort = () => { upstreamAborted.add(stream); controller.error(init.signal?.reason) }
          if (init.signal?.aborted) abort()
          else init.signal?.addEventListener('abort', abort, { once: true })
        } }))
      }
      const firstStream = forwarded.length === 1
      const offset = overlap ? 0 : (forwarded.length - 1) * 40
      const timers: ReturnType<typeof setTimeout>[] = []
      let cancelled = false
      return new Response(new ReadableStream<Uint8Array>({
        cancel() { cancelled = true; timers.forEach(clearTimeout) },
        start(controller) {
          if (evidence.contentOverflow) {
            const carriedReasoning = evidence.contentOverflow === 'carried-reasoning'
            const firstDelta = { content: 'x'.repeat(evidence.contentOverflow === 'mixed' || carriedReasoning ? 32_767 : 32_768), ...(carriedReasoning ? { reasoning_content: 'z' } : {}) }
            controller.enqueue(sse({ choices: [{ delta: firstDelta }], usage: { prompt_tokens: 262144, completion_tokens: 12 }, timings: { cache_n: 0, prompt_per_second: 123, predicted_per_second: 42 } }))
            timers.push(setTimeout(() => {
              const delta = { content: evidence.contentOverflow === 'empty-content' ? '' : 'y', ...(!carriedReasoning && evidence.contentOverflow !== 'content' ? { reasoning_content: 'z' } : {}) }
              controller.enqueue(sse({ choices: [{ delta, finish_reason: 'length' }], usage: { prompt_tokens: 100, completion_tokens: 20 }, timings: { cache_n: 9, prompt_per_second: 500, predicted_per_second: 600 } }))
              controller.enqueue(encoder.encode('data: [DONE]\n\n'))
              controller.close()
            }, 45))
            return
          }
          if (evidence.earlyDone) controller.enqueue(encoder.encode('data: [DONE]\n\n'))
          if (evidence.earlierCache !== undefined) controller.enqueue(sse({ timings: { cache_n: evidence.earlierCache } }))
          if (offset === 0 && !evidence.quiet && !(firstStream && evidence.crossing)) controller.enqueue(text)
          else if (offset > 0) timers.push(setTimeout(() => controller.enqueue(text), offset))
          // Delay synthetic completion until all requests have reached the fixture;
          // prompt construction time must not decide the overlap assertion.
          void allDispatched.then(() => {
            if (cancelled) return
            timers.push(setTimeout(() => {
              if (firstStream && evidence.disconnect) { controller.error(new Error('upstream disconnected')); return }
              if (firstStream && evidence.oversized) { controller.enqueue(encoder.encode('x'.repeat(1_100_000))); controller.close(); return }
              if (firstStream && evidence.crossing) { controller.enqueue(encoder.encode(new TextDecoder().decode(text) + 'x'.repeat(1_100_000))); controller.close(); return }
              if (!evidence.quiet && !evidence.singleContent) controller.enqueue(text)
              const finalize = () => {
                if (complete) {
                  for (const timings of evidence.timingFrames ?? []) controller.enqueue(sse({ timings }))
                  controller.enqueue(sse({ choices: [{ finish_reason: 'length' }],
                    ...(!evidence.noUsage ? { usage: { prompt_tokens: promptTokens, completion_tokens: evidence.completion ?? 512, prompt_tokens_details: evidence.cache === 'missing' ? {} : { cached_tokens: evidence.cache === undefined ? 0 : evidence.cache } } } : {}),
                    ...((evidence.timingCache !== undefined || evidence.generationRate !== undefined || evidence.promptRate !== undefined) ? { timings: { cache_n: evidence.timingCache, predicted_per_second: evidence.generationRate, prompt_per_second: evidence.promptRate } } : {}) }))
                  if (!evidence.noDone) controller.enqueue(encoder.encode('data: [DONE]\n\n'))
                }
                controller.close()
              }
              if (evidence.finalizationDelayMs) timers.push(setTimeout(finalize, evidence.finalizationDelayMs))
              else finalize()
            }, offset + (overlap ? 45 : 10)))
          })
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
  return { forwarded, admissions, test, store, upstreamAborted, dispatched: () => allDispatched }
}

const options = { promptChars: 1_760_000, streams: 4 }

describe('long-context speed test', () => {
  it('REQ-API-009 cancelling the admitted response aborts all streams and releases its reservation', async () => {
    const { test, dispatched, upstreamAborted, admissions } = await fixture(262144, true, false, true, { waitForAbort: true })
    const response = await test(options)
    expect(response.status).toBe(200)
    const reader = response.body!.getReader()
    expect((await reader.read()).done).toBe(false)
    await dispatched()
    await reader.cancel()
    expect([...upstreamAborted].sort()).toEqual([1, 2, 3, 4])
    expect(admissions).toEqual([
      { method: 'PUT', id: expect.any(String) },
      { method: 'DELETE', id: admissions[0]?.id }
    ])
  })

  it('REQ-API-009 rejects unsafe long-context submissions before inference', async () => {
    const { test, forwarded } = await fixture(262144, true, true)
    expect((await test(options, 'provider-secret')).status).toBe(401)
    for (const invalid of [null, { ...options, streams: 32 }, { ...options, promptChars: 9_000_000 }, { ...options, prompt: 'custom payload' }]) {
      expect((await test(invalid)).status).toBe(400)
    }
    expect((await test(options)).status).toBe(409)
    expect(forwarded).toEqual([])
  })

  it('REQ-API-009 reports optional Strata phases without attributing them to Mesh streams', async () => {
    const requests = [{ order: 1, slot: 0, queuedMs: 12, readingMs: 24, firstTokenMs: 90 }, { order: 2, queuedMs: 13, firstTokenMs: 95 }]
    const { test } = await fixture(262144, true, false, true, { strataTiming: {
      requests: [{ ...requests[0], nativeId: 'private' }, { ...requests[1], slot: 8, readingMs: 'invalid', requestId: 'not-a-mesh-stream' }]
    } })
    const result = await (await test(options)).json() as { results: unknown[]; strataTiming?: unknown }
    expect(result.strataTiming).toEqual({ requests })
    expect(result.results).toHaveLength(4)
    for (const row of result.results) {
      expect(row).toMatchObject({ complete: true, requestId: expect.any(String) })
      for (const field of ['strataTiming', 'slot', 'order', 'queuedMs', 'readingMs', 'firstTokenMs', 'nativeId']) {
        expect(row).not.toHaveProperty(field)
      }
    }

    const calibration = { promptChars: 8192, streams: 1 }
    for (const strataTiming of [undefined, { requests: [{ order: 1, slot: 8, queuedMs: -1 }] }]) {
      const testCase = await fixture(262144, true, false, true, { strataTiming })
      const rejected = await (await testCase.test(calibration)).json()
      expect(rejected).toMatchObject({ qualified: false, results: [{ complete: true }] })
      expect(rejected).not.toHaveProperty('strataTiming')
    }
  })

  it('REQ-API-009 qualifies only observed four-stream long-context overlap', async () => {
    const { test, forwarded, store } = await fixture()
    const prior = { ['compact']: { requestId: 'prior-speed-test', generationTokensPerSecond: 100 } }
    await store.putConfig('last_speed_tests', prior)
    const res = await test(options)
    expect(res.status).toBe(200)
    const result = await res.json() as { results: unknown[]; overlapMs: number }
    expect(result).toMatchObject({ qualified: true, nodeId: 'node-a', profileVersion: 22, promptChars: options.promptChars })
    expect(result.results).toHaveLength(4)
    for (const stream of result.results) expect(stream).toMatchObject({ status: 200, complete: true, tokens: { prompt: 262144, completion: 512, promptEstimated: false }, cacheTokens: 0 })
    expect(result.overlapMs).toBeGreaterThan(0)
    expect(forwarded.map(x => x.prompt.length)).toEqual(Array(4).fill(options.promptChars))
    expect(new Set(forwarded.map(x => x.prompt.slice(0, 100))).size).toBe(4)
    expect(await store.getConfig('last_speed_tests')).toEqual(prior)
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

  it('REQ-API-009 fails closed when live admission is unavailable', async () => {
    const { test, forwarded } = await fixture(262144, true, false, true, { denied: true })
    const res = await test(options)
    expect(res.status).toBe(503)
    expect(await res.json()).toMatchObject({ error: 'long_context_admission_unavailable' })
    expect(forwarded).toEqual([])
  })

  it('REQ-API-009 requires independent terminal, token and cache evidence', async () => {
    for (const [evidence, expected] of [
      [{ noDone: true }, { complete: false }],
      [{ earlyDone: true }, { complete: false }],
      [{ earlierCache: 1, timingCache: 0 }, { complete: true }],
      [{ noUsage: true, timingCache: 0 }, { complete: true, cacheTokens: 0, tokens: { promptEstimated: true, completionEstimated: true } }],
      [{ completion: 0 }, { complete: true, tokens: { completion: 0, completionEstimated: false } }],
      [{ cache: 2 }, { complete: true, cacheTokens: 2 }],
      [{ cache: 'missing' }, { complete: true }],
      [{ cache: 2, timingCache: 0 }, { complete: true }],
      [{ cache: null, timingCache: 0 }, { complete: true }]
    ] as const) {
      const { test } = await fixture(262144, true, false, true, evidence)
      const body = await (await test(options)).json() as { results: unknown[] }
      expect(body).toMatchObject({ qualified: false })
      for (const row of body.results) {
        expect(row).toMatchObject(expected)
        if ('earlierCache' in evidence || ('cache' in evidence && (evidence.cache !== 2 || 'timingCache' in evidence))) expect(row).not.toHaveProperty('cacheTokens')
      }
    }
  })

  it('REQ-API-009 bounds oversized streams and retains failure timing', async () => {
    for (const evidence of [{ oversized: true }, { disconnect: true }, { crossing: true }]) {
      const { test } = await fixture(262144, true, false, true, evidence)
      const body = await (await test(options)).json() as { results: unknown[] }
      expect(body).toMatchObject({ qualified: false })
      expect(body.results[0]).toMatchObject({ complete: false, elapsedMs: expect.any(Number), firstContentMs: expect.any(Number), lastContentMs: expect.any(Number), ...(evidence.oversized || evidence.crossing ? { limitExceeded: true } : {}) })
      for (const row of body.results.slice(1)) expect(row).toMatchObject({ complete: true })
    }
  })

  it('REQ-API-009 preserves accepted measurements when the next frame exceeds the content limit', async () => {
    for (const contentOverflow of ['content', 'mixed', 'empty-content', 'carried-reasoning'] as const) {
      const { test } = await fixture(262144, true, false, true, { contentOverflow })
      const response = await test({ promptChars: 8192, streams: 1 })
      const { results: [row], qualified } = await response.json() as { results: [{ firstContentMs: number }]; qualified: boolean }
      expect(response.status).toBe(200)
      expect(qualified).toBe(false)
      expect(row).toMatchObject({
        complete: false, limitExceeded: true, cacheTokens: 0,
        tokens: { prompt: 262144, completion: 12, promptEstimated: false, completionEstimated: false },
        throughput: { promptTokensPerSecond: 123, generationTokensPerSecond: 42 },
        lastContentMs: row.firstContentMs
      })
      expect(row.firstContentMs).toEqual(expect.any(Number))
      expect(row).not.toHaveProperty('finishReason')
    }
  })

  it('REQ-API-009 omits content timings without observed content', async () => {
    const { test } = await fixture(262144, true, false, true, { quiet: true })
    const body = await (await test({ promptChars: 8192, streams: 1 })).json() as { results: unknown[] }
    expect(body.results[0]).toMatchObject({ elapsedMs: expect.any(Number), tokens: { prompt: 262144 } })
    expect(body.results[0]).not.toHaveProperty('timingsMs')
    expect(body.results[0]).not.toHaveProperty('throughput')
  })

  it('REQ-API-009 releases an unverified legacy reservation without sending inference', async () => {
    const { test, forwarded, admissions } = await fixture(262144, true, false, true, { legacyAdmission: true })
    const res = await test(options)
    expect(res.status).toBe(503)
    expect(await res.json()).toMatchObject({ error: 'long_context_admission_unavailable' })
    expect(forwarded).toEqual([])
    expect(admissions).toEqual([{ method: 'PUT', id: expect.any(String) }, { method: 'DELETE', id: admissions[0]?.id }])
  })

  it('REQ-API-009 reports upstream generation throughput without a router text span', async () => {
    const clock = vi.spyOn(Date, 'now').mockReturnValue(1_700_000_000_000)
    try {
      for (const { evidence, rate } of [
        { evidence: {}, rate: undefined },
        { evidence: { generationRate: 42 }, rate: 42 },
        { evidence: { timingFrames: [{ predicted_ms: 200 }] }, rate: 120 }
      ]) {
        const { test } = await fixture(262144, true, false, true, { ...evidence, completion: 24 })
        const body = await (await test({ promptChars: 8192, streams: 1 })).json() as { results: unknown[] }
        expect(body.results[0]).toMatchObject({ complete: true, elapsedMs: 0, firstContentMs: 0, lastContentMs: 0, tokens: { completion: 24, completionEstimated: false } })
        expect(body.results[0]).not.toHaveProperty('timingsMs.generation')
        if (rate === undefined) expect(body.results[0]).not.toHaveProperty('throughput.generationTokensPerSecond')
        else expect(body.results[0]).toHaveProperty('throughput.generationTokensPerSecond', rate)
      }
    } finally {
      clock.mockRestore()
    }
  })

  it('REQ-API-009 measures content and reasoning spans without delayed termination', async () => {
    for (const evidence of [{ singleContent: true }, {}, { reasoningOnly: true }]) {
      const completion = evidence.reasoningOnly ? 24 : 512
      const { test } = await fixture(262144, true, false, true, { ...evidence, completion, finalizationDelayMs: 40 })
      const { results: [row] } = await (await test({ promptChars: 8192, streams: 1 })).json() as {
        results: [{ complete: boolean; elapsedMs: number; firstContentMs: number; lastContentMs: number }]
      }
      expect(row.complete).toBe(true)
      expect(row.elapsedMs - row.lastContentMs).toBeGreaterThanOrEqual(20)
      const span = row.lastContentMs - row.firstContentMs
      expect(row).toMatchObject({ tokens: { completion, completionEstimated: false } })
      if (evidence.singleContent) {
        expect(span).toBe(0)
        expect(row).not.toHaveProperty('timingsMs.generation')
        expect(row).not.toHaveProperty('throughput.generationTokensPerSecond')
      } else {
        expect(span).toBeGreaterThan(0)
        expect(row).toHaveProperty('timingsMs.generation', span)
        expect(row).toHaveProperty('throughput.generationTokensPerSecond', Math.round(completion * 10000 / span) / 10)
      }
    }
  })

  it('REQ-API-009 keeps upstream rates with missing token counts', async () => {
    for (const evidence of [{ promptRate: 123 }, { generationRate: 42 }]) {
      const { test } = await fixture(262144, true, false, true, { ...evidence, noUsage: true })
      const { results: [row], qualified } = await (await test({ promptChars: 8192, streams: 1 })).json() as { results: [unknown]; qualified: boolean }
      expect(qualified).toBe(false)
      expect(row).toMatchObject({ tokens: { promptEstimated: true, completionEstimated: true } })
      expect(row).toHaveProperty('throughput', 'promptRate' in evidence ? { promptTokensPerSecond: 123 } : { generationTokensPerSecond: 42 })
    }
  })

  it('REQ-API-009 retains valid rates from separate timing frames', async () => {
    const { test } = await fixture(262144, true, false, true, {
      noUsage: true, timingFrames: [{ prompt_per_second: 123 }, { predicted_per_second: 42 }, { prompt_per_second: 0, predicted_per_second: -1 }]
    })
    const { results: [row] } = await (await test({ promptChars: 8192, streams: 1 })).json() as { results: [unknown] }
    expect(row).toMatchObject({ tokens: { promptEstimated: true, completionEstimated: true }, throughput: { promptTokensPerSecond: 123, generationTokensPerSecond: 42 } })
  })

  it('REQ-API-009 omits non-finite derived rates from the response', async () => {
    const { test } = await fixture(262144, true, false, true, { timingFrames: [{ predicted_ms: 1e-310 }] })
    const { results: [row] } = await (await test({ promptChars: 8192, streams: 1 })).json() as { results: [unknown] }
    expect(row).toMatchObject({ complete: true, tokens: { completion: 512, completionEstimated: false } })
    expect(row).not.toHaveProperty('throughput.generationTokensPerSecond')
  })

})
