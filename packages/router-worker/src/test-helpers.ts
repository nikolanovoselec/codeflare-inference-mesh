import { nodeMeshId, normalizeModelProfile } from './profiles'
import { membershipGeneration } from './types'
import type { EncryptedEnvelope } from './mesh-crypto'
import { DEFAULT_PROFILES_SEEDED_KEY, OPERATIONAL_EVENT_CHURN_TYPES, matchesMeshMembers, nodeMembershipTransition, overlappingProfileClaims, seedDefaultActivation, singleActiveActivation } from './store'
import type { AuditEvent, CredentialKind, DirectSessionRecord, LegacyNodeCredential, MeshBootstrapFence, MeshStateReporter, ModelProfile, NodeDirectiveSnapshot, NodeHeartbeatUpdate, NodeOperatorPatch, NodeRecord, OperatorAudit, PendingMeshDeparture, Store, TokenRecord } from './types'

export class MemoryStore implements Store {
  private readonly profiles = new Map<string, { readonly profile: ModelProfile; readonly incarnation: string }>()
  private readonly profileSnapshots = new WeakMap<ModelProfile, string>()
  readonly nodes = new Map<string, NodeRecord>()
  readonly tokens: TokenRecord[] = []
  readonly config = new Map<string, unknown>()
  readonly audit: AuditEvent[] = []
  private readonly meshDepartures = new Map<string, Map<string, PendingMeshDeparture>>()
  readonly directSessions = new Map<string, DirectSessionRecord>()

  constructor(private readonly now: () => number = Date.now) {}

  async seedDefaultProfiles(profiles: readonly ModelProfile[]): Promise<void> {
    if (this.config.get(DEFAULT_PROFILES_SEEDED_KEY)) return
    const existingProfiles = [...this.profiles.values()].map(({ profile }) => profile)
    for (const profile of profiles) {
      if (this.profiles.has(profile.id)) continue
      const seeded = seedDefaultActivation(profile, existingProfiles, profiles)
      await this.setProfile(seeded)
    }
    this.config.set(DEFAULT_PROFILES_SEEDED_KEY, true)
  }

  async getProfileByPublicModel(publicModel: string): Promise<ModelProfile | undefined> {
    const row = [...this.profiles.values()].find(({ profile }) => profile.active && profile.publicAliases.includes(publicModel))
    return row ? this.readProfile(row) : undefined
  }

  async listProfiles(): Promise<readonly ModelProfile[]> {
    return [...this.profiles.values()].map((row) => this.readProfile(row))
  }

  private readProfile(row: { readonly profile: ModelProfile; readonly incarnation: string }): ModelProfile {
    const profile = normalizeModelProfile(row.profile)
    this.profileSnapshots.set(profile, row.incarnation)
    return profile
  }

  private writeProfile(profile: ModelProfile): void {
    const current = this.profiles.get(profile.id)
    const incarnation = !current || (current.profile.runtime === 'strata' && profile.runtime !== 'strata')
      ? crypto.randomUUID() : current.incarnation
    this.profiles.set(profile.id, { profile: normalizeModelProfile(profile), incarnation })
  }

  async setProfile(profile: ModelProfile): Promise<boolean> {
    if (this.profiles.get(profile.id)?.profile.runtime === 'strata') return false
    return this.writeIfClaimsAvailable(profile)
  }

  async setProfileIfCurrent(profile: ModelProfile, expected: ModelProfile | null, catalog?: readonly ModelProfile[]): Promise<boolean> {
    const current = this.profiles.get(profile.id)
    if (expected ? !current || current.incarnation !== this.profileSnapshots.get(expected)
      || JSON.stringify(current.profile) !== JSON.stringify(expected) : current !== undefined) return false
    return this.writeIfClaimsAvailable(profile, expected?.runtime === 'strata', catalog)
  }

  private writeIfClaimsAvailable(profile: ModelProfile, fromStrata = false, catalog?: readonly ModelProfile[]): boolean {
    const normalized = normalizeModelProfile(profile)
    const exclusive = fromStrata || normalized.runtime === 'strata'
    for (const { profile: other, incarnation } of this.profiles.values()) {
      if (other.id === profile.id) continue
      const strict = exclusive || other.runtime === 'strata'
      if (!strict && catalog === undefined) continue
      const before = !strict ? catalog?.find((peer) => peer.id === other.id && peer.runtime !== 'strata' && this.profileSnapshots.get(peer) === incarnation) : undefined
      const known = before ? overlappingProfileClaims(normalized, before) : []
      if (overlappingProfileClaims(normalized, other).some((claim) => !known.includes(claim))) return false
    }
    this.writeProfile(normalized)
    return true
  }

  async setActiveProfile(profileId: string, rolloutPercent: number): Promise<readonly string[] | undefined> {
    const activation = singleActiveActivation([...this.profiles.values()].map(({ profile }) => profile), profileId, rolloutPercent)
    if (!activation) return undefined
    for (const profile of activation.deactivated) this.writeProfile(profile)
    this.writeProfile(activation.activated)
    return activation.deactivated.map((profile) => profile.id).sort()
  }

  async deleteProfile(profileId: string): Promise<void> {
    this.profiles.delete(profileId)
  }

  async listNodes(_now: number): Promise<readonly NodeRecord[]> {
    return [...this.nodes.values()].filter((node) => node.status !== 'revoked')
  }

  async getNode(nodeId: string): Promise<NodeRecord | undefined> {
    return this.nodes.get(nodeId)
  }

  async upsertNode(node: NodeRecord): Promise<void> {
    this.nodes.set(node.id, node)
  }

  async getDirectSession(affinityKey: string): Promise<DirectSessionRecord | undefined> {
    return this.directSessions.get(affinityKey)
  }

  async putDirectSession(session: DirectSessionRecord): Promise<void> {
    this.directSessions.set(session.affinityKey, session)
  }

  async patchNodeOperator(nodeId: string, patch: NodeOperatorPatch, audit: OperatorAudit): Promise<NodeRecord | undefined> {
    const existing = this.nodes.get(nodeId)
    if (!existing || existing.status === 'revoked') return undefined
    const { maxVramGbOverride: priorOverride, metrics, ...prior } = existing
    const { maxVramGbOverride = priorOverride, ...fields } = patch
    const transition = nodeMembershipTransition(existing, patch, audit)
    const invalidate = transition && (existing.runtime === 'strata' || metrics?.runtimeKind === 'strata')
    const next = { ...prior, ...fields,
      ...(transition ? { [membershipGeneration]: transition.id } : {}),
      ...(!invalidate && metrics !== undefined ? { metrics } : {}),
      ...(maxVramGbOverride !== null && maxVramGbOverride !== undefined ? { maxVramGbOverride } : {}) }
    this.nodes.set(nodeId, next)
    if (transition) this.audit.push(...transition.events)
    if (transition?.departure) {
      const pending = this.meshDepartures.get(nodeId) ?? new Map<string, PendingMeshDeparture>()
      pending.set(transition.id, transition.departure)
      this.meshDepartures.set(nodeId, pending)
    }
    return next
  }

  async listMeshDepartures(nodeId: string): Promise<readonly PendingMeshDeparture[]> {
    return [...this.meshDepartures.get(nodeId)?.values() ?? []]
  }

  async completeMeshDeparture(nodeId: string, id: string): Promise<void> {
    const pending = this.meshDepartures.get(nodeId)
    pending?.delete(id)
    if (pending?.size === 0) this.meshDepartures.delete(nodeId)
  }

  private legacyCredentialCurrent(legacy: LegacyNodeCredential, nodeId: string, now: number): boolean {
    return this.tokens.some((token) => token.kind === 'node' && token.id === legacy.id && token.verifier === legacy.verifier &&
      token.createdAt === legacy.createdAt && token.nodeId === nodeId && token.active &&
      (token.expiresAt === undefined || token.expiresAt > now))
  }

  async readNodeDirectives(nodeId: string, now: number, legacy?: LegacyNodeCredential, bootstrap?: MeshBootstrapFence): Promise<NodeDirectiveSnapshot> {
    const profiles = [...this.profiles.values()].map((row) => this.readProfile(row))
    const currentProfile = bootstrap && this.profiles.get(bootstrap.profile.id)
    return {
      node: this.nodes.get(nodeId), profiles, legacyCredentialCurrent: !legacy || this.legacyCredentialCurrent(legacy, nodeId, now),
      bootstrapCurrent: Boolean(bootstrap && currentProfile && currentProfile.incarnation === this.profileSnapshots.get(bootstrap.profile) &&
        JSON.stringify(currentProfile.profile) === JSON.stringify(bootstrap.profile) &&
        JSON.stringify(this.config.get(`mesh_state:${bootstrap.profile.id}`)) === JSON.stringify(bootstrap.envelope) &&
        matchesMeshMembers([...this.nodes.values()], bootstrap))
    }
  }

  async updateNodeHeartbeat(update: NodeHeartbeatUpdate, verifier: string | undefined, generation: string | undefined, legacy?: LegacyNodeCredential): Promise<NodeRecord | undefined> {
    const { id, displayName, metrics, reloadNonceEcho, ...fields } = update
    const existing = this.nodes.get(id)
    if (!existing || existing.status === 'revoked' || existing.nodeTokenVerifier !== verifier ||
      (legacy && !this.legacyCredentialCurrent(legacy, id, this.now()))) return undefined
    const { metrics: priorMetrics, ...prior } = existing
    const strataReport = update.runtime === 'strata' || metrics?.runtimeKind === 'strata'
    const previousStrata = existing.runtime === 'strata' || priorMetrics?.runtimeKind === 'strata'
    const invalidReport = strataReport && (existing[membershipGeneration] !== generation || existing.deactivated === true)
    const report = metrics ?? (strataReport || previousStrata ? undefined : priorMetrics)
    const next = {
      ...(invalidReport
        ? { ...existing, lastSeenAt: Math.max(existing.lastSeenAt, update.lastSeenAt) }
        : { ...prior, ...fields, displayName: existing.displayName || displayName,
          ...(report !== undefined ? { metrics: report } : {}) }),
      ...(reloadNonceEcho && reloadNonceEcho === existing.reloadNonce ? { reloadNonce: '' } : {})
    }
    this.nodes.set(id, next)
    return next
  }

  async unregisterNode(nodeId: string, now: number, verifier: string | undefined): Promise<boolean> {
    const existing = this.nodes.get(nodeId)
    if (!existing || existing.status === 'revoked' || existing.nodeTokenVerifier !== verifier) return false
    this.nodes.set(nodeId, { ...existing, status: 'offline', inFlight: 0, lastSeenAt: now })
    return true
  }

  async revokeNode(nodeId: string, now: number): Promise<NodeRecord | undefined> {
    const node = this.nodes.get(nodeId)
    if (!node) return
    const { nodeTokenVerifier, upstreamTokenVerifier, ...nodeWithoutCredentials } = node
    void nodeTokenVerifier
    void upstreamTokenVerifier
    const revoked = { ...nodeWithoutCredentials, status: 'revoked' as const, failurePenaltyUntil: now + 31536000000 }
    this.nodes.set(nodeId, revoked)
    return revoked
  }

  async deleteNode(nodeId: string): Promise<void> {
    this.nodes.delete(nodeId)
  }

  async getToken(kind: CredentialKind, id: string): Promise<TokenRecord | undefined> {
    return this.tokens.find((token) => token.kind === kind && token.id === id)
  }

  async putToken(token: TokenRecord): Promise<void> {
    const index = this.tokens.findIndex((item) => item.kind === token.kind && item.id === token.id)
    if (index >= 0) this.tokens[index] = token
    else this.tokens.push(token)
  }

  async revokeToken(kind: CredentialKind, id: string, _now: number): Promise<void> {
    const index = this.tokens.findIndex((token) => token.kind === kind && token.id === id)
    if (index >= 0) this.tokens[index] = { ...this.tokens[index]!, active: false }
  }

  async listTokens(kind?: CredentialKind): Promise<readonly TokenRecord[]> {
    return kind ? this.tokens.filter((token) => token.kind === kind) : [...this.tokens]
  }

  async putMeshStateIfCurrent(profileId: string, value: EncryptedEnvelope, expected: EncryptedEnvelope | undefined, reporter?: MeshStateReporter, pruneAudit: readonly AuditEvent[] = []): Promise<boolean> {
    const key = `mesh_state:${profileId}`
    if (JSON.stringify(this.config.get(key)) !== JSON.stringify(expected)) return false
    if (reporter) {
      const node = this.nodes.get(reporter.id)
      if (!node || node.status === 'revoked' || node.deactivated === true || node.runtime !== 'meshllm' ||
        (reporter.legacyCredential && !this.legacyCredentialCurrent(reporter.legacyCredential, node.id, reporter.lastSeenAt)) ||
        node.lastSeenAt !== reporter.lastSeenAt || node.nodeTokenVerifier !== reporter.nodeTokenVerifier ||
        node[membershipGeneration] !== reporter[membershipGeneration] || nodeMeshId(node) !== reporter.meshId || !node.activeProfileIds.includes(profileId)) return false
    }
    this.audit.push(...pruneAudit)
    this.config.set(key, value)
    return true
  }

  async putConfig(key: string, value: unknown): Promise<void> {
    this.config.set(key, value)
  }

  async putConfigsWithAudit(entries: readonly (readonly [string, unknown])[], audit: AuditEvent): Promise<void> {
    for (const [key, value] of entries) this.config.set(key, value)
    this.audit.push(audit)
  }

  async getConfig<T>(key: string): Promise<T | undefined> {
    return this.config.get(key) as T | undefined
  }

  async appendAudit(event: AuditEvent): Promise<void> {
    this.audit.push(event)
  }

  async listAudit(limit: number): Promise<readonly AuditEvent[]> {
    return this.audit.slice(-limit)
  }

  async listEventsSince(sinceMs: number, sinceId: string, types: readonly string[] | undefined, limit: number): Promise<readonly AuditEvent[]> {
    const churn = new Set<string>(OPERATIONAL_EVENT_CHURN_TYPES)
    return [...this.audit]
      .filter((event) => (sinceId ? (event.at > sinceMs || (event.at === sinceMs && event.id > sinceId)) : event.at > sinceMs) && !churn.has(event.type) && (!types || types.includes(event.type)))
      .sort((a, b) => a.at - b.at || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
      .slice(0, limit)
  }
}

export interface AccessTestKey {
  readonly privateKey: CryptoKey
  readonly jwk: JsonWebKey & { readonly kid: string }
}

/** Real RS256 keypair for Access-JWT behavioral tests. */
export async function accessTestKey(kid: string): Promise<AccessTestKey> {
  const pair = await crypto.subtle.generateKey(
    { name: 'RSASSA-PKCS1-v1_5', modulusLength: 2048, publicExponent: new Uint8Array([1, 0, 1]), hash: 'SHA-256' },
    true,
    ['sign', 'verify']
  ) as CryptoKeyPair
  const exported = await crypto.subtle.exportKey('jwk', pair.publicKey) as JsonWebKey
  return { privateKey: pair.privateKey, jwk: { ...exported, kid } }
}

export async function signAccessJwt(key: AccessTestKey, payload: Record<string, unknown>): Promise<string> {
  const encode = (value: unknown): string => accessBase64Url(new TextEncoder().encode(JSON.stringify(value)))
  const signingInput = `${encode({ alg: 'RS256', kid: key.jwk.kid })}.${encode(payload)}`
  const signature = await crypto.subtle.sign('RSASSA-PKCS1-v1_5', key.privateKey, new TextEncoder().encode(signingInput))
  return `${signingInput}.${accessBase64Url(new Uint8Array(signature))}`
}

export function accessJwksFetcher(keys: readonly JsonWebKey[], calls: string[] = []): typeof fetch {
  return (async (input: RequestInfo | URL) => {
    calls.push(new Request(input).url)
    return Response.json({ keys })
  }) as typeof fetch
}

function accessBase64Url(bytes: Uint8Array): string {
  let binary = ''
  for (const byte of bytes) binary += String.fromCharCode(byte)
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export function nodeFixture(overrides: Partial<NodeRecord> = {}): NodeRecord {
  return {
    id: 'node-a',
    displayName: 'Node A',
    meshIp: '100.64.1.10',
    inferencePort: 8080,
    localDashboardPort: 17777,
    status: 'online',
    publicModels: ['codeflare-mesh'],
    activeProfileIds: ['mesh-smoke-qwen25-1.5b'],
    capacity: 2,
    inFlight: 0,
    lastSeenAt: 1_700_000_000_000,
    runtime: 'meshllm',
    runtimeModel: 'unsloth/Qwen2.5-Coder-1.5B-Instruct-GGUF:Q4_K_M',
    metrics: {
      runtimeState: 'ready',
      loadedModel: 'unsloth/Qwen2.5-Coder-1.5B-Instruct-GGUF:Q4_K_M',
      activeRequests: 0,
      apiReady: true,
      readyModels: ['unsloth/Qwen2.5-Coder-1.5B-Instruct-GGUF:Q4_K_M']
    },
    ...overrides
  }
}
