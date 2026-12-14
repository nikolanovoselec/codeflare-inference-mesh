import type { CustomDomainProvisionResult } from './cloudflare-api'
import type { EncryptedEnvelope } from './mesh-crypto'

/** A custom-domain provisioning result as persisted under the `custom_domain` config key. */
export interface StoredCustomDomain extends CustomDomainProvisionResult {
  readonly valid?: boolean
}

export type CredentialKind = 'provider' | 'admin' | 'setup' | 'node' | 'upstream' | 'automation'

export type NodeStatus = 'online' | 'offline' | 'draining' | 'revoked'

export interface TokenRecord {
  readonly id: string
  readonly kind: CredentialKind
  readonly verifier: string
  readonly active: boolean
  readonly nodeId?: string
  readonly createdAt: number
  readonly expiresAt?: number
}

// The single source of runtime-kind truth: validators, dispatch, and the
// versions registry all derive from these two consts.
export const RUNTIME_KINDS = ['meshllm', 'llamacpp', 'vllm', 'strata'] as const
export type RuntimeKind = (typeof RUNTIME_KINDS)[number]
/** Runtimes dispatched per-node with session affinity, not via mesh entry selection. */
export const DIRECT_RUNTIMES: ReadonlySet<RuntimeKind> = new Set(['llamacpp', 'vllm', 'strata'])
export type ModelSourceMode = 'meshllm-ref' | 'llamacpp-hf' | 'vllm-hf' | 'strata-native'

export interface MeshLLMProfileSettings {
  readonly modelRef: string
  readonly split: boolean
  readonly bindPort: number
  readonly maxVramGb?: number
  // Per-model mesh-llm runtime tunables (REQ-RUN-002 / REQ-RUN-003). Each maps
  // to a mesh-llm config key and is optional: an omitted value means "Auto" and
  // is not rendered into the node config, so mesh-llm auto-plans it. An omitted
  // parallel does NOT auto-plan to 4 lanes; mesh-llm may pick a single lane, which
  // keeps the resident prefix cache out of its unified-KV mode, so 2 or more is
  // required for input caching to run.
  readonly parallel?: number
  readonly cacheTypeK?: string
  readonly cacheTypeV?: string
  readonly batch?: number
  readonly ubatch?: number
  readonly flashAttn?: boolean
  readonly maxOutputTokens?: number
  readonly reasoning?: {
    readonly enabled?: boolean
    readonly format?: string
    readonly budget?: number
  }
  // Prompt-prefix cache. This is what populates prompt_tokens_details.cached_tokens; it
  // is NOT enabled by parallel. maxEntries is capped low (16): the uncertified fallback of
  // 128 overruns the KV cell pool. payloadMode is load-bearing for recurrent-hybrid
  // families (qwen35, qwen3-next, falcon-h1): left Auto, mesh-llm picks resident-kv (the
  // wrong layout) and the cache silently no-ops, so those must pin `kv-recurrent`.
  readonly prefixCache?: {
    readonly enabled?: boolean
    readonly maxEntries?: number
    readonly payloadMode?: string
    readonly sharedStrideTokens?: number
    readonly sharedRecordLimit?: number
  }
  // Forces mesh-llm's server-side tool-call emulation (MESH_FORCE_TOOL_EMULATION=1)
  // for models whose template advertises a native tool grammar mesh-llm cannot
  // parse (e.g. ERNIE Thinking). Absent = native (mesh-llm decides).
  readonly toolEmulation?: boolean
  // Staged-transport tunables for split models. The stage lane rides the WARP
  // overlay, so unset values resolve to the WARP-optimized defaults on split
  // profiles (wireDtype q8, prefillChunking adaptive-ramp); single-node profiles
  // render them only when set.
  readonly wireDtype?: string
  readonly prefillChunking?: string
  readonly prefillChunkSize?: number
}

export interface LlamaCppProfileSettings {
  readonly modelRef: string
  readonly hfRepo: string
  readonly hfFile?: string
  readonly quant?: string
  readonly bindPort: number
  readonly contextWindow: number
  // -1 = Auto: llama-server plans the slot count itself (and enables unified KV).
  readonly parallel: number
  readonly cachePrompt: boolean
  readonly cacheReuse: number
  // Absent = on. Unified KV shares one buffer across slots so a single request can
  // use the whole context window; false divides the context evenly per slot.
  readonly kvUnified?: boolean
  readonly cacheTypeK?: string
  readonly cacheTypeV?: string
  readonly batch?: number
  readonly ubatch?: number
  readonly flashAttn?: boolean
  // false opts a text workload out of the multimodal projector's VRAM; absent
  // keeps llama.cpp's default auto-load. Mirrors the agent's --no-mmproj.
  readonly mmproj?: boolean
  readonly maxOutputTokens?: number
  readonly gpuLayers?: string
  readonly alias: string
  readonly reasoning?: {
    readonly enabled?: boolean
    readonly format?: string
    readonly budget?: number
  }
}

/**
 * Direct vLLM profile settings (REQ-RUN-021). A vLLM model reference IS the
 * bare HF safetensors repo, so hfRepo is the single ref field; unset tunables
 * are omitted so vLLM's model-derived defaults rule.
 */
export interface VllmProfileSettings {
  readonly hfRepo: string
  readonly bindPort: number
  readonly contextWindow: number
  readonly maxNumSeqs?: number
  readonly gpuMemoryUtilization?: number
  readonly dtype?: string
  readonly quantization?: string
}

/**
 * Profile sampling overrides (REQ-RUN-023). Runtime-agnostic: any parameter
 * left unset resolves from the mode preset, and the data plane injects the
 * effective values into forwarded chat completions the caller left unset.
 */
export interface StrataProfileSettings {
  readonly modelRef: string
  readonly bindPort: number
  readonly contextWindow?: number
  readonly parallel?: number
  readonly kv?: 'int8' | 'q4_0' | 'k8v4' | 'fp16' | 'fp8'
  readonly kvStreaming?: boolean
  readonly kvResident?: number
  readonly vramReserveMib?: number
  readonly expertCache?: 'auto' | number
  readonly pleIO?: 'ram' | 'mmap'
  readonly prefill?: number
  readonly experimentalJointPrefill?: boolean
  readonly conversationCacheMib?: number
  readonly conversationCacheMinFreeMib?: number
  readonly drafting?: 'auto' | 'off' | 'mtp' | 'dflash2'
  readonly vision?: 'auto' | 'off' | 'cpu' | 'gpu'
  readonly effort?: 'off' | 'low' | 'high' | 'xhigh'
  readonly maxQueue?: number
  readonly queueTimeoutSeconds?: number
  readonly visionTokens?: number
  readonly gpu?: number
  readonly loop?: boolean
  readonly revision?: string
  /** Publisher commit pinned by the Worker, never accepted from a mutation. */
  readonly resolvedRevision?: string
  readonly shard1?: string
  readonly shard2?: string
  readonly projector?: string
  readonly mtpFile?: string
}

export interface SamplingSettings {
  readonly mode?: 'thinking' | 'instruct'
  readonly temperature?: number
  readonly topP?: number
  readonly topK?: number
  readonly minP?: number
  readonly presencePenalty?: number
  readonly repetitionPenalty?: number
}

export interface ModelProfile {
  readonly id: string
  readonly displayName: string
  readonly publicAliases: readonly string[]
  readonly upstreamModel: string
  readonly sourceMode: ModelSourceMode
  readonly contextWindow: number
  readonly runtime: RuntimeKind
  readonly meshllm?: MeshLLMProfileSettings
  readonly llamacpp?: LlamaCppProfileSettings
  readonly strata?: StrataProfileSettings
  readonly vllm?: VllmProfileSettings
  readonly sampling?: SamplingSettings
  readonly version: number
  readonly rolloutPercent: number
  readonly active: boolean
  /** Machine group this model serves (REQ-RUN-016); absent means the default mesh. */
  readonly meshId?: string
}

export interface StageAssignment {
  readonly stageId?: string
  readonly stageIndex: number
  readonly nodeId?: string
  readonly layerStart: number
  readonly layerEnd: number
  readonly state?: string
  readonly backend?: string
  readonly bindAddr?: string
  readonly selectedDevice?: string
  /** Codeflare node that reported this stage assignment. Present in aggregated mesh health only. */
  readonly reportedByNodeId?: string
}

export interface SplitReadinessReport {
  readonly modelRef?: string
  readonly verdict?: string
  readonly participantCount?: number
  readonly exclusionCount?: number
  readonly activeTopologyCount?: number
  readonly activeStageCount?: number
  readonly capacityAdvice?: {
    readonly state?: string
    readonly reason?: string
    readonly requiredBytes?: number
    readonly bestSingleNodeCapacityBytes?: number
    readonly aggregateCapacityBytes?: number
    readonly shortfallBytes?: number
    readonly eligibleNodeCount?: number
    readonly missingCapacityNodeCount?: number
    readonly excludedClientNodeCount?: number
    readonly splitCapable?: boolean
  }
  readonly participants?: readonly {
    readonly nodeId?: string
    readonly shortNodeId?: string
    readonly routerNodeId?: string
    readonly displayName?: string
    readonly source?: string
    readonly role?: string
    readonly vramBytes?: number
    readonly artifactTransferSupported?: boolean
    readonly rttMs?: number
    readonly modelSourceState?: string
  }[]
  readonly blockers?: readonly {
    readonly reason?: string
    readonly count?: number
    readonly shortNodeIds?: readonly string[]
    readonly recommendation?: string
  }[]
  readonly recommendations?: readonly string[]
}

export interface NodeMetrics {
  readonly runtimeKind?: RuntimeKind
  readonly gpuName?: string
  readonly gpuMemoryUsedMiB?: number
  readonly gpuMemoryTotalMiB?: number
  readonly runtimeState: string
  readonly loadedModel?: string
  readonly activeRequests: number
  readonly tokensPerSecond?: number
  readonly promptTokensPerSecond?: number
  readonly generationTokensPerSecond?: number
  readonly loadedProfileId?: string
  readonly loadedProfileVersion?: number
  readonly meshId?: string
  readonly meshNodeId?: string
  readonly meshRole?: 'coordinator' | 'serving-peer' | 'api-client'
  readonly peerCount?: number
  readonly readyModels?: readonly string[]
  readonly splitEnabled?: boolean
  readonly stageCount?: number
  readonly stageAssignments?: readonly StageAssignment[]
  readonly meshMaxVramGb?: number
  readonly splitReadiness?: SplitReadinessReport
  readonly apiReady?: boolean
  readonly consoleReady?: boolean
  readonly meshllmVersion?: string
  readonly llamacppVersion?: string
  readonly vllmVersion?: string
  readonly strataReleaseVersion?: string
  readonly strataControlVersion?: string
  readonly strataEngineVersion?: string
  readonly strataRecovery?: 'unloaded' | 'restarting' | 'recovered' | 'failed'
  readonly strataPlacement?: {
    readonly vramExperts?: number
    readonly nonVramExperts?: number
    readonly pinnedRamExperts?: number
    readonly ssdExperts?: number
    readonly effectiveReserveMib?: number
  }
  readonly strataDecodeSamples?: readonly {
    readonly observedAt: number
    readonly gpuUtilPercent?: number
    readonly gpuPcieRxMiBPerSecond?: number
    readonly hostDiskReadMiBPerSecond?: number
  }[]
  readonly strataContextWindow?: number
  readonly strataDrafting?: 'off' | 'mtp' | 'dflash2'
  readonly strataVision?: 'off' | 'cpu' | 'gpu'
  readonly strataFailedProfileId?: string
  readonly strataFailedProfileVersion?: number
  /**
   * Observed host capabilities (REQ-NODE-016 / REQ-OBS-014): present only when
   * the agent actually probed them. The vLLM scheduler gate fails closed on
   * absence, so an observed false is a real answer distinct from "not reported".
   */
  readonly platform?: string
  readonly cudaAvailable?: boolean
  readonly ctxSize?: number
  readonly parallel?: number
  readonly cachePrompt?: boolean
  readonly cacheReuse?: number
  readonly slotCount?: number
  readonly activeSlots?: number
  readonly cachedTokensLast?: number
  readonly lastError?: string
  /** Most recent error-looking line from mesh-llm's own stderr (REQ-OBS-011), and the console's raw node_state, so the console can show why a runtime is wedged. */
  readonly runtimeDetail?: string
  readonly nodeState?: string
}

export interface LastSpeedTestSummary {
  readonly at: number
  readonly requestId: string
  readonly model: string
  readonly nodeId?: string
  readonly requestedPromptTokens: number
  readonly requestedMaxTokens: number
  readonly promptTokens: number
  readonly completionTokens: number
  readonly promptTokensEstimated: boolean
  readonly completionTokensEstimated: boolean
  readonly promptTokensPerSecond: number
  readonly generationTokensPerSecond: number
  readonly timeToFirstTokenMs: number
  readonly generationMs: number
  readonly totalMs: number
  readonly cacheTokens?: number
}

// Symbol-keyed so internal membership data survives copies but never enters wire JSON.
export const membershipGeneration = Symbol('membership generation')

export interface NodeRecord {
  readonly [membershipGeneration]?: string
  readonly id: string
  readonly displayName: string
  readonly meshIp: string
  readonly inferencePort: number
  readonly localDashboardPort: number
  readonly status: NodeStatus
  readonly publicModels: readonly string[]
  readonly activeProfileIds: readonly string[]
  readonly capacity: number
  readonly inFlight: number
  readonly lastSeenAt: number
  readonly failurePenaltyUntil?: number
  readonly runtime: RuntimeKind
  readonly runtimeModel?: string
  readonly agentVersion?: string
  readonly nodeTokenVerifier?: string
  readonly upstreamTokenVerifier?: string
  readonly metrics?: NodeMetrics
  /** Per-node VRAM budget in GB that overrides the model's global maxVramGb for this node (0 = uncapped on this node). */
  readonly maxVramGbOverride?: number
  /**
   * Operator-assigned machine group (REQ-SCH-006); absent means the default mesh.
   * NOT the mesh-llm network id — that is HeartbeatRequest.meshId / NodeMetrics.meshId,
   * which the heartbeat merge never copies into this field.
   */
  readonly meshId?: string
  /** Operator taint (REQ-ADM-030): a deactivated node stays enrolled and heartbeating but runs no model and is never selected for inference. */
  readonly deactivated?: boolean
  /** Pending one-shot Force Reload directive (REQ-NODE-012): a nonce stamped when an operator requests a reload, echoed to the node in its heartbeat and retired once the node acks it. */
  readonly reloadNonce?: string
}

export interface AuditEvent {
  readonly id: string
  readonly type: string
  readonly at: number
  readonly actor: string
  readonly target?: string
  readonly detail: Record<string, unknown>
}

export interface ClaimRequest {
  readonly displayName: string
  readonly meshIp: string
  readonly inferencePort: number
  readonly publicModels: readonly string[]
  readonly activeProfileIds: readonly string[]
  readonly capacity: number
}

export interface MeshBootstrap {
  readonly action: 'create' | 'join' | 'wait'
  readonly rotation: number
  readonly meshId?: string
  readonly joinTokens?: readonly string[]
}

export interface HeartbeatRequest {
  readonly nodeId: string
  readonly displayName: string
  readonly meshIp: string
  readonly inferencePort: number
  readonly localDashboardPort: number
  readonly status: NodeStatus
  readonly publicModels: readonly string[]
  readonly activeProfileIds: readonly string[]
  readonly capacity: number
  readonly inFlight: number
  readonly runtime: RuntimeKind
  readonly runtimeModel?: string
  readonly meshId?: string
  readonly meshToken?: string
  readonly agentVersion?: string
  /** The Force Reload nonce the node has already applied, echoed back so the router can retire the directive (REQ-NODE-012). */
  readonly reloadNonce?: string
  readonly metrics?: NodeMetrics
}

export interface EntrySelectionRequest {
  readonly publicModel: string
  readonly now: number
}

export interface EntrySelection {
  readonly node?: NodeRecord
  readonly profile?: ModelProfile
  readonly reason?: 'no-profile' | 'no-node'
}

export interface DirectSessionRecord {
  readonly affinityKey: string
  readonly profileId: string
  readonly publicModel: string
  readonly nodeId: string
  readonly userHash: string
  readonly sessionHash: string
  readonly createdAt: number
  readonly updatedAt: number
  readonly expiresAt: number
  readonly failoverCount: number
}

export type NodeOperatorPatch = Partial<Pick<NodeRecord, 'displayName' | 'meshId' | 'deactivated' | 'reloadNonce'>> & {
  readonly maxVramGbOverride?: number | null
}

export type NodeHeartbeatUpdate = Pick<NodeRecord,
  'id' | 'displayName' | 'meshIp' | 'inferencePort' | 'localDashboardPort' | 'status' | 'publicModels' |
  'activeProfileIds' | 'capacity' | 'lastSeenAt' | 'runtime' | 'runtimeModel' | 'agentVersion' | 'metrics'> & {
  readonly reloadNonceEcho?: string
}

export interface DepartedMembership {
  /** Undefined identifies the initial membership of a row predating generations. */
  readonly generation: string | undefined
  readonly meshId?: string
}

export interface PendingMeshDeparture extends DepartedMembership {
  readonly id: string
}

export type OperatorAudit = Pick<AuditEvent, 'actor' | 'at'>
export type LegacyNodeCredential = Pick<TokenRecord, 'id' | 'verifier' | 'createdAt'>
export type MeshStateReporter = Pick<NodeRecord, 'id' | 'nodeTokenVerifier' | 'lastSeenAt' | typeof membershipGeneration> & {
  readonly meshId: string
  readonly legacyCredential?: LegacyNodeCredential
}

export interface MeshBootstrapFence {
  readonly profile: ModelProfile
  readonly envelope: EncryptedEnvelope | undefined
  readonly members: readonly { readonly nodeId: string; readonly generation: string | undefined }[]
}

export interface NodeDirectiveSnapshot {
  readonly node: NodeRecord | undefined
  readonly profiles: readonly ModelProfile[]
  readonly legacyCredentialCurrent: boolean
  readonly bootstrapCurrent: boolean
}

export interface Store {
  seedDefaultProfiles(profiles: readonly ModelProfile[]): Promise<void>
  getProfileByPublicModel(publicModel: string): Promise<ModelProfile | undefined>
  listProfiles(): Promise<readonly ModelProfile[]>
  /** Upsert unless blocked by a current Strata row or a Strata claim. */
  setProfile(profile: ModelProfile): Promise<boolean>
  /** Check the row snapshot (null = insert), Strata claims, and competing claims absent from the validation catalog. */
  setProfileIfCurrent(profile: ModelProfile, expected: ModelProfile | null, catalog?: readonly ModelProfile[]): Promise<boolean>
  /** Patch rollout, returning displaced profile IDs or undefined if the target is missing. */
  setActiveProfile(profileId: string, rolloutPercent: number): Promise<readonly string[] | undefined>
  deleteProfile(profileId: string): Promise<void>
  listNodes(now: number): Promise<readonly NodeRecord[]>
  getNode(nodeId: string): Promise<NodeRecord | undefined>
  upsertNode(node: NodeRecord): Promise<void>
  /** Commit membership changes with their audit and any exact departure still needing cleanup. */
  patchNodeOperator(nodeId: string, patch: NodeOperatorPatch, audit: OperatorAudit): Promise<NodeRecord | undefined>
  listMeshDepartures(nodeId: string): Promise<readonly PendingMeshDeparture[]>
  completeMeshDeparture(nodeId: string, id: string): Promise<void>
  /** One snapshot for final directive authorization; no secrets are decrypted here. */
  readNodeDirectives(nodeId: string, now: number, legacy?: LegacyNodeCredential, bootstrap?: MeshBootstrapFence): Promise<NodeDirectiveSnapshot>
  /** Check the authenticated credential at commit; Strata reports also require the authenticated membership. */
  updateNodeHeartbeat(update: NodeHeartbeatUpdate, verifier: string | undefined, generation: string | undefined, legacy?: LegacyNodeCredential): Promise<NodeRecord | undefined>
  unregisterNode(nodeId: string, now: number, verifier: string | undefined): Promise<boolean>
  getDirectSession(affinityKey: string): Promise<DirectSessionRecord | undefined>
  putDirectSession(session: DirectSessionRecord): Promise<void>
  revokeNode(nodeId: string, now: number): Promise<NodeRecord | undefined>
  deleteNode(nodeId: string): Promise<void>
  getToken(kind: CredentialKind, id: string): Promise<TokenRecord | undefined>
  putToken(token: TokenRecord): Promise<void>
  revokeToken(kind: CredentialKind, id: string, now: number): Promise<void>
  listTokens(kind?: CredentialKind): Promise<readonly TokenRecord[]>
  /** Compare the snapshot and any reporter's eligibility, committing prune audits only with the winning write. */
  putMeshStateIfCurrent(profileId: string, value: EncryptedEnvelope, expected: EncryptedEnvelope | undefined, reporter?: MeshStateReporter, pruneAudit?: readonly AuditEvent[]): Promise<boolean>
  putConfig(key: string, value: unknown): Promise<void>
  putConfigsWithAudit(entries: readonly (readonly [string, unknown])[], audit: AuditEvent): Promise<void>
  getConfig<T>(key: string): Promise<T | undefined>
  appendAudit(event: AuditEvent): Promise<void>
  listAudit(limit: number): Promise<readonly AuditEvent[]>
  listEventsSince(sinceMs: number, sinceId: string, types: readonly string[] | undefined, limit: number): Promise<readonly AuditEvent[]>
}

export interface Scheduler {
  selectEntryNode(request: EntrySelectionRequest): Promise<EntrySelection>
}

/**
 * Cloudflare Workers rate-limiting binding surface. Structurally matches the runtime
 * `RateLimit` binding so production wiring needs no adapter and tests can inject a fake.
 */
export interface RateLimiter {
  limit(input: { readonly key: string }): Promise<{ readonly success: boolean }>
}

export interface RouterEnv {
  readonly DB: D1Database
  readonly REGISTRY: DurableObjectNamespace
  readonly SESSION_AFFINITY?: DurableObjectNamespace
  readonly MESH: Fetcher
  readonly RL_INFERENCE?: RateLimiter
  readonly RL_HEARTBEAT?: RateLimiter
  readonly RL_ENROLL?: RateLimiter
  readonly RL_AUTH?: RateLimiter
  readonly RL_PUBLIC?: RateLimiter
  readonly RL_API?: RateLimiter
  readonly ROUTER_PROVIDER_TOKEN?: string
  readonly ADMIN_TOKEN?: string
  readonly NODE_UPSTREAM_TOKEN?: string
  readonly CLOUDFLARE_API_TOKEN_RUNTIME?: string
  readonly CLOUDFLARE_ACCOUNT_ID?: string
  readonly AI_GATEWAY_ACCOUNT_ID?: string
  readonly AI_GATEWAY_ID?: string
  readonly AI_GATEWAY_ROUTE_NAME?: string
  readonly AI_GATEWAY_PUBLIC_MODEL?: string
  readonly AI_GATEWAY_PROVIDER_NAME?: string
  readonly WORKER_NAME?: string
  readonly ADMIN_RECOVERY_TOKEN?: string
  readonly SETUP_REOPEN?: string
  readonly MESH_STATE_KEY?: string
  readonly SESSION_AFFINITY_KEY?: string
  readonly WORKER_BASE_URL?: string
  readonly GITHUB_REPOSITORY?: string
  /** GitHub owner/repo serving mesh-llm release binaries; unset = upstream Mesh-LLM/mesh-llm (REQ-NODE-014). */
  readonly MESHLLM_RELEASE_REPOSITORY?: string
  readonly AGENT_RELEASE_TAG?: string
  readonly MAX_REQUEST_BYTES?: string
  readonly HEARTBEAT_TTL_SECONDS?: string
  readonly MESH_ALLOWED_CIDRS?: string
  readonly MESH_ALLOWED_PORTS?: string
}
