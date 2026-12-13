import { cleanString, json } from './http'
import { forwardInference, type InferenceDeps } from './inference'
import { eligibleDirectNodes } from './scheduler'
import { measureSpeedStream, speedTestPromptOfLength, type SpeedStreamObservation } from './speed-test'

const TARGET_PROMPT_TOKENS = 262_144
const MAX_OUTPUT_TOKENS = 512
const DEADLINE_MS = 15 * 60_000
const MAX_OUTPUT_CHARS = 32_768

function optionsOf(raw: unknown) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return
  const { promptChars, streams, ...other } = raw as Record<string, unknown>
  if (Object.keys(other).length || typeof promptChars !== 'number' || !Number.isInteger(promptChars) ||
    promptChars < 8192 || promptChars > 1_850_000 || (streams !== 1 && streams !== 4)) return
  return { promptChars, streams }
}

/** REQ-API-009: an explicit synthetic load, isolated from ordinary Speed Test history. */
export async function runLongContextTest(deps: InferenceDeps, request: Request, requestId: string, now: number, rawModel: unknown, rawOptions: unknown): Promise<Response> {
  const model = cleanString(rawModel)
  const options = optionsOf(rawOptions)
  if (!model || !options) return json({ error: 'invalid_long_context_test', requestId }, 400, requestId)
  const { promptChars, streams } = options
  const profile = await deps.store.getProfileByPublicModel(model)
  if (!profile) return json({ error: 'no-profile', requestId }, 404, requestId)
  const s = profile.strata
  if (profile.runtime !== 'strata' || !s || s.parallel !== 4 || s.kv !== 'int8' || profile.contextWindow < TARGET_PROMPT_TOKENS + MAX_OUTPUT_TOKENS + 1) {
    return json({ error: 'long_context_profile_ineligible', requestId }, 409, requestId)
  }
  const nodes = eligibleDirectNodes(await deps.store.listNodes(now), profile, model, now, deps.env)
  const node = nodes[0]
  if (nodes.length !== 1 || !node || node.inFlight !== 0 || node.metrics?.activeRequests !== 0) {
    return json({ error: 'long_context_requires_one_idle_node', requestId }, 409, requestId)
  }
  const batch = new AbortController()
  const startedAt = Date.now()
  const encoder = new TextEncoder()
  let keepalive: ReturnType<typeof setInterval>
  let deadline: ReturnType<typeof setTimeout>
  const stop = () => {
    clearInterval(keepalive)
    clearTimeout(deadline)
    batch.abort()
    request.signal.removeEventListener('abort', stop)
  }

  const run = async (slot: number) => {
    const streamId = `${requestId}-${slot + 1}`
    const start = Date.now()
    const observation: SpeedStreamObservation = {}
    try {
      const upstream = await forwardInference(deps, { body: {
        model, stream: true, stream_options: { include_usage: true }, max_tokens: MAX_OUTPUT_TOKENS,
        messages: [{ role: 'user', content: speedTestPromptOfLength(promptChars, streamId) }]
      }, requestHeaders: request.headers, requestId: streamId, signal: batch.signal }, node, profile)
      if (!upstream.ok || !upstream.body) {
        void upstream.body?.cancel().catch(() => undefined)
        return { requestId: streamId, status: upstream.status, complete: false, timedOut: batch.signal.aborted }
      }
      const measured = await measureSpeedStream(upstream.body, start, 0, DEADLINE_MS - (start - startedAt), MAX_OUTPUT_CHARS, observation)
      const offset = (at?: number) => at === undefined ? undefined : at - startedAt
      const cache = measured.upstreamTimings?.cache_n ?? (measured.usage?.prompt_tokens_details as { cached_tokens?: unknown } | undefined)?.cached_tokens
      const timedOut = measured.timedOut || batch.signal.aborted
      return {
        requestId: streamId, status: upstream.status, timedOut,
        complete: !timedOut && !observation.capped && observation.done === true && (observation.finishReason === 'stop' || observation.finishReason === 'length'),
        ...(observation.finishReason ? { finishReason: observation.finishReason } : {}),
        firstContentMs: offset(observation.firstContentAt), lastContentMs: offset(observation.lastContentAt),
        timingsMs: measured.timingsMs, tokens: measured.tokens, throughput: measured.throughput,
        ...(typeof cache === 'number' && Number.isSafeInteger(cache) && cache >= 0 ? { cacheTokens: cache } : {})
      }
    } catch {
      return { requestId: streamId, status: 502, complete: false, timedOut: batch.signal.aborted }
    }
  }

  // Flush JSON whitespace while the model ingests the prompts. The result remains one JSON
  // document for existing console and automation clients; a disconnected reader cancels the batch.
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(encoder.encode('\n'))
      keepalive = setInterval(() => {
        if ((controller.desiredSize ?? 0) > 0) controller.enqueue(encoder.encode('\n'))
      }, 10_000)
      deadline = setTimeout(() => batch.abort(), DEADLINE_MS)
      request.signal.addEventListener('abort', stop, { once: true })
      if (request.signal.aborted) stop()
      void Promise.all(Array.from({ length: streams }, (_, slot) => run(slot))).then(results => {
        const first = results.flatMap(row => row.firstContentMs === undefined ? [] : [row.firstContentMs])
        const last = results.flatMap(row => row.lastContentMs === undefined ? [] : [row.lastContentMs])
        const visible = first.length === streams && last.length === streams
        const overlapMs = visible ? Math.max(0, Math.min(...last) - Math.max(...first)) : 0
        const observed = results.every(row => row.complete && row.tokens && !row.tokens.promptEstimated && !row.tokens.completionEstimated && row.tokens.prompt >= TARGET_PROMPT_TOKENS && row.tokens.completion > 0 && row.cacheTokens === 0)
        const qualified = streams === 4 && observed && overlapMs > 0
        const span = visible ? Math.max(...last) - Math.min(...first) : 0
        const output = results.reduce((sum, row) => sum + (row.tokens?.completion ?? 0), 0)
        controller.enqueue(encoder.encode(JSON.stringify({ requestId, model, nodeId: node.id, profileId: profile.id, profileVersion: profile.version, promptChars, streams, targetPromptTokens: TARGET_PROMPT_TOKENS, maxTokens: MAX_OUTPUT_TOKENS, overlapMs, qualified, ...(qualified && span > 0 ? { aggregateTokensPerSecond: Math.round(output * 10000 / span) / 10 } : {}), results })))
        controller.close()
      }).catch(error => controller.error(error)).finally(stop)
    },
    cancel: stop
  })
  return new Response(body, { headers: { 'content-type': 'application/json; charset=utf-8', 'cache-control': 'no-store', 'x-inference-mesh-request-id': requestId } })
}
