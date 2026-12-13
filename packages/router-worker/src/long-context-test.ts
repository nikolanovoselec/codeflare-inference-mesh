import { approvedNodeHeaders } from './auth'
import { cleanString, json } from './http'
import { forwardInference, resolveUpstreamToken, type InferenceDeps } from './inference'
import { eligibleDirectNodes, meshUrl } from './scheduler'
import { measureSpeedStream, speedTestPromptOfLength, type SpeedStreamObservation, type SpeedTestMeasurement } from './speed-test'

const TARGET_PROMPT_TOKENS = 262_144
const MAX_OUTPUT_TOKENS = 512
const DEADLINE_MS = 15 * 60_000
const MAX_OUTPUT_CHARS = 32_768
const MAX_SSE_BYTES = 1_048_576

interface StrataTimingRow {
  order: number
  queuedMs: number
  slot?: number
  readingMs?: number
  firstTokenMs?: number
}

async function readStrataTiming(response: Response, streams: number): Promise<{ requests: StrataTimingRow[] } | undefined> {
  if (!response.body) return
  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let body = '', bytes = 0
  try {
    while (true) {
      const { done, value } = await reader.read()
      if (done) break
      bytes += value.byteLength
      if (bytes > 2048) return
      body += decoder.decode(value, { stream: true })
    }
    const parsed: unknown = JSON.parse(body + decoder.decode())
    if (!parsed || typeof parsed !== 'object' || !('requests' in parsed) || !Array.isArray(parsed.requests) ||
      parsed.requests.length === 0 || parsed.requests.length > streams) return
    const uint = (value: unknown, min: number, max: number): value is number =>
      typeof value === 'number' && Number.isSafeInteger(value) && value >= min && value <= max
    const requests: StrataTimingRow[] = []
    for (const raw of parsed.requests) {
      if (!raw || typeof raw !== 'object') return
      const { order, slot, queuedMs, readingMs, firstTokenMs } = raw as Record<string, unknown>
      if (order !== requests.length + 1 || !uint(queuedMs, 0, DEADLINE_MS) ||
        (slot !== undefined && !uint(slot, 0, 3)) ||
        (readingMs !== undefined && !uint(readingMs, queuedMs, DEADLINE_MS)) ||
        (firstTokenMs !== undefined && !uint(firstTokenMs, readingMs ?? queuedMs, DEADLINE_MS))) return
      requests.push({ order, slot, queuedMs, readingMs, firstTokenMs })
    }
    return { requests }
  } finally {
    void reader.cancel().catch(() => undefined)
  }
}

interface StreamResult {
  timingsMs?: Omit<SpeedTestMeasurement['timingsMs'], 'generation'> & { generation?: number }
  tokens?: SpeedTestMeasurement['tokens']
  throughput?: Partial<SpeedTestMeasurement['throughput']>
  requestId: string
  status: number
  complete: boolean
  timedOut: boolean
  elapsedMs: number
  finishReason?: string
  firstContentMs?: number
  lastContentMs?: number
  cacheTokens?: number
  limitExceeded?: boolean
}

function measuredRates(measured: SpeedTestMeasurement, observed: SpeedStreamObservation): Pick<StreamResult, 'timingsMs' | 'throughput'> {
  const { timeToFirstToken, total } = measured.timingsMs
  const hasContent = observed.firstContentAt !== undefined
  const positive = (n: unknown) => typeof n === 'number' && Number.isFinite(n) && n > 0 ? n : undefined
  const generation = observed.firstContentAt === undefined || observed.lastContentAt === undefined
    ? undefined : positive(observed.lastContentAt - observed.firstContentAt)
  const derive = (tokens: number, estimated: boolean, ms: number | undefined) => {
    if (estimated || !Number.isSafeInteger(tokens) || tokens < 0 || ms === undefined) return undefined
    const rate = Math.round(tokens * 10000 / ms) / 10
    return Number.isFinite(rate) ? rate : undefined
  }
  const upstream = measured.upstreamTimings
  const promptTokensPerSecond = observed.promptRate ?? derive(
    measured.tokens.prompt, measured.tokens.promptEstimated, positive(upstream?.prompt_ms) ?? (hasContent ? positive(timeToFirstToken) : undefined)
  )
  const generationTokensPerSecond = observed.generationRate ?? derive(
    measured.tokens.completion, measured.tokens.completionEstimated, positive(upstream?.predicted_ms) ?? generation
  )
  return {
    ...(hasContent ? { timingsMs: { timeToFirstToken, total, ...(generation === undefined ? {} : { generation }) } } : {}),
    ...(promptTokensPerSecond !== undefined || generationTokensPerSecond !== undefined ? { throughput: {
      ...(promptTokensPerSecond === undefined ? {} : { promptTokensPerSecond }),
      ...(generationTokensPerSecond === undefined ? {} : { generationTokensPerSecond })
    } } : {})
  }
}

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
  const upstreamToken = await resolveUpstreamToken(deps)
  if (!upstreamToken) return json({ error: 'long_context_admission_unavailable', requestId }, 503, requestId)
  const batchId = crypto.randomUUID().replaceAll('-', '')
  const admissionHeaders = approvedNodeHeaders(new Headers(), upstreamToken, requestId)
  admissionHeaders.set('x-inference-mesh-batch', batchId)
  admissionHeaders.set('x-inference-mesh-batch-streams', String(streams))
  admissionHeaders.set('x-inference-mesh-batch-profile', profile.id)
  admissionHeaders.set('x-inference-mesh-batch-version', String(profile.version))
  admissionHeaders.set('x-inference-mesh-batch-timing', '1')
  const admissionUrl = meshUrl(node, '/internal/long-context', deps.env)
  const reserve = async (method: 'PUT' | 'DELETE') => {
    const response = await deps.mesh.fetch(admissionUrl, { method, headers: admissionHeaders, redirect: 'manual', signal: AbortSignal.timeout(10_000) })
    void response.body?.cancel().catch(() => undefined)
    return { status: response.status, verified: response.headers.get('x-inference-mesh-batch-verified') === batchId,
      timing: response.headers.get('x-inference-mesh-batch-timing') === '1' }
  }
  const release = () => reserve('DELETE').catch(() => undefined)
  const admission = await reserve('PUT').catch(() => undefined)
  if (admission?.status !== 204 || !admission.verified) {
    if (!admission || admission.status === 204) await release() // the reservation may exist on the node
    if (admission?.status === 409) return json({ error: 'long_context_requires_one_idle_node', requestId }, 409, requestId)
    return json({ error: 'long_context_admission_unavailable', requestId }, 503, requestId)
  }
  const batch = new AbortController()
  const startedAt = Date.now()
  const encoder = new TextEncoder()
  let keepalive: ReturnType<typeof setInterval>
  let deadline: ReturnType<typeof setTimeout>
  let sampling: ReturnType<typeof setInterval> | undefined
  let timingPending: Promise<void> | undefined
  let strataTiming: { requests: StrataTimingRow[] } | undefined
  let timingInvalid = false
  const sampleTiming = () => {
    if (!admission.timing || timingInvalid || batch.signal.aborted) return
    return timingPending ??= (async () => {
      const response = await deps.mesh.fetch(admissionUrl, { method: 'GET', headers: admissionHeaders, redirect: 'manual', signal: AbortSignal.any([batch.signal, AbortSignal.timeout(2500)]) })
      if (response.status === 200) {
        const timing = await readStrataTiming(response, streams)
        if (timing) strataTiming = timing
        else { strataTiming = undefined; timingInvalid = true }
      } else {
        void response.body?.cancel().catch(() => undefined)
        if (response.status === 409) { strataTiming = undefined; timingInvalid = true }
      }
    })().catch(() => undefined).finally(() => { timingPending = undefined })
  }
  const stop = () => {
    clearInterval(sampling)
    clearInterval(keepalive)
    clearTimeout(deadline)
    batch.abort()
    request.signal.removeEventListener('abort', stop)
  }

  const run = async (slot: number): Promise<StreamResult> => {
    const streamId = `${requestId}-${slot + 1}`
    const start = Date.now()
    const observation: SpeedStreamObservation = {}
    const timing = () => ({
      elapsedMs: Date.now() - start,
      ...(observation.firstContentAt === undefined ? {} : { firstContentMs: observation.firstContentAt - startedAt }),
      ...(observation.lastContentAt === undefined ? {} : { lastContentMs: observation.lastContentAt - startedAt })
    })
    const failed = (status: number): StreamResult => ({ requestId: streamId, status, complete: false, timedOut: batch.signal.aborted, ...timing() })
    if (batch.signal.aborted) return failed(502)
    try {
      const upstream = await forwardInference(deps, { body: {
        model, stream: true, stream_options: { include_usage: true }, max_tokens: MAX_OUTPUT_TOKENS,
        messages: [{ role: 'user', content: speedTestPromptOfLength(promptChars, streamId) }]
      }, requestHeaders: request.headers, requestId: streamId, signal: batch.signal, batchId }, node, profile)
      if (!upstream.ok || !upstream.body) {
        void upstream.body?.cancel().catch(() => undefined)
        return failed(upstream.status)
      }
      const measured = await measureSpeedStream(upstream.body, start, 0, DEADLINE_MS - (start - startedAt), MAX_OUTPUT_CHARS, observation, MAX_SSE_BYTES)
      const cache = observation.cacheInvalid ? undefined : observation.cacheTokens
      const timedOut = measured.timedOut || batch.signal.aborted
      return {
        requestId: streamId, status: upstream.status, timedOut,
        complete: !timedOut && !observation.capped && observation.done === true && (observation.finishReason === 'stop' || observation.finishReason === 'length'),
        ...(observation.finishReason ? { finishReason: observation.finishReason } : {}),
        ...timing(),
        ...(observation.capped ? { limitExceeded: true } : {}),
        tokens: measured.tokens,
        ...measuredRates(measured, observation),
        ...(cache !== undefined ? { cacheTokens: cache } : {})
      }
    } catch {
      return failed(502)
    }
  }

  // Flush JSON whitespace while the model ingests the prompts. The result remains one JSON
  // document for existing console and automation clients; a disconnected reader cancels the batch.
  let cancelled = false
  let releasing: ReturnType<typeof release> | undefined
  const releaseOnce = () => releasing ??= release()
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      controller.enqueue(encoder.encode('\n'))
      keepalive = setInterval(() => {
        if ((controller.desiredSize ?? 0) > 0) controller.enqueue(encoder.encode('\n'))
      }, 10_000)
      deadline = setTimeout(() => batch.abort(), DEADLINE_MS)
      request.signal.addEventListener('abort', stop, { once: true })
      if (request.signal.aborted) stop()
      if (admission.timing) sampling = setInterval(() => { void sampleTiming() }, 1000)
      void Promise.all(Array.from({ length: streams }, (_, slot) => run(slot))).then(async results => {
        clearInterval(sampling)
        await sampleTiming()
        stop()
        await releaseOnce()
        if (cancelled) return
        const first = results.flatMap(row => row.firstContentMs === undefined ? [] : [row.firstContentMs])
        const last = results.flatMap(row => row.lastContentMs === undefined ? [] : [row.lastContentMs])
        const visible = first.length === streams && last.length === streams
        const overlapMs = visible ? Math.max(0, Math.min(...last) - Math.max(...first)) : 0
        const observed = results.every(row => row.complete && row.tokens && !row.tokens.promptEstimated && !row.tokens.completionEstimated && Number.isSafeInteger(row.tokens.prompt) && row.tokens.prompt >= TARGET_PROMPT_TOKENS && Number.isSafeInteger(row.tokens.completion) && row.tokens.completion > 0 && row.cacheTokens === 0)
        const qualified = streams === 4 && observed && overlapMs > 0
        const span = visible ? Math.max(...last) - Math.min(...first) : 0
        const output = results.reduce((sum, row) => sum + (row.tokens?.completion ?? 0), 0)
        controller.enqueue(encoder.encode(JSON.stringify({ requestId, model, nodeId: node.id, profileId: profile.id, profileVersion: profile.version, promptChars, streams, targetPromptTokens: TARGET_PROMPT_TOKENS, maxTokens: MAX_OUTPUT_TOKENS, overlapMs, qualified, ...(qualified && span > 0 ? { aggregateTokensPerSecond: Math.round(output * 10000 / span) / 10 } : {}), results, ...(strataTiming ? { strataTiming } : {}) })))
        controller.close()
      }).catch(error => {
        if (!cancelled) controller.error(error)
      }).finally(() => { stop(); return releaseOnce() })
    },
    cancel() {
      cancelled = true
      stop()
      return releaseOnce().then(() => undefined)
    }
  })
  return new Response(body, { headers: { 'content-type': 'application/json; charset=utf-8', 'cache-control': 'no-store', 'x-inference-mesh-request-id': requestId } })
}
