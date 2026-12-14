import type { ModelProfile, StrataProfileSettings } from './types'

export const STRATA_MIN_CONTEXT_WINDOW = 262144

// Catalog keys from the pinned Control setup and qwen4_family tables. Custom
// quant names also include the tags used in publisher GGUF filenames; do not
// normalize IQ4_XS to UD-IQ4_XS in the saved reference or artifact lookup.
const QWEN38_BUILDS = ['Q2_0', 'IQ2_XS', 'IQ3_XXS', 'IQ3_S']
const NATIVE_BUILDS = ['Compact', 'Balanced', 'Ultra']
const GGUF_BUILDS = ['UD-Q4_K_XL', 'UD-IQ4_XS', 'UD-IQ3_XXS', 'UD-Q5_K_XL', 'UD-Q6_K_XL', 'UD-Q8_K_XL', 'GSQ-RCO-IQ2_S', 'GSQ-RCO-IQ3_XXS', 'GSQ-RCO-IQ3_S']
const CUSTOM_QUANTS = [...GGUF_BUILDS, ...GGUF_BUILDS.filter((tag) => tag.startsWith('UD-')).map((tag) => tag.slice(3))]

type Source = 'gguf' | 'gguf-loop' | 'custom' | 'native' | 'qwen'

function strataSource(ref: string): Source | undefined {
  const match = /^([^:]+):([\w-]+)$/.exec(ref)
  if (!match) return undefined
  const repo = match[1]!
  const build = match[2]!
  if (repo === 'qwen') return QWEN38_BUILDS.includes(build) ? 'qwen' : undefined
  if (repo === 'qwen4-35b-a3b') {
    if (NATIVE_BUILDS.includes(build)) return 'native'
    if (build === 'UD-Q4_K_XL') return 'gguf-loop'
    if (GGUF_BUILDS.includes(build)) return 'gguf'
    return undefined
  }
  const names = repo.split('/')
  if (names.length === 2 && names.every((name) => name.length <= 96 && /^[a-z0-9][\w-]*(?:\.[\w-]+)*$/i.test(name)) && CUSTOM_QUANTS.includes(build)) return 'custom'
  return undefined
}

const GGUF = ['gguf', 'gguf-loop', 'custom'] as const
const QWEN4 = [...GGUF, 'native'] as const
const ALL = [...QWEN4, 'qwen'] as const
const QWEN4_DRAFTING = ['auto', 'off', 'mtp', 'dflash2']
const VISION = ['auto', 'off', 'cpu', 'gpu']

type Field = Exclude<keyof StrataProfileSettings, 'modelRef' | 'resolvedRevision'>
type Rule = {
  label: string
  sources: readonly Source[]
  kind: 'int' | 'number' | 'choice' | 'boolean' | 'expert' | 'revision' | 'artifact'
  min?: number
  max?: number
  choices?: readonly string[]
  initial?: number | string | boolean
  native?: number | string | boolean
}

// One allowlist and default table for both mutation routes, also consumed by
// the existing drawer. Absence of a default defers to the prepared native config.
const RULES: Record<Field, Rule> = {
  bindPort: { label: 'Bind port', sources: ALL, kind: 'int', min: 1024, max: 65535 },
  contextWindow: { label: 'Context window (tokens)', sources: ALL, kind: 'int', min: STRATA_MIN_CONTEXT_WINDOW, max: 1048576, initial: 327680 },
  parallel: { label: 'Parallel slots', sources: QWEN4, kind: 'int', min: 1, max: 16, initial: 1, native: 1 },
  kv: { label: 'KV cache precision', sources: ALL, kind: 'choice', choices: ['int8', 'q4_0', 'k8v4', 'fp16', 'fp8'], initial: 'int8' },
  kvStreaming: { label: 'Host-backed KV streaming', sources: GGUF, kind: 'boolean', initial: true },
  kvResident: { label: 'GPU-resident KV cells', sources: GGUF, kind: 'int', min: 0, initial: 32768 },
  vramReserveMib: { label: 'VRAM reserve (MiB)', sources: QWEN4, kind: 'int', min: 0, initial: 3072, native: 3072 },
  expertCache: { label: 'Expert cache', sources: GGUF, kind: 'expert', initial: 'auto' },
  pleIO: { label: 'PLE placement', sources: GGUF, kind: 'choice', choices: ['ram', 'mmap'], initial: 'ram' },
  prefill: { label: 'Prefill chunk (tokens)', sources: QWEN4, kind: 'int', min: 1, initial: 1024 },
  experimentalJointPrefill: { label: 'Experimental joint prefill', sources: ['native'], kind: 'boolean' },
  conversationCacheMib: { label: 'Conversation cache (MiB)', sources: GGUF, kind: 'int', min: 0, initial: 4096 },
  conversationCacheMinFreeMib: { label: 'Conversation cache free RAM floor (MiB)', sources: GGUF, kind: 'int', min: 0, initial: 12288 },
  drafting: { label: 'Drafting', sources: QWEN4, kind: 'choice', choices: QWEN4_DRAFTING, initial: 'auto', native: 'auto' },
  vision: { label: 'Vision reader', sources: ALL, kind: 'choice', choices: VISION },
  effort: { label: 'Reasoning effort', sources: QWEN4, kind: 'choice', choices: ['off', 'low', 'high', 'xhigh'], initial: 'off', native: 'off' },
  maxQueue: { label: 'Max queued requests', sources: ALL, kind: 'int', min: 0, max: 4096 },
  queueTimeoutSeconds: { label: 'Queue timeout (seconds)', sources: ALL, kind: 'number', min: 0.1, max: 600 },
  visionTokens: { label: 'Max image tokens', sources: [...GGUF, 'qwen'], kind: 'int', min: 1 },
  gpu: { label: 'CUDA GPU index', sources: ALL, kind: 'int', min: 0 },
  loop: { label: 'Loop (two steps)', sources: ['gguf-loop', 'native'], kind: 'boolean', initial: false, native: false },
  revision: { label: 'Hugging Face revision', sources: ['custom'], kind: 'revision' },
  shard1: { label: 'GGUF shard 1', sources: ['custom'], kind: 'artifact' },
  shard2: { label: 'GGUF shard 2', sources: ['custom'], kind: 'artifact' },
  projector: { label: 'Vision projector GGUF', sources: ['custom'], kind: 'artifact' },
  mtpFile: { label: 'MTP companion GGUF', sources: ['custom'], kind: 'artifact' }
}

const FIELDS = Object.keys(RULES) as Field[]

function fieldRule(key: Field, source: Source): Rule {
  const rule = RULES[key]
  if (key === 'contextWindow' && source === 'qwen') return { ...rule, max: STRATA_MIN_CONTEXT_WINDOW }
  if (key === 'parallel' && source !== 'native') return { ...rule, max: 1 }
  if (key === 'vision' && GGUF.some((kind) => kind === source)) return { ...rule, choices: ['auto', 'off', 'cpu'] }
  if (key === 'kv' && source === 'qwen') return { ...rule, choices: ['int8', 'q4_0', 'k8v4', 'fp16'] }
  return rule
}

export const STRATA_EDITOR_FIELDS = Object.fromEntries(ALL.map((source) => [source, FIELDS.flatMap((key) => {
  const { sources, label, kind, choices, min, max } = fieldRule(key, source)
  return key !== 'contextWindow' && key !== 'experimentalJointPrefill' && sources.includes(source) ? [{ key, label, kind, choices, min, max }] : []
})]))

function defaultValue(key: Field, source: Source, bindPort: number) {
  if (key === 'bindPort') return bindPort
  return source === 'native' ? RULES[key].native : source === 'qwen' ? undefined : RULES[key].initial
}

function validField(value: unknown, rule: Rule): boolean {
  const number = typeof value === 'number' && Number.isFinite(value)
  switch (rule.kind) {
    case 'int': return number && Number.isSafeInteger(value) && value >= (rule.min ?? 0) && value <= (rule.max ?? 2147483647)
    case 'number': return number && value >= rule.min! && value <= rule.max!
    case 'expert': return value === 'auto' || (number && Number.isSafeInteger(value) && value >= 0 && value <= 2147483647)
    case 'boolean': return typeof value === 'boolean'
    case 'choice': return typeof value === 'string' && rule.choices!.includes(value)
    case 'revision': return typeof value === 'string' && value.length <= 128 && /^[a-z0-9][\w-]*(?:[./][\w-]+)*$/i.test(value)
    case 'artifact': return typeof value === 'string' && value.length <= 512 && /\.gguf$/i.test(value) && value.split('/').every((part) => /^[\w-][\w. -]{0,254}$/.test(part))
  }
}

export function resolveStrataSettings(input: {
  modelRef: string; bindPort: number; existing?: StrataProfileSettings; value?: unknown; contextWindow?: unknown
}): { settings: StrataProfileSettings } | { error: string } {
  const { modelRef, bindPort, existing, value, contextWindow } = input
  const source = strataSource(modelRef)
  if (!source) return { error: 'invalid_model_ref' }
  if (value != null && (typeof value !== 'object' || Array.isArray(value))) return { error: 'invalid_strata' }
  const body = value as Record<string, unknown> | null | undefined
  if (body?.modelRef !== undefined && body.modelRef !== modelRef) return { error: 'model_source_mismatch' }
  if (Object.keys(body ?? {}).some((key) => key !== 'modelRef' && !Object.hasOwn(RULES, key))) return { error: 'invalid_strata' }
  if (contextWindow !== undefined && body?.contextWindow !== undefined && contextWindow !== body.contextWindow) return { error: 'invalid_contextWindow' }
  const next: Record<string, unknown> = { modelRef }
  const oldSource = existing ? strataSource(existing.modelRef) : undefined
  for (const key of FIELDS) {
    const rule = fieldRule(key, source)
    const patch = key === 'contextWindow' && contextWindow !== undefined ? contextWindow : body === null ? null : body?.[key]
    const auto = (candidate: unknown) => candidate === 'auto' && !['artifact', 'revision', 'boolean'].includes(rule.kind)
    let saved = existing?.[key]
    if (patch === undefined && saved !== undefined && existing?.modelRef !== modelRef) {
      // Artifact overrides are bound to their source identity. Require an
      // explicit replacement or reset rather than moving them to another ref.
      if (rule.kind === 'revision' || rule.kind === 'artifact') return { error: 'model_source_mismatch' }
      // Retain a compatible saved value even if it equals the previous
      // default. Only drop old defaults that do not apply on the new format.
      if (oldSource && oldSource !== source && saved === defaultValue(key, oldSource, bindPort) &&
        (!rule.sources.includes(source) || !validField(saved, rule))) saved = undefined
    }
    const candidate = patch === undefined ? saved : patch
    if (!rule.sources.includes(source)) {
      if (key === 'experimentalJointPrefill' && candidate === false) continue
      if (candidate != null && !auto(candidate)) return { error: `invalid_${key}` }
      continue
    }
    // New Compact profiles (or explicit resets) use the safe KV format.
    // Missing KV on an existing profile remains delegated to its prepared config.
    const usePreset = !existing || patch !== undefined
    const compactKv = key === 'kv' && modelRef === 'qwen4-35b-a3b:Compact' && usePreset
    const nativePrefill = key === 'prefill' && source === 'native' && usePreset
    const unboundDrafting = key === 'drafting' && modelRef.toLowerCase() === 'nokeepai/qwen4-35b-a3b-unbound-gguf:iq4_xs' && usePreset
    const resolved = candidate == null || (auto(candidate) && !rule.choices?.includes('auto') && rule.kind !== 'expert')
      ? (compactKv ? 'int8' : nativePrefill ? 1024 : unboundDrafting ? 'dflash2' : defaultValue(key, source, bindPort)) : candidate
    if (resolved === undefined) continue
    if (!validField(resolved, rule)) return { error: `invalid_${key}` }
    next[key] = resolved
  }
  if (next.experimentalJointPrefill === true && (modelRef !== 'qwen4-35b-a3b:Compact' || next.parallel !== 4 || next.kv !== 'int8')) return { error: 'invalid_experimentalJointPrefill' }
  if ((next.shard1 === undefined) !== (next.shard2 === undefined) || (next.shard1 !== undefined && new Set([next.shard1, next.shard2]).size !== 2)) return { error: 'invalid_strata_shards' }
  const artifacts = [next.shard1, next.shard2, next.projector, next.mtpFile].filter((name) => name !== undefined)
  if (artifacts.length !== new Set(artifacts).size) return { error: 'invalid_strata_artifacts' }
  if (next.queueTimeoutSeconds !== undefined && next.maxQueue === undefined) return { error: 'invalid_queueTimeoutSeconds' }
  if (next.visionTokens !== undefined && next.vision === 'off') return { error: 'invalid_visionTokens' }
  if (next.loop === true && ((typeof next.parallel === 'number' && next.parallel > 1) || next.drafting === 'mtp' || next.drafting === 'dflash2')) return { error: 'invalid_loop' }
  return { settings: next as unknown as StrataProfileSettings }
}

const HUB_COMMIT = /^[a-f0-9]{40}$/i

// Pin only at the existing mutation boundary; heartbeat and failover just
// distribute the saved profile. An unrelated edit never moves its weights.
export async function pinStrataRevision(profile: ModelProfile, previous?: ModelProfile, fetcher: typeof fetch = fetch): Promise<ModelProfile | undefined> {
  const settings = profile.strata
  if (!settings || strataSource(settings.modelRef) !== 'custom') return profile
  const requested = settings.revision ?? 'main'
  const old = previous?.strata
  const current = old?.modelRef === settings.modelRef && (old.revision ?? 'main') === requested ? old.resolvedRevision : undefined
  let commit = current && HUB_COMMIT.test(current) ? current : requested
  if (!HUB_COMMIT.test(commit)) {
    const repo = settings.modelRef.split(':', 1)[0]!
    try {
      const res = await fetcher(`https://huggingface.co/api/models/${repo}/revision/${encodeURIComponent(requested)}`, {
        redirect: 'error', signal: AbortSignal.timeout(8000)
      })
      if (!res.ok || !res.body) return undefined
      const reader = res.body.getReader()
      const decoder = new TextDecoder()
      let text = ''
      let size = 0
      try {
        for (;;) {
          const { value, done } = await reader.read()
          if (done) break
          size += value.byteLength
          if (size > 64 * 1024) return undefined
          text += decoder.decode(value, { stream: true })
        }
      } finally {
        await reader.cancel().catch(() => undefined)
      }
      const { sha } = JSON.parse(text + decoder.decode()) as { sha?: string }
      if (typeof sha !== 'string' || !HUB_COMMIT.test(sha)) return undefined
      commit = sha
    } catch { return undefined }
  }
  return { ...profile, strata: { ...settings, resolvedRevision: commit.toLowerCase() } }
}
