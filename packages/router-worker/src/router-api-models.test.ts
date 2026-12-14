/**
 * control-plane API: model catalogue and configuration.
 *
 * One slice of the control-plane suite; shared fixtures live in
 * `./router-test-support`.
 */
import { addApiModelId, apiAddModel, apiDeleteModel, bearer, mintKey, routerFixture, seedLegacyDefaults } from './router-test-support'
import { describe, expect, it } from 'vitest'

describe('control-plane API: model catalogue and configuration', () => {
  const adminAddModel = (router: (request: Request) => Promise<Response>, ref: string, mode = 'single', token = 'admin-secret') =>
    router(new Request('https://router.test/admin/profiles/add', { method: 'POST', headers: { ...bearer(token), 'content-type': 'application/json' }, body: JSON.stringify({ modelRef: ref, mode }) }))

  const adminDeleteModel = (router: (request: Request) => Promise<Response>, profileId: string, token = 'admin-secret') =>
    router(new Request('https://router.test/admin/profiles/delete', { method: 'POST', headers: { ...bearer(token), 'content-type': 'application/json' }, body: JSON.stringify({ profileId }) }))

  it('REQ-API-005 lists models as projections with callable names', async () => {
    const { router, store } = routerFixture()
    await seedLegacyDefaults(store)
    const key = await mintKey(router)
    const res = await router(new Request('https://router.test/api/v1/models', { headers: bearer(key.token) }))
    expect(res.status).toBe(200)
    const body = await res.json() as { models: Array<{ id: string; callableNames: string[]; displayName: string; maxVramGb: number; split: boolean }> }
    const model = body.models.find((entry) => entry.id === 'mesh-default-qwen36-35b')
    expect(model?.displayName).toBe('Qwen3.6 35B')
    expect(model?.callableNames).toContain('codeflare-mesh')
    // The projection always carries a numeric VRAM budget (0 = no cap) so machine callers can read it.
    expect(typeof model?.maxVramGb).toBe('number')
    // The split serving flag is projected so automation can read back which models run multi-machine.
    expect(model?.split).toBe(false)
  })

  it('REQ-API-007 adds a single-machine model as an inactive projection', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const res = await apiAddModel(router, key.token, 'unsloth/Qwen3-14B-GGUF:Q4_K_M', 'single')
    expect(res.status).toBe(201)
    const body = await res.json() as { model: { id: string; active: boolean; callableNames: string[]; modelRef: string } }
    expect(body.model.active).toBe(false)
    expect(body.model.callableNames).toContain('codeflare-mesh')
    expect(body.model.modelRef).toBe('unsloth/Qwen3-14B-GGUF:Q4_K_M')
    expect((await store.listProfiles()).some((profile) => profile.id === body.model.id && !profile.meshllm!.split)).toBe(true)
  })

  it('REQ-API-007 adds a direct llama.cpp single model as an inactive projection', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const res = await apiAddModel(router, key.token, 'unsloth/Qwen3-14B-GGUF:Q4_K_M', 'single', 'llamacpp')
    expect(res.status).toBe(201)
    const body = await res.json() as { model: { id: string; runtime: string; tunables: unknown; llamacpp?: { cachePrompt: boolean; cacheReuse: number; parallel: number; gpuLayers?: string; cacheTypeK?: string; cacheTypeV?: string; batch?: number; ubatch?: number; maxOutputTokens?: number; reasoning?: { enabled?: boolean; format?: string; budget?: number } } } }
    const created = (await store.listProfiles()).find((profile) => profile.id === body.model.id)

    expect(body.model.runtime).toBe('llamacpp')
    expect(body.model.tunables).toBeNull()
    expect(body.model.llamacpp).toMatchObject({ cachePrompt: true, cacheReuse: 256, parallel: -1, kvUnified: true, gpuLayers: '99', cacheTypeK: 'q4_0', cacheTypeV: 'q4_0', batch: 8192, ubatch: 2048, maxOutputTokens: 16384, reasoning: { enabled: true, format: 'deepseek', budget: 8192 } })
    expect(created).toMatchObject({ runtime: 'llamacpp', sourceMode: 'llamacpp-hf', active: false })
  })

  it('REQ-API-007 rejects direct llama.cpp split model onboarding', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const res = await apiAddModel(router, key.token, 'unsloth/Qwen3-14B-GGUF:Q4_K_M', 'split', 'llamacpp')

    expect(res.status).toBe(400)
    expect(await res.json()).toMatchObject({ error: 'split_requires_meshllm' })
    expect((await store.listProfiles()).some((profile) => profile.runtime === 'llamacpp')).toBe(false)
  })

  it('REQ-API-007 adds a direct vLLM single model as an inactive projection', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const res = await apiAddModel(router, key.token, 'Qwen/Qwen3.8-27B-FP8', 'single', 'vllm')
    expect(res.status).toBe(201)
    const body = await res.json() as { model: { id: string; runtime: string; tunables: unknown; modelRef: string; vllm?: { hfRepo: string; bindPort: number; contextWindow: number } } }
    const created = (await store.listProfiles()).find((profile) => profile.id === body.model.id)

    expect(body.model.runtime).toBe('vllm')
    expect(body.model.tunables).toBeNull()
    expect(body.model.modelRef).toBe('Qwen/Qwen3.8-27B-FP8')
    // Tunables start unset so vLLM's model-derived defaults rule; context 0 = Auto.
    expect(body.model.vllm).toMatchObject({ hfRepo: 'Qwen/Qwen3.8-27B-FP8', contextWindow: 0 })
    expect(created).toMatchObject({ runtime: 'vllm', sourceMode: 'vllm-hf', active: false })
  })

  it('REQ-API-007 rejects direct vLLM split model onboarding', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const res = await apiAddModel(router, key.token, 'Qwen/Qwen3.8-27B-FP8', 'split', 'vllm')

    expect(res.status).toBe(400)
    expect(await res.json()).toMatchObject({ error: 'split_requires_meshllm' })
    expect((await store.listProfiles()).some((profile) => profile.runtime === 'vllm')).toBe(false)
  })

  it('REQ-API-007 REQ-RUN-021 refuses a :quant reference for a vLLM model at creation', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    // A :quant tag names a GGUF file vLLM does not load in-tree: refused at the
    // automation door exactly as at the console add path.
    const res = await apiAddModel(router, key.token, 'unsloth/Qwen3.8-27B-GGUF:UD-Q3_K_XL', 'single', 'vllm')
    expect(res.status).toBe(400)
    expect(await res.json()).toMatchObject({ error: 'invalid_model_ref' })
    expect((await store.listProfiles()).some((profile) => profile.runtime === 'vllm')).toBe(false)
  })

  it('REQ-API-005 REQ-RUN-017 duplicates a vLLM model with its settings on a fresh bind port', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const add = await apiAddModel(router, key.token, 'Qwen/Qwen3.8-27B-FP8', 'single', 'vllm')
    const source = (await add.json() as { model: { id: string; vllm: { bindPort: number } } }).model

    const res = await router(new Request(`https://router.test/api/v1/models/${source.id}/duplicate`, { method: 'POST', headers: bearer(key.token) }))
    expect(res.status).toBe(201)
    const body = await res.json() as { model: { id: string; runtime: string; active: boolean; vllm?: { hfRepo: string; bindPort: number } } }
    expect(body.model.id).not.toBe(source.id)
    expect(body.model.runtime).toBe('vllm')
    expect(body.model.active).toBe(false)
    expect(body.model.vllm?.hfRepo).toBe('Qwen/Qwen3.8-27B-FP8')
    // The copy must never share the source's node port, or both runtimes would
    // collide when scheduled onto the same machine.
    expect(body.model.vllm?.bindPort).toBeGreaterThan(source.vllm.bindPort)
    expect((await store.listProfiles()).find((profile) => profile.id === body.model.id)?.runtime).toBe('vllm')
  })

  it('REQ-RUN-013 refuses a quant tag that resolves no file at creation', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    // The trailing-dot tag that once took codeflare-mesh down fleet-wide is refused
    // at the door, from the automation API and the console add path alike.
    const res = await apiAddModel(router, key.token, 'unsloth/Qwen3-14B-GGUF:UD-Q3_K_XL.', 'single', 'llamacpp')
    expect(res.status).toBe(400)
    expect(await res.json()).toMatchObject({ error: 'invalid_quant_tag' })
    expect((await store.listProfiles()).some((profile) => profile.runtime === 'llamacpp')).toBe(false)

    const consoleAdd = await router(new Request('https://router.test/admin/profiles/add', {
      method: 'POST',
      headers: { ...bearer('admin-secret'), 'content-type': 'application/json' },
      body: JSON.stringify({ modelRef: 'unsloth/Qwen3-14B-GGUF:UD-Q3_K_XL.', mode: 'single', runtime: 'llamacpp' })
    }))
    expect(consoleAdd.status).toBe(400)
    expect(await consoleAdd.json()).toMatchObject({ error: 'invalid_quant_tag' })
    expect((await store.listProfiles()).some((profile) => profile.runtime === 'llamacpp')).toBe(false)
  })

  it('REQ-API-007 adds a split model with split serving enabled', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const ref = 'hf://meshllm/Qwen3-14B-UD-Q4_K_XL-layers@abc123'
    const res = await apiAddModel(router, key.token, ref, 'split')
    expect(res.status).toBe(201)
    const body = await res.json() as { model: { split: boolean } }
    expect(body.model.split).toBe(true)
    const created = (await store.listProfiles()).find((profile) => profile.upstreamModel === ref)
    expect(created?.meshllm!.split).toBe(true)
    expect(created?.active).toBe(false)
  })

  it('REQ-API-007 rejects a blank model reference', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const res = await apiAddModel(router, key.token, '  ', 'single')
    expect(res.status).toBe(400)
    expect((await store.listProfiles()).some((profile) => profile.id.startsWith('custom-'))).toBe(false)
  })

  it('REQ-API-007 refuses a duplicate model without overwriting', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const first = await apiAddModel(router, key.token, 'unsloth/Qwen3-14B-GGUF:Q4_K_M', 'single')
    expect(first.status).toBe(201)
    const firstId = (await first.json() as { model: { id: string } }).model.id
    const second = await apiAddModel(router, key.token, 'unsloth/Qwen3-14B-GGUF:Q4_K_M', 'single')
    expect(second.status).toBe(409)
    expect((await store.listProfiles()).filter((profile) => profile.id === firstId).length).toBe(1)
  })

  it('REQ-API-008 REQ-RUN-012 deletes a custom inactive model over the API', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const id = await addApiModelId(router, key.token)
    const res = await apiDeleteModel(router, key.token, id)
    expect(res.status).toBe(200)
    expect(await res.json()).toMatchObject({ ok: true, id })
    expect((await store.listProfiles()).some((profile) => profile.id === id)).toBe(false)
  })

  it('REQ-API-008 REQ-RUN-012 refuses deleting the active model', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    const id = await addApiModelId(router, key.token)
    await router(new Request('https://router.test/api/v1/models/' + id + '/enable', { method: 'POST', headers: bearer(key.token) }))
    const res = await apiDeleteModel(router, key.token, id)
    expect(res.status).toBe(409)
    expect((await res.json() as { error: string }).error).toBe('model_active')
    expect((await store.listProfiles()).some((profile) => profile.id === id)).toBe(true)
  })

  it('REQ-API-008 REQ-RUN-012 deletes the switched-off starter like any other model and it never re-seeds', async () => {
    const { router, store } = routerFixture()
    const key = await mintKey(router)
    // The seeded starter is active; switching it off makes it deletable (REQ-RUN-012).
    await router(new Request('https://router.test/api/v1/models/mesh-smoke-qwen25-1.5b/disable', { method: 'POST', headers: bearer(key.token) }))
    const res = await apiDeleteModel(router, key.token, 'mesh-smoke-qwen25-1.5b')
    expect(res.status).toBe(200)
    expect((await store.listProfiles()).some((profile) => profile.id === 'mesh-smoke-qwen25-1.5b')).toBe(false)
    // Seed-once: another request cycle must not resurrect the deleted starter (REQ-RUN-002).
    await router(new Request('https://router.test/health'))
    expect((await store.listProfiles()).some((profile) => profile.id === 'mesh-smoke-qwen25-1.5b')).toBe(false)
  })

  it('REQ-API-008 REQ-RUN-012 returns 404 deleting an unknown model', async () => {
    const { router } = routerFixture()
    const key = await mintKey(router)
    const res = await apiDeleteModel(router, key.token, 'custom-does-not-exist')
    expect(res.status).toBe(404)
  })

  it('REQ-ADM-026 deletes a custom model from the console', async () => {
    const { router, store } = routerFixture()
    const added = await (await adminAddModel(router, 'unsloth/Qwen3-14B-GGUF:Q4_K_M')).json() as { profileId: string }
    const res = await adminDeleteModel(router, added.profileId)
    expect(res.status).toBe(200)
    expect(await res.json()).toMatchObject({ ok: true, profileId: added.profileId })
    expect((await store.listProfiles()).some((profile) => profile.id === added.profileId)).toBe(false)
  })

  it('REQ-ADM-026 refuses console deletion only while the model is active', async () => {
    const { router, store } = routerFixture()
    const res = await adminDeleteModel(router, 'mesh-smoke-qwen25-1.5b')
    expect(res.status).toBe(409)
    expect((await res.json() as { error: string }).error).toBe('model_active')
    expect((await store.listProfiles()).some((profile) => profile.id === 'mesh-smoke-qwen25-1.5b')).toBe(true)
  })

  it('REQ-ADM-026 refuses console model deletion without an admin credential', async () => {
    const { router } = routerFixture()
    const res = await adminDeleteModel(router, 'custom-anything', 'not-admin')
    expect(res.status).toBe(401)
  })

  it('REQ-API-005 configures a model context window and rejects invalid input', async () => {
    const { router, store } = routerFixture()
    await seedLegacyDefaults(store)
    const key = await mintKey(router)
    const headers = { ...bearer(key.token), 'content-type': 'application/json' }
    const ok = await router(new Request('https://router.test/api/v1/models/mesh-default-qwen36-35b', { method: 'POST', headers, body: JSON.stringify({ contextWindow: 8192 }) }))
    expect(ok.status).toBe(200)
    expect((await store.listProfiles()).find((profile) => profile.id === 'mesh-default-qwen36-35b')?.contextWindow).toBe(8192)
    // A VRAM budget is accepted, stored, and echoed in the returned projection; a negative budget is rejected.
    const vram = await router(new Request('https://router.test/api/v1/models/mesh-default-qwen36-35b', { method: 'POST', headers, body: JSON.stringify({ maxVramGb: 16 }) }))
    expect(vram.status).toBe(200)
    expect((await vram.json() as { model: { maxVramGb: number } }).model.maxVramGb).toBe(16)
    expect((await store.listProfiles()).find((profile) => profile.id === 'mesh-default-qwen36-35b')?.meshllm!.maxVramGb).toBe(16)
    expect((await router(new Request('https://router.test/api/v1/models/mesh-default-qwen36-35b', { method: 'POST', headers, body: JSON.stringify({ maxVramGb: -5 }) }))).status).toBe(400)
    // Context window 0 = Auto is accepted; a negative context is rejected.
    const autoCtx = await router(new Request('https://router.test/api/v1/models/mesh-default-qwen36-35b', { method: 'POST', headers, body: JSON.stringify({ contextWindow: 0 }) }))
    expect(autoCtx.status).toBe(200)
    const bad = await router(new Request('https://router.test/api/v1/models/mesh-default-qwen36-35b', { method: 'POST', headers, body: JSON.stringify({ contextWindow: -1 }) }))
    expect(bad.status).toBe(400)
    const missing = await router(new Request('https://router.test/api/v1/models/ghost', { method: 'POST', headers, body: JSON.stringify({ contextWindow: 8192 }) }))
    expect(missing.status).toBe(404)
  })

  it('REQ-API-005 enables a model and switches off another with the same callable name', async () => {
    const { router, store } = routerFixture()
    await seedLegacyDefaults(store)
    const key = await mintKey(router)
    const res = await router(new Request('https://router.test/api/v1/models/mesh-split-qwen36-35b/enable', { method: 'POST', headers: bearer(key.token) }))
    expect(res.status).toBe(200)
    const body = await res.json() as { activated: string; deactivated: string[] }
    expect(body.activated).toBe('mesh-split-qwen36-35b')
    // Single-active: enabling split switches off the seeded active model (smoke), not the already-inactive 35B.
    expect(body.deactivated).toContain('mesh-smoke-qwen25-1.5b')
    const profiles = await store.listProfiles()
    expect(profiles.find((profile) => profile.id === 'mesh-split-qwen36-35b')?.active).toBe(true)
    expect(profiles.find((profile) => profile.id === 'mesh-default-qwen36-35b')?.active).toBe(false)
  })

  it('REQ-API-005 disables a model by dropping its traffic to zero', async () => {
    const { router, store } = routerFixture()
    await seedLegacyDefaults(store)
    const key = await mintKey(router)
    const res = await router(new Request('https://router.test/api/v1/models/mesh-default-qwen36-35b/disable', { method: 'POST', headers: bearer(key.token) }))
    expect(res.status).toBe(200)
    const profile = (await store.listProfiles()).find((entry) => entry.id === 'mesh-default-qwen36-35b')
    expect(profile?.rolloutPercent).toBe(0)
    expect(profile?.active).toBe(false)
  })

})

describe.each(['API', 'console'] as const)('Strata model mutations through the %s', (surface) => {
  const modelRef = 'qwen4-35b-a3b:UD-IQ4_XS'
  const defaults = {
    modelRef, contextWindow: 327680, parallel: 1, kv: 'int8', kvStreaming: true,
    kvResident: 32768, vramReserveMib: 3072, expertCache: 'auto', pleIO: 'ram',
    prefill: 1024, conversationCacheMib: 4096, conversationCacheMinFreeMib: 12288, drafting: 'auto'
  }
  async function setup() {
    let hubCommit = 'a'.repeat(40)
    let pendingLookup: (() => Promise<Response>) | undefined
    const hubRequests: string[] = []
    const { router, store } = routerFixture({ strataHubFetcher: async (target) => {
      hubRequests.push(String(target))
      const pending = pendingLookup
      pendingLookup = undefined
      return pending ? pending() : Response.json({ sha: hubCommit })
    } })
    const pauseHub = () => {
      let started!: () => void
      let respond!: (response: Response) => void
      const entered = new Promise<void>((resolve) => { started = resolve })
      const response = new Promise<Response>((resolve) => { respond = resolve })
      pendingLookup = () => { started(); return response }
      return { entered, release: (sha: string) => respond(Response.json({ sha })) }
    }
    const { token } = await mintKey(router)
    const post = (path: string, body: unknown, credential: string) => router(new Request(`https://router.test${path}`, {
      method: 'POST', headers: { ...bearer(credential), 'content-type': 'application/json' }, body: JSON.stringify(body)
    }))
    const mutate = (apiPath: string, adminPath: string, body: unknown) => surface === 'API'
      ? post(apiPath, body, token)
      : post(adminPath, body, 'admin-secret')
    const add = (body: Record<string, unknown> = {}) => mutate('/api/v1/models', '/admin/profiles/add', {
      runtime: 'strata', mode: 'single', modelRef, name: 'Strata Qwen4', ...body
    })
    const config = (id: string, body: Record<string, unknown>) =>
      mutate(`/api/v1/models/${id}`, '/admin/profiles/config', { profileId: id, ...body })
    const list = async () => {
      const response = await router(new Request('https://router.test/api/v1/models', { headers: bearer(token) }))
      expect(response.status).toBe(200)
      return (await response.json() as { models: Array<{ id: string; runtime: string; callableNames: string[]; strata?: { bindPort: number } }> }).models
    }
    const create = async (body?: Record<string, unknown>) => {
      const response = await add(body)
      expect(response.status).toBe(201)
      return (await response.json() as { model: { id: string } }).model
    }
    const remove = (id: string) => surface === 'API'
      ? apiDeleteModel(router, token, id)
      : post('/admin/profiles/delete', { profileId: id }, 'admin-secret')
    return { add, config, list, create, mutate, remove, hubRequests, pauseHub, store, moveHubRef: (commit: string) => { hubCommit = commit } }
  }

  it('REQ-RUN-026: pins a mutable Hub revision once and preserves the exact commit across unrelated edits', async () => {
    const { create, config, list, hubRequests, moveHubRef } = await setup()
    const ref = 'owner/Qwen4-35B-A3B-GGUF:IQ4_XS'
    const model = await create({ modelRef: ref })
    expect(model).toMatchObject({ strata: { resolvedRevision: 'a'.repeat(40) } })
    expect(hubRequests).toEqual(['https://huggingface.co/api/models/owner/Qwen4-35B-A3B-GGUF/revision/main'])
    moveHubRef('b'.repeat(40))
    expect((await config(model.id, { name: 'Same source' })).status).toBe(200)
    expect((await list()).find((entry) => entry.id === model.id)).toMatchObject({ strata: { resolvedRevision: 'a'.repeat(40) } })
    for (const revision of ['main', null]) {
      expect((await config(model.id, { strata: { revision } })).status).toBe(200)
      expect((await list()).find((entry) => entry.id === model.id)).toMatchObject({ strata: { resolvedRevision: 'a'.repeat(40) } })
    }
    expect((await config(model.id, { strata: { revision: 'Release/V1.3' } })).status).toBe(200)
    expect(hubRequests.at(-1)).toBe('https://huggingface.co/api/models/owner/Qwen4-35B-A3B-GGUF/revision/Release%2FV1.3')
    expect((await list()).find((entry) => entry.id === model.id)).toMatchObject({ strata: { revision: 'Release/V1.3', resolvedRevision: 'b'.repeat(40) } })
  })

  it('REQ-RUN-026: a delayed custom add cannot replace the first committed profile', async () => {
    const { add, create, list, pauseHub, store } = await setup()
    const modelRef = 'owner/Qwen4-35B-A3B-GGUF:IQ4_XS'
    const lookup = pauseHub()
    const delayed = add({ modelRef, name: 'Delayed' })
    await lookup.entered
    const winner = await create({ modelRef, name: 'Winner' })
    lookup.release('b'.repeat(40))
    const refused = await delayed
    expect(refused.status).toBe(409)
    expect(await refused.json()).toMatchObject({ error: 'duplicate_profile', profileId: winner.id })
    expect((await list()).find((entry) => entry.id === winner.id)).toMatchObject({ displayName: 'Winner', strata: { resolvedRevision: 'a'.repeat(40) } })
    expect(store.audit.filter((event) => event.type === 'profile_added' && event.target === winner.id)).toHaveLength(1)
  })

  it('REQ-RUN-026: a delayed custom edit cannot overwrite a committed edit or restore a deleted profile', async () => {
    const { create, config, list, remove, pauseHub, store } = await setup()
    const model = await create({ modelRef: 'owner/Qwen4-35B-A3B-GGUF:IQ4_XS' })
    const lookup = pauseHub()
    const delayed = config(model.id, { name: 'Delayed', strata: { revision: 'v2' } })
    await lookup.entered
    expect((await config(model.id, { name: 'Winner', strata: { revision: 'c'.repeat(40) } })).status).toBe(200)
    lookup.release('b'.repeat(40))
    const refused = await delayed
    expect(refused.status).toBe(409)
    expect(await refused.json()).toMatchObject({ error: 'profile_changed' })
    expect((await list()).find((entry) => entry.id === model.id)).toMatchObject({ displayName: 'Winner', strata: { resolvedRevision: 'c'.repeat(40) } })

    const removalLookup = pauseHub()
    const afterRemoval = config(model.id, { strata: { revision: 'v3' } })
    await removalLookup.entered
    const removed = await remove(model.id)
    removalLookup.release('d'.repeat(40))
    expect(removed.status).toBe(200)
    expect((await afterRemoval).status).toBe(409)
    expect((await list()).some((entry) => entry.id === model.id)).toBe(false)
    expect(store.audit.filter((event) => event.type === 'profile_configured' && event.target === model.id)).toHaveLength(1)
  })

  it('REQ-RUN-026: rejects a delayed edit after an identical delete and recreate', async () => {
    const { create, config, list, remove, pauseHub, store } = await setup()
    const body = { modelRef: 'owner/Recreated-GGUF:IQ4_XS' }
    const original = await create(body)
    const lookup = pauseHub()
    const delayed = config(original.id, { name: 'Stale edit', strata: { revision: 'v2' } })
    await lookup.entered
    expect((await remove(original.id)).status).toBe(200)
    expect(await create(body)).toEqual(original)
    lookup.release('b'.repeat(40))
    const refused = await delayed
    expect(refused.status).toBe(409)
    expect(await refused.json()).toMatchObject({ error: 'profile_changed' })
    expect((await list()).find((entry) => entry.id === original.id)).toEqual(original)
    expect(store.audit.filter((event) => event.type === 'profile_configured' && event.target === original.id)).toHaveLength(0)
  })

  it('REQ-RUN-026: distinct delayed adds cannot commit the same automatic bind port', async () => {
    const { add, create, list, pauseHub, store } = await setup()
    const lookup = pauseHub()
    const delayed = add({ modelRef: 'owner/Delayed-GGUF:IQ4_XS' })
    await lookup.entered
    const winner = await create({ modelRef: 'owner/Winner-GGUF:IQ4_XS' })
    lookup.release('b'.repeat(40))
    const refused = await delayed
    expect(refused.status).toBe(409)
    expect(await refused.json()).toMatchObject({ error: 'profile_changed' })
    expect((await list()).filter((entry) => entry.runtime === 'strata')).toEqual([winner])
    expect(store.audit.filter((event) => event.type === 'profile_added').map((event) => event.target)).toEqual([winner.id])
  })

  it('REQ-RUN-026 REQ-ADM-027: overlapping edits in distinct meshes cannot claim the same callable name', async () => {
    const { create, config, list, mutate, pauseHub, store } = await setup()
    await store.putConfig('meshes', [{ name: 'Development', createdAt: 1 }])
    const first = await create({ modelRef: 'owner/First-GGUF:IQ4_XS' })
    const second = await create({ modelRef: 'owner/Second-GGUF:IQ4_XS', meshId: 'development' })
    for (const { id } of [first, second]) {
      expect((await mutate(`/api/v1/models/${id}/enable`, '/admin/profiles/activate', { profileId: id })).status).toBe(200)
    }
    const lookup = pauseHub()
    const delayed = config(first.id, { callName: 'racing-alias', strata: { revision: 'v2' } })
    await lookup.entered
    expect((await config(second.id, { callName: 'racing-alias' })).status).toBe(200)
    lookup.release('b'.repeat(40))
    const refused = await delayed
    expect(refused.status).toBe(409)
    expect(await refused.json()).toMatchObject({ error: 'profile_changed' })
    const models = await list()
    expect(models.find((entry) => entry.id === first.id)).toMatchObject({ ...first, active: true, rolloutPercent: 100 })
    expect(models.find((entry) => entry.id === second.id)).toMatchObject({ active: true, callableNames: ['codeflare-mesh-development', 'racing-alias'] })
    expect(store.audit.filter((event) => event.type === 'profile_configured').map((event) => event.target)).toEqual([second.id])
  })

  it('REQ-RUN-026 REQ-API-005: overlapping duplicates cannot replace an already committed Strata copy', async () => {
    const { create, config, list, mutate, store } = await setup()
    const source = await create({ modelRef: 'owner/Copy-GGUF:IQ4_XS' })
    const duplicate = () => mutate(`/api/v1/models/${source.id}/duplicate`, '/admin/profiles/duplicate', { profileId: source.id })
    const read = store.listProfiles.bind(store)
    let entered!: () => void
    let release!: () => void
    const reading = new Promise<void>((resolve) => { entered = resolve })
    const resume = new Promise<void>((resolve) => { release = resolve })
    store.listProfiles = async () => {
      store.listProfiles = read
      const snapshot = await read()
      entered()
      await resume
      return snapshot
    }
    const delayed = duplicate()
    await reading
    const winner = await duplicate()
    expect(winner.status).toBe(201)
    const { profileId: copyId } = await winner.json() as { profileId: string }
    expect((await config(copyId, { name: 'Committed copy' })).status).toBe(200)
    release()
    const refused = await delayed
    expect(refused.status).toBe(409)
    expect(await refused.json()).toMatchObject({ error: 'duplicate_profile', profileId: copyId })
    expect((await list()).find((entry) => entry.id === copyId)).toMatchObject({ displayName: 'Committed copy' })
    expect(store.audit.filter((event) => event.type === 'model_duplicated').map((event) => event.target)).toEqual([copyId])
  })

  it('REQ-RUN-026: does not save a custom profile when the provider cannot pin its revision', async () => {
    const { add, list, moveHubRef } = await setup()
    moveHubRef('not-an-immutable-commit')
    const response = await add({ modelRef: 'owner/Qwen4-35B-A3B-GGUF:IQ4_XS' })
    expect(response.status).toBe(502)
    expect(await response.json()).toMatchObject({ error: 'strata_revision_unavailable' })
    expect((await list()).map((model) => model.runtime)).not.toContain('strata')
  })

  it('REQ-RUN-026: preserves compatible saved context and prefill equal to previous defaults on a format change', async () => {
    const { create, config } = await setup()
    const model = await create({ strata: { contextWindow: 327680, prefill: 1024 } })
    const switched = await config(model.id, { modelRef: 'qwen4-35b-a3b:Compact' })
    expect(switched.status).toBe(200)
    expect(await switched.json()).toMatchObject({ model: { contextWindow: 327680, strata: { prefill: 1024 } } })
    const reset = await config(model.id, { strata: { contextWindow: null, prefill: null } })
    expect(reset.status).toBe(200)
    const { model: restored } = await reset.json() as { model: { contextWindow: number; strata: { prefill?: number } } }
    expect(restored.contextWindow).toBe(0)
    expect(restored.strata).toHaveProperty('prefill', 1024)
  })

  it('REQ-RUN-026: creates an inactive single-machine profile and returns the resolved Qwen4 GGUF defaults', async () => {
    const { create, list } = await setup()
    const model = await create()
    expect(model).toMatchObject({
      runtime: 'strata', displayName: 'Strata Qwen4', modelRef, split: false, active: false, rolloutPercent: 0,
      meshId: 'default', contextWindow: 327680, callableNames: expect.arrayContaining(['codeflare-mesh']),
      strata: { ...defaults, bindPort: expect.any(Number) }
    })
    const models = await list()
    expect(models.find((entry) => entry.id === model.id)).toEqual(model)
    expect(models.find((entry) => entry.runtime === 'meshllm')).not.toHaveProperty('strata')
  })

  it('REQ-RUN-026: rejects a fixed context below 262,144 on create and accepts the floor', async () => {
    const { add, create, list } = await setup()
    const rejected = await add({ strata: { contextWindow: 262143 } })
    expect(rejected.status).toBe(400)
    expect(await rejected.json()).toMatchObject({ error: 'invalid_contextWindow' })
    expect((await list()).map((model) => model.runtime)).not.toContain('strata')
    expect(await create({ strata: { contextWindow: 262144 } })).toMatchObject({
      contextWindow: 262144, strata: { contextWindow: 262144 }
    })
  })

  it.each([
    ['the shared context field', { contextWindow: 262143 }],
    ['the Strata settings block', { strata: { contextWindow: 262143 } }]
  ] as const)('REQ-RUN-026: rejects a below-floor edit through %s without changing the saved model', async (_label, patch) => {
    const { create, config, list } = await setup()
    const model = await create()
    const rejected = await config(model.id, { name: 'Do not commit', ...patch })
    expect(rejected.status).toBe(400)
    expect(await rejected.json()).toMatchObject({ error: 'invalid_contextWindow' })
    expect((await list()).find((entry) => entry.id === model.id)).toEqual(model)
  })

  it('REQ-RUN-026: rejects a conflicting Strata context reset and accepts matching nulls', async () => {
    const { create, config, list } = await setup()
    const model = await create({ strata: { contextWindow: 262144 } })
    const rejected = await config(model.id, { contextWindow: null, strata: { contextWindow: 327680 } })
    expect(rejected.status).toBe(400)
    expect(await rejected.json()).toMatchObject({ error: 'invalid_contextWindow' })
    expect((await list()).find((entry) => entry.id === model.id)).toEqual(model)

    const reset = await config(model.id, { contextWindow: null, strata: { contextWindow: null } })
    expect(reset.status).toBe(200)
    expect(await reset.json()).toMatchObject({ model: { contextWindow: 327680, strata: { contextWindow: 327680 } } })
    expect((await list()).find((entry) => entry.id === model.id)).toMatchObject({
      contextWindow: 327680, strata: { contextWindow: 327680 }
    })
  })

  it('REQ-RUN-029: new native Compact profiles default to int8 and explicit KV choices survive edits', async () => {
    const { create, config, store } = await setup()
    const model = await create({ modelRef: 'qwen4-35b-a3b:Compact' })
    expect(model).toMatchObject({ strata: { kv: 'int8' } })
    const override = await config(model.id, { strata: { kv: 'q4_0' } })
    expect(override.status).toBe(200)
    const edit = await config(model.id, { strata: { parallel: 4 } })
    expect(edit.status).toBe(200)
    expect(await edit.json()).toMatchObject({ model: { strata: { kv: 'q4_0', parallel: 4 } } })
    const saved = (await store.listProfiles()).find((entry) => entry.id === model.id)!
    const { kv: _kv, ...legacySettings } = saved.strata!
    expect(await store.setProfileIfCurrent({ ...saved, strata: legacySettings }, saved)).toBe(true)
    const legacyEdit = await config(model.id, { strata: { parallel: 3 } })
    expect(legacyEdit.status).toBe(200)
    const legacyResult = await legacyEdit.json() as { model: { strata: Record<string, unknown> } }
    expect(legacyResult.model.strata).not.toHaveProperty('kv')
    const reset = await config(model.id, { strata: { kv: null } })
    expect(reset.status).toBe(200)
    expect(await reset.json()).toMatchObject({ model: { strata: { kv: 'int8', parallel: 3 } } })
  })

  it('REQ-RUN-032: prefills benchmarked Qwen4 settings without overriding saved choices', async () => {
    const { create, config } = await setup()
    const unbound = await create({ modelRef: 'nokeepai/Qwen4-35B-A3B-Unbound-GGUF:IQ4_XS' })
    expect(unbound).toMatchObject({ strata: { prefill: 1024, drafting: 'auto', kv: 'int8' } })
    const changed = await config(unbound.id, { strata: { prefill: 2048, drafting: 'dflash2' } })
    expect(changed.status).toBe(200)
    const omitted = await config(unbound.id, { name: 'Unbound override' })
    expect(omitted.status).toBe(200)
    expect(await omitted.json()).toMatchObject({ model: { strata: { prefill: 2048, drafting: 'dflash2' } } })
    const reset = await config(unbound.id, { strata: { prefill: null, drafting: null } })
    expect(reset.status).toBe(200)
    expect(await reset.json()).toMatchObject({ model: { strata: { prefill: 1024, drafting: 'auto' } } })
    expect(await create({ modelRef: 'qwen4-35b-a3b:Compact' })).toMatchObject({ strata: { prefill: 1024, drafting: 'auto', kv: 'int8' } })
    expect(await create()).toMatchObject({ strata: { prefill: 1024, drafting: 'auto' } })
  })

  it('REQ-RUN-032: preserves omitted legacy native prefill until an explicit reset', async () => {
    const { create, config, store } = await setup()
    const { id } = await create({ modelRef: 'qwen4-35b-a3b:Compact' })
    const saved = (await store.listProfiles()).find(profile => profile.id === id)!
    const { prefill: _prefill, ...legacySettings } = saved.strata!
    expect(await store.setProfileIfCurrent({ ...saved, strata: legacySettings }, saved)).toBe(true)
    expect((await config(id, { name: 'Legacy native profile' })).status).toBe(200)
    const renamed = (await store.listProfiles()).find(profile => profile.id === id)!
    expect(renamed.displayName).toBe('Legacy native profile')
    expect(renamed.strata).not.toHaveProperty('prefill')
    expect((await config(id, { strata: { prefill: null } })).status).toBe(200)
    expect((await store.listProfiles()).find(profile => profile.id === id)?.strata).toHaveProperty('prefill', 1024)
  })

  it('REQ-RUN-032: drops inapplicable native defaults but rejects incompatible overrides on a source change', async () => {
    const { create, config } = await setup()
    const compact = await create({ modelRef: 'qwen4-35b-a3b:Compact' })
    const modelRef = 'qwen:IQ2_XS'
    expect((await config(compact.id, { strata: { prefill: 2048 } })).status).toBe(200)
    expect(await (await config(compact.id, { modelRef })).json()).toMatchObject({ error: 'invalid_prefill' })
    expect((await config(compact.id, { strata: { prefill: null } })).status).toBe(200)
    const moved = await config(compact.id, { modelRef })
    expect(moved.status).toBe(200)
    const { model } = await moved.json() as { model: { strata: Record<string, unknown> } }
    expect(model.strata).toMatchObject({ modelRef, kv: 'int8' })
    expect(model.strata).not.toHaveProperty('prefill')

    const atomic = await setup()
    const override = await atomic.create({ modelRef: 'qwen4-35b-a3b:Compact', strata: { prefill: 2048 } })
    expect((await atomic.list()).find(profile => profile.id === override.id)?.strata).toHaveProperty('prefill', 2048)
    const cleared = await atomic.config(override.id, { modelRef, strata: { prefill: null } })
    expect(cleared.status).toBe(200)
    const result = (await atomic.list()).find(profile => profile.id === override.id)
    expect(result?.strata).toMatchObject({ modelRef, kv: 'int8' })
    expect(result?.strata).not.toHaveProperty('prefill')
  })

  it('REQ-RUN-026: applies explicit settings on create and resolves the remaining defaults', async () => {
    const { create } = await setup()
    const strata = { vramReserveMib: 0, drafting: 'dflash2', vision: 'cpu' }
    expect(await create({ strata })).toMatchObject({ active: false, strata: { ...defaults, ...strata } })
  })

  it('REQ-RUN-026: preserves explicit false, zero and off across an omitted edit and restores the same defaults on reset', async () => {
    const { create, config, list } = await setup()
    const { id } = await create()
    const overrides = { kvStreaming: false, vramReserveMib: 0, expertCache: 0, drafting: 'off', vision: 'off', effort: 'off' }
    const edit = await config(id, { strata: overrides })
    expect(edit.status).toBe(200)
    expect(await edit.json()).toMatchObject({ model: { strata: { ...overrides, kvResident: 32768 } } })
    expect((await config(id, { name: 'Renamed Strata', callName: 'strata-coder' })).status).toBe(200)
    expect((await list()).find((entry) => entry.id === id)).toMatchObject({
      displayName: 'Renamed Strata', callableNames: expect.arrayContaining(['strata-coder', 'codeflare-mesh']), strata: overrides
    })
    const reset = await config(id, { strata: { kvStreaming: null, vramReserveMib: null, expertCache: null, drafting: null } })
    expect(reset.status).toBe(200)
    expect(await reset.json()).toMatchObject({ model: { strata: { ...defaults, vision: 'off', effort: 'off' } } })
    expect((await list()).find((entry) => entry.id === id)).toMatchObject({ strata: defaults })
  })

  it('REQ-RUN-026: round-trips the custom artifact names and supported advanced settings without changing model identity', async () => {
    const { create, config, list } = await setup()
    const customRef = 'owner/Qwen4-35B-A3B-GGUF:IQ4_XS'
    const model = await create({ modelRef: customRef })
    const settings = {
      revision: 'v1.3', shard1: 'IQ4_XS/model-00001-of-00002.gguf', shard2: 'IQ4_XS/model-00002-of-00002.gguf',
      projector: 'mmproj-F16.gguf', mtpFile: 'mtp.gguf', vision: 'cpu', drafting: 'mtp', effort: 'high',
      contextWindow: 262144, prefill: 512
    }
    const edit = await config(model.id, { strata: settings, sampling: { temperature: 0, topP: 0.9 } })
    expect(edit.status).toBe(200)
    expect((await list()).find((entry) => entry.id === model.id)).toMatchObject({
      modelRef: customRef, contextWindow: 262144, strata: { modelRef: customRef, ...settings }, sampling: { temperature: 0, topP: 0.9 }
    })
  })

  it.each([
    ['split mode', { mode: 'split' }, 'split_requires_meshllm'],
    ['a bare catalog reference', { modelRef: 'qwen4-35b-a3b' }, 'invalid_model_ref'],
    ['a repository with consecutive dots', { modelRef: 'owner/model..name:IQ4_XS' }, 'invalid_model_ref'],
    ['an unknown catalog build', { modelRef: 'qwen4-35b-a3b:unknown-build' }, 'invalid_model_ref'],
    ['a URL', { modelRef: 'https://huggingface.co/owner/model:IQ4_XS' }, 'invalid_model_ref']
  ] as const)('REQ-RUN-026: rejects %s without creating a profile', async (_label, body, error) => {
    const { add, list } = await setup()
    const rejected = await add(body)
    expect(rejected.status).toBe(400)
    expect(await rejected.json()).toMatchObject({ error })
    expect((await list()).map((model) => model.runtime)).not.toContain('strata')
  })

  it.each([
    ['GPU vision on GGUF', { vision: 'gpu' }],
    ['a negative reserve', { vramReserveMib: -1 }],
    ['raw expert cache arguments', { expertCache: '--device illegal' }],
    ['an invalid reasoning effort', { effort: 'medium' }]
  ] as const)('REQ-RUN-026: rejects %s without committing the edit', async (_label, strata) => {
    const { create, config, list } = await setup()
    const model = await create()
    const rejected = await config(model.id, { name: 'Do not commit', strata })
    expect(rejected.status).toBe(400)
    expect(await rejected.json()).toMatchObject({ error: expect.any(String) })
    expect((await list()).find((entry) => entry.id === model.id)).toEqual(model)
  })

  it('REQ-RUN-026: a native pack does not inherit or accept GGUF-only host settings', async () => {
    const { create, config, list } = await setup()
    const model = await create({ modelRef: 'qwen4-35b-a3b:Compact' })
    const original = (await list()).find((entry) => entry.id === model.id)
    expect(original).toMatchObject({ modelRef: 'qwen4-35b-a3b:Compact', strata: { vramReserveMib: 3072 } })
    expect(original?.strata).not.toMatchObject({ kvStreaming: true })
    expect(original?.strata).not.toMatchObject({ pleIO: 'ram' })
    expect(original?.strata).not.toMatchObject({ conversationCacheMib: 4096 })
    const rejected = await config(model.id, { strata: { kvStreaming: true } })
    expect(rejected.status).toBe(400)
    expect((await list()).find((entry) => entry.id === model.id)).toEqual(original)
  })

  it('REQ-RUN-026: Qwen3.8 catalog profiles do not inherit Qwen4 long-context defaults', async () => {
    const { create } = await setup()
    const ref = 'qwen:IQ2_XS'
    const model = await create({ modelRef: ref })
    expect(model).toMatchObject({ runtime: 'strata', modelRef: ref, strata: { modelRef: ref } })
    expect(model).not.toMatchObject({ contextWindow: 327680 })
  })

  it.each([
    ['an absolute shard path', { shard1: '/tmp/local.gguf', shard2: 'second.gguf' }],
    ['a projector outside the repository', { projector: '../mmproj.gguf' }],
    ['a projector in a hidden directory', { projector: '.assets/mmproj.gguf' }],
    ['an artifact beyond the agent path limit', { projector: `${'a'.repeat(180)}/${'b'.repeat(180)}/${'c'.repeat(150)}.gguf` }],
    ['a remote artifact URL', { mtpFile: 'https://example.test/mtp.gguf' }]
  ] as const)('REQ-RUN-026: rejects %s on a custom reference', async (_label, strata) => {
    const { create, config, list } = await setup()
    const model = await create({ modelRef: 'owner/Qwen4-35B-A3B-GGUF:IQ4_XS' })
    const rejected = await config(model.id, { strata })
    expect(rejected.status).toBe(400)
    expect((await list()).find((entry) => entry.id === model.id)).toEqual(model)
  })

  it('REQ-RUN-026: rejects repeat onboarding but clones settings to an inactive sibling on a fresh port', async () => {
    const { add, create, config, list, mutate } = await setup()
    const { id } = await create()
    expect((await config(id, { strata: { vramReserveMib: 0, drafting: 'off' } })).status).toBe(200)
    const source = (await list()).find((model) => model.id === id)!
    const conflict = await add({ name: 'Do not replace' })
    expect(conflict.status).toBe(409)
    expect(await conflict.json()).toMatchObject({ error: 'duplicate_profile', profileId: id })
    const result = await mutate(`/api/v1/models/${id}/duplicate`, '/admin/profiles/duplicate', { profileId: id })
    expect(result.status).toBe(201)
    const { model } = await result.json() as { model: { id: string; callableNames: string[]; strata: { bindPort: number } } }
    expect(model).toMatchObject({ runtime: 'strata', modelRef, active: false, rolloutPercent: 0, meshId: 'default' })
    expect(model.id).not.toBe(id)
    expect(model.strata.bindPort).not.toBe(source.strata?.bindPort)
    expect(model.strata).toEqual({ ...source.strata, bindPort: model.strata.bindPort })
    expect(model.callableNames).toContain('codeflare-mesh')
    expect(model.callableNames.filter((name) => name !== 'codeflare-mesh' && !source.callableNames.includes(name))).toHaveLength(1)
    expect((await list()).find((entry) => entry.id === id)).toEqual(source)
  })

  it('REQ-RUN-026: accepts bounded native tuning and rejects ignored settings instead of saving them', async () => {
    const { add, create, config, list } = await setup()
    const settings = { contextWindow: 1048576, parallel: 16, gpu: 0, maxQueue: 8, queueTimeoutSeconds: 0.5, loop: false }
    const native = await create({ modelRef: 'qwen4-35b-a3b:Compact', strata: settings })
    expect(native).toMatchObject({ contextWindow: 1048576, strata: settings })
    for (const patch of [{ contextWindow: 1048577 }, { parallel: 17 }, { loop: true }, { visionTokens: 300 }, { argv: ['--fail'] }, { bindPort: 1023 }, { bindPort: 9337 }]) {
      expect((await config(native.id, { strata: patch })).status).toBe(400)
    }
    expect((await config(native.id, { strata: { parallel: 1, loop: true } })).status).toBe(200)
    expect((await config(native.id, { strata: { loop: false } })).status).toBe(200)
    expect((await list()).find((model) => model.id === native.id)).toMatchObject({ strata: { loop: false } })
    expect((await add({ strata: { loop: true } })).status).toBe(400)
    expect(await create({ modelRef: 'qwen4-35b-a3b:UD-Q4_K_XL', strata: { loop: true } })).toMatchObject({ strata: { loop: true } })
    expect((await add({ modelRef: 'qwen:IQ2_XS', strata: { contextWindow: 262145 } })).status).toBe(400)
    expect((await add({ modelRef: 'qwen:IQ2_XS', strata: { prefill: 512 } })).status).toBe(400)
    expect(await create({ modelRef: 'qwen:IQ2_XS', strata: { contextWindow: 262144, vision: 'cpu', visionTokens: 300 } })).toMatchObject({ strata: { contextWindow: 262144, visionTokens: 300 } })
  })

  it('REQ-RUN-031: joint prefill is opt-in and limited to four-slot INT8 Compact', async () => {
    const { add, create, config, list } = await setup()
    const compact = await create({ modelRef: 'qwen4-35b-a3b:Compact', strata: { parallel: 4, kv: 'int8' } })
    const saved = async () => (await list()).find(model => model.id === compact.id)?.strata
    expect(await saved()).not.toHaveProperty('experimentalJointPrefill')
    expect((await config(compact.id, { strata: { experimentalJointPrefill: 'true' } })).status).toBe(400)
    expect((await add({ modelRef: 'qwen4-35b-a3b:Balanced', strata: { parallel: 4, kv: 'int8', experimentalJointPrefill: true } })).status).toBe(400)
    expect((await config(compact.id, { strata: { experimentalJointPrefill: true } })).status).toBe(200)
    expect(await saved()).toHaveProperty('experimentalJointPrefill', true)
    expect((await config(compact.id, { strata: { parallel: 2 } })).status).toBe(400)
    expect((await config(compact.id, { strata: { kv: 'fp16' } })).status).toBe(400)
    expect((await config(compact.id, { name: 'Joint prefill experiment' })).status).toBe(200)
    expect(await saved()).toHaveProperty('experimentalJointPrefill', true)
    expect((await config(compact.id, { strata: { experimentalJointPrefill: false } })).status).toBe(200)
    expect(await saved()).toHaveProperty('experimentalJointPrefill', false)
    expect((await config(compact.id, { strata: { experimentalJointPrefill: true } })).status).toBe(200)
    expect((await config(compact.id, { strata: { experimentalJointPrefill: null } })).status).toBe(200)
    expect(await saved()).not.toHaveProperty('experimentalJointPrefill')
  })

  it.each(['inherited', 'explicit'] as const)('REQ-RUN-031: %s false does not block a compatible GGUF source change', async (mode) => {
    const { create, config, list } = await setup()
    const compact = await create({ modelRef: 'qwen4-35b-a3b:Compact', strata: { parallel: 4, kv: 'int8' } })
    if (mode === 'inherited') {
      expect((await config(compact.id, { strata: { experimentalJointPrefill: false } })).status).toBe(200)
    }
    const gguf = 'qwen4-35b-a3b:UD-IQ4_XS'
    const edit = (value: object) => config(compact.id, { modelRef: gguf, strata: { parallel: 1, ...value } })
    for (const invalid of [true, 'false']) {
      expect((await edit({ experimentalJointPrefill: invalid })).status).toBe(400)
    }
    expect((await edit(mode === 'explicit' ? { experimentalJointPrefill: false } : {})).status).toBe(200)
    const saved = (await list()).find(model => model.id === compact.id)
    expect(saved).toMatchObject({ modelRef: gguf, strata: { modelRef: gguf, parallel: 1 } })
    expect(saved?.strata).not.toHaveProperty('experimentalJointPrefill')
  })

  it('REQ-RUN-026: does not carry saved artifact paths and revision to a different source without explicit edits', async () => {
    const { create, config, list } = await setup()
    const artifacts = { revision: 'v1.3', shard1: 'first.gguf', shard2: 'second.gguf' }
    const source = await create({ modelRef: 'owner/original:IQ4_XS', strata: artifacts })
    expect((await config(source.id, { contextWindow: 270336 })).status).toBe(200)
    const original = (await list()).find((model) => model.id === source.id)
    expect(original).toMatchObject({ strata: { ...artifacts, contextWindow: 270336 } })
    const replacement = 'owner/replacement:IQ4_XS'
    expect((await config(source.id, { modelRef: replacement })).status).toBe(400)
    expect((await list()).find((model) => model.id === source.id)).toEqual(original)
    expect((await config(source.id, { modelRef: replacement, strata: { revision: 'v2', shard1: null, shard2: null } })).status).toBe(200)
    const saved = (await list()).find((model) => model.id === source.id)
    expect(saved).toMatchObject({ modelRef: replacement, strata: { modelRef: replacement, revision: 'v2', contextWindow: 270336 } })
    expect(saved?.strata).not.toHaveProperty('shard1')
    expect(saved?.strata).not.toHaveProperty('shard2')
  })

  it('REQ-RUN-026: runtime conversion removes incompatible settings and leaves vLLM defaults unchanged', async () => {
    const { create, config, list } = await setup()
    const { id } = await create()
    const edit = await config(id, { runtime: 'vllm', modelRef: 'Qwen/Qwen3.8-27B-FP8', contextWindow: 0 })
    expect(edit.status).toBe(200)
    const model = (await list()).find((entry) => entry.id === id)
    expect(model).toMatchObject({
      runtime: 'vllm', active: false, contextWindow: 0, modelRef: 'Qwen/Qwen3.8-27B-FP8',
      vllm: { hfRepo: 'Qwen/Qwen3.8-27B-FP8', contextWindow: 0 }
    })
    expect(model).not.toHaveProperty('strata')
    const back = await config(id, { runtime: 'strata', modelRef })
    expect(back.status).toBe(200)
    const converted = (await list()).find((entry) => entry.id === id)
    expect(converted).toMatchObject({ runtime: 'strata', strata: defaults })
    expect(converted).not.toHaveProperty('vllm')
  })
})
