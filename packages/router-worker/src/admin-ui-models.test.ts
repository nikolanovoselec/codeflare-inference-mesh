/**
 * model drawer and model management contracts.
 *
 * One slice of the console dashboard suite; shared fixtures live in
 * `./admin-ui-test-support`.
 */
import { ADMIN_UI_DRAWER, ADMIN_UI_POLLING, adminUiHtml } from './admin-ui'
import { dashboardHarness, resetDashboardEnvironment, statusFetches, statusFixture } from './admin-ui-test-support'
import { adminUiHarness, descendants } from './admin-ui-harness'
import { bearer, githubReleasesFetcher, mintKey, routerFixture } from './router-test-support'
import { afterEach, describe, expect, it } from 'vitest'

describe('model drawer and model management contracts', () => {
  afterEach(resetDashboardEnvironment)


  it('REQ-ADM-015 opens a model drawer with editable identity and no duplicated serving list', async () => {
    const harness = await dashboardHarness()
    await harness.clickAction('model-detail', { profileId: 'mesh-default-qwen36-35b' })
    const drawer = harness.byId(ADMIN_UI_DRAWER.containerId)
    expect(drawer.hidden).toBe(false)
    expect(harness.byId(ADMIN_UI_DRAWER.titleId).textContent).toBe('Qwen3.6 35B')
    // Machine participation lives in the mesh card alone; the drawer repeats no
    // serving-node list of its own.
    const fields = descendants(harness.byId(ADMIN_UI_DRAWER.bodyId))
    expect(fields.some((node) => node.dataset.drawerServingNode)).toBe(false)
    expect(fields.some((node) => node.dataset.drawerField === 'serving')).toBe(false)
    // The drawer prefills the editable name and the model's own call name (its non-shared
    // alias) — not the shared codeflare-mesh alias, which apps use to reach the active model.
    expect(harness.byId('model-edit-name').value).toBe('Qwen3.6 35B')
    expect(harness.byId('model-edit-callname').value).toBe('qwen3.6:35b-a3b')
  })


  it('REQ-ADM-021 loads and saves a per-model VRAM budget from the model drawer', async () => {
    const profiles = [
      { id: 'mesh-default-qwen36-35b', displayName: 'Qwen3.6 35B', publicAliases: ['codeflare-mesh'], active: true, rolloutPercent: 100, contextWindow: 262144, meshllm: { split: false, modelRef: 'ref-a', maxVramGb: 18 } }
    ]
    const harness = await dashboardHarness({ status: statusFixture({ profiles }) })
    await harness.clickAction('model-detail', { profileId: 'mesh-default-qwen36-35b' })
    // The drawer loads the model's current VRAM budget.
    expect(harness.byId('model-edit-vram').value).toBe('18')
    // Saving a new budget posts it to the validated profile-config endpoint.
    harness.byId('model-edit-vram').value = '12.5'
    await harness.clickAction('model-save', { profileId: 'mesh-default-qwen36-35b', out: 'model-output' })
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/profiles/config')
    expect(JSON.parse(String(call?.init?.body)).maxVramGb).toBe(12.5)
  })


  it('REQ-RUN-002 loads and saves per-model runtime tunables from the model drawer', async () => {
    const profiles = [
      { id: 'mesh-default-qwen36-35b', displayName: 'Qwen3.6 35B', publicAliases: ['codeflare-mesh'], active: true, rolloutPercent: 100, contextWindow: 0, meshllm: { split: false, modelRef: 'ref-a', parallel: 4, cacheTypeK: 'q8_0', toolEmulation: true, wireDtype: 'f16', prefillChunking: 'fixed', prefillChunkSize: 256 } }
    ]
    const harness = await dashboardHarness({ status: statusFixture({ profiles }) })
    await harness.clickAction('model-detail', { profileId: 'mesh-default-qwen36-35b' })
    // An Auto (0) context window loads blank; stored tunables prefill their controls.
    expect(harness.byId('model-edit-context').value).toBe('')
    expect(harness.byId('model-edit-parallel').value).toBe('4')
    expect(harness.byId('model-edit-cache-k').value).toBe('q8_0')
    expect(harness.byId('model-edit-tool-emulation').value).toBe('emulated')
    expect(harness.byId('model-edit-wire-dtype').value).toBe('f16')
    expect(harness.byId('model-edit-prefill-chunking').value).toBe('fixed')
    expect(harness.byId('model-edit-prefill-chunk-size').value).toBe('256')
    // Each field carries plain-language help; assert the hint affordance renders (structure, not copy).
    expect(descendants(harness.byId(ADMIN_UI_DRAWER.bodyId)).some((node) => node.className === 'drawer-hint')).toBe(true)
    // Editing lanes / KV / max-output and saving posts the tunables to the validated endpoint;
    // a blank context window is sent as 0 (Auto), a Native tool-calling selection as null.
    harness.byId('model-edit-parallel').value = '2'
    harness.byId('model-edit-cache-v').value = 'q4_0'
    harness.byId('model-edit-maxout').value = '8192'
    harness.byId('model-edit-tool-emulation').value = ''
    harness.byId('model-edit-wire-dtype').value = 'q8'
    harness.byId('model-edit-prefill-chunking').value = ''
    harness.byId('model-edit-prefill-chunk-size').value = ''
    await harness.clickAction('model-save', { profileId: 'mesh-default-qwen36-35b', out: 'model-output' })
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/profiles/config')
    const body = JSON.parse(String(call?.init?.body))
    expect(body.parallel).toBe(2)
    expect(body.cacheTypeV).toBe('q4_0')
    expect(body.maxOutputTokens).toBe(8192)
    expect(body.contextWindow).toBe(0)
    expect(body.toolEmulation).toBe(null)
    expect(body.wireDtype).toBe('q8')
    expect(body.prefillChunking).toBe(null)
    expect(body.prefillChunkSize).toBe(null)
  })


  it('REQ-RUN-013 loads and saves direct llama.cpp runtime tunables from the model drawer', async () => {
    const profiles = [
      { id: 'custom-direct', displayName: 'Direct Qwen', publicAliases: ['codeflare-mesh', 'direct-qwen'], active: true, rolloutPercent: 100, contextWindow: 262144, runtime: 'llamacpp', llamacpp: { modelRef: 'unsloth/Qwen3-14B-GGUF:Q4_K_M', hfRepo: 'unsloth/Qwen3-14B-GGUF', quant: 'Q4_K_M', bindPort: 4330, contextWindow: 262144, parallel: 4, kvUnified: false, cachePrompt: true, cacheReuse: 256, gpuLayers: '99', cacheTypeK: 'q4_0', cacheTypeV: 'q4_0', batch: 8192, ubatch: 2048, flashAttn: true, maxOutputTokens: 16384, alias: 'unsloth/Qwen3-14B-GGUF:Q4_K_M', reasoning: { enabled: true, format: 'deepseek', budget: 8192 } } }
    ]
    const harness = await dashboardHarness({ status: statusFixture({ profiles }) })
    await harness.clickAction('model-detail', { profileId: 'custom-direct' })

    expect(harness.byId('model-edit-llama-parallel').value).toBe('4')
    expect(harness.byId('model-edit-llama-kv-unified').value).toBe('off')
    expect(harness.byId('model-edit-llama-gpu-layers').value).toBe('99')
    expect(harness.byId('model-edit-llama-cache-k').value).toBe('q4_0')
    expect(harness.byId('model-edit-llama-batch').value).toBe('8192')
    expect(harness.byId('model-edit-llama-ubatch').value).toBe('2048')
    expect(harness.byId('model-edit-llama-maxout').value).toBe('16384')
    expect(harness.byId('model-edit-llama-reasoning').value).toBe('on')
    expect(harness.byId('model-edit-llama-reasoning-budget').value).toBe('8192')

    harness.byId('model-edit-llama-parallel').value = ''
    harness.byId('model-edit-llama-kv-unified').value = 'on'
    harness.byId('model-edit-llama-gpu-layers').value = '99'
    harness.byId('model-edit-llama-cache-k').value = 'q4_0'
    harness.byId('model-edit-llama-cache-v').value = 'q4_0'
    harness.byId('model-edit-llama-batch').value = '8192'
    harness.byId('model-edit-llama-ubatch').value = '2048'
    harness.byId('model-edit-llama-flash').value = 'on'
    harness.byId('model-edit-llama-maxout').value = '16384'
    harness.byId('model-edit-llama-reasoning').value = 'on'
    harness.byId('model-edit-llama-reasoning-format').value = 'deepseek'
    harness.byId('model-edit-llama-reasoning-budget').value = '8192'
    await harness.clickAction('model-save', { profileId: 'custom-direct', runtime: 'llamacpp', out: 'model-output' })
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/profiles/config')
    const body = JSON.parse(String(call?.init?.body))
    expect(body.llamacpp).toMatchObject({ parallel: -1, kvUnified: true, gpuLayers: '99', cacheTypeK: 'q4_0', cacheTypeV: 'q4_0', batch: 8192, ubatch: 2048, flashAttn: true, maxOutputTokens: 16384, reasoning: { enabled: true, format: 'deepseek', budget: 8192 } })
  })


  it('REQ-RUN-025 loads and saves direct vLLM runtime tunables from the model drawer', async () => {
    const profiles = [
      { id: 'custom-vllm', displayName: 'Direct vLLM', publicAliases: ['codeflare-mesh', 'org-model'], upstreamModel: 'org/model', active: true, rolloutPercent: 100, contextWindow: 32768, runtime: 'vllm', vllm: { hfRepo: 'org/model', bindPort: 4400, contextWindow: 32768, maxNumSeqs: 8, gpuMemoryUtilization: 0.85, dtype: 'half', quantization: 'awq' } }
    ]
    const harness = await dashboardHarness({ status: statusFixture({ profiles }) })
    await harness.clickAction('model-detail', { profileId: 'custom-vllm' })

    expect(harness.byId('model-edit-vllm-max-num-seqs').value).toBe('8')
    expect(harness.byId('model-edit-vllm-gpu-mem').value).toBe('0.85')
    expect(harness.byId('model-edit-vllm-dtype').value).toBe('half')
    expect(harness.byId('model-edit-vllm-quant').value).toBe('awq')

    // Clearing a tunable saves it as null (back to vLLM's own default), and the
    // save posts the vllm block to the validated profile-config endpoint.
    harness.byId('model-edit-vllm-max-num-seqs').value = '16'
    harness.byId('model-edit-vllm-gpu-mem').value = '0.9'
    harness.byId('model-edit-vllm-dtype').value = ''
    harness.byId('model-edit-vllm-quant').value = ''
    await harness.clickAction('model-save', { profileId: 'custom-vllm', runtime: 'vllm', out: 'model-output' })
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/profiles/config')
    const body = JSON.parse(String(call?.init?.body))
    expect(body.vllm).toMatchObject({ maxNumSeqs: 16, gpuMemoryUtilization: 0.9, dtype: null, quantization: null })
  })


  it('REQ-ADM-026 shows a Delete control for any switched-off model', async () => {
    const profiles = [
      { id: 'custom-qwen3-14b-gguf-q4-k-m', displayName: 'Qwen3-14B', publicAliases: ['codeflare-mesh', 'q'], active: false, rolloutPercent: 0, contextWindow: 32768, meshllm: { split: false, modelRef: 'unsloth/x' } },
      { id: 'custom-live', displayName: 'Live custom', publicAliases: ['codeflare-mesh'], active: true, rolloutPercent: 100, contextWindow: 32768, meshllm: { split: false, modelRef: 'y' } },
      { id: 'mesh-default-qwen36-35b', displayName: 'Qwen3.6 35B', publicAliases: ['codeflare-mesh'], active: false, rolloutPercent: 0, contextWindow: 262144, meshllm: { split: false, modelRef: 'z' } }
    ]
    const harness = await dashboardHarness({ status: statusFixture({ profiles }) })
    const deleteButton = () => descendants(harness.byId(ADMIN_UI_DRAWER.bodyId)).find((node) => node.dataset.action === 'model-delete')

    await harness.clickAction('model-detail', { profileId: 'custom-qwen3-14b-gguf-q4-k-m' })
    const del = deleteButton()
    expect(del, 'a custom, off model exposes Delete').toBeDefined()
    expect(del!.dataset.profileId).toBe('custom-qwen3-14b-gguf-q4-k-m')
    expect(del!.dataset.confirm, 'delete must arm before submitting').toBeTruthy()
    await harness.clickAction(ADMIN_UI_DRAWER.closeAction)

    await harness.clickAction('model-detail', { profileId: 'custom-live' })
    expect(deleteButton(), 'an active model hides Delete (turn it off first)').toBeUndefined()
    await harness.clickAction(ADMIN_UI_DRAWER.closeAction)

    // Seed-once: a switched-off default-named model no longer re-seeds, so it is deletable too.
    await harness.clickAction('model-detail', { profileId: 'mesh-default-qwen36-35b' })
    const builtinDel = deleteButton()
    expect(builtinDel, 'a switched-off default-named model exposes Delete').toBeDefined()
    expect(builtinDel!.dataset.profileId).toBe('mesh-default-qwen36-35b')
  })


  it('REQ-ADM-026 deletes a model from the drawer through the profiles delete endpoint and closes the drawer', async () => {
    const profiles = [
      { id: 'custom-gone', displayName: 'Gone', publicAliases: ['codeflare-mesh', 'g'], active: false, rolloutPercent: 0, contextWindow: 32768, meshllm: { split: false, modelRef: 'r' } }
    ]
    const harness = await dashboardHarness({ status: statusFixture({ profiles }), respond: (path, init) => {
      if (path === '/admin/profiles/delete' && (init?.method || 'GET') === 'POST') return Response.json({ ok: true, profileId: 'custom-gone' })
      return undefined
    } })
    await harness.clickAction('model-detail', { profileId: 'custom-gone' })
    expect(harness.byId(ADMIN_UI_DRAWER.containerId).hidden).toBe(false)
    await harness.clickAction('model-delete', { profileId: 'custom-gone', out: 'model-edit-output' })
    await harness.flush(5)
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/profiles/delete')
    expect(call, 'delete posts to /admin/profiles/delete').toBeDefined()
    expect(JSON.parse(String(call?.init?.body)).profileId).toBe('custom-gone')
    expect(harness.byId(ADMIN_UI_DRAWER.containerId).hidden, 'drawer closes after delete').toBe(true)
  })


  it('REQ-ADM-026 holds the status poll while a destructive confirm is armed so it is not clobbered', async () => {
    const profiles = [
      { id: 'custom-keep', displayName: 'Keep', publicAliases: ['codeflare-mesh', 'k'], active: false, rolloutPercent: 0, contextWindow: 32768, meshllm: { split: false, modelRef: 'r' } }
    ]
    const harness = await dashboardHarness({ status: statusFixture({ profiles }) })
    await harness.clickAction('model-detail', { profileId: 'custom-keep' })
    const del = descendants(harness.byId(ADMIN_UI_DRAWER.bodyId)).find((node) => node.dataset.action === 'model-delete')
    expect(del, 'drawer exposes the delete control').toBeDefined()
    // The first click arms the confirm and must not submit or clear.
    await harness.click(del!)
    expect(del!.dataset.armed).toBe('true')
    const baseline = statusFetches(harness)
    // Firing the poll while armed must skip the refresh that would rebuild the cards and drop the arm.
    harness.runTimers()
    await harness.flush(10)
    expect(statusFetches(harness), 'poll is held while a confirm is armed').toBe(baseline)
    expect(harness.timers.some((timer) => timer.delay === ADMIN_UI_POLLING.intervalMs && !timer.cancelled), 'poll keeps rescheduling').toBe(true)
  })

})

describe('Strata in the existing Models console', () => {
  afterEach(resetDashboardEnvironment)

  it('REQ-RUN-026: adds a custom Strata profile at a pinned commit when the Hub lookup is unavailable', async () => {
    const lookupUrls: string[] = []
    const { router } = routerFixture({
      releasesFetcher: githubReleasesFetcher([]),
      strataHubFetcher: async (target) => {
        lookupUrls.push(String(target))
        return new Response(null, { status: 503 })
      }
    })
    const { token } = await mintKey(router)
    const html = adminUiHtml('https://router.test', { view: 'dashboard', phase: 'complete', customDomain: 'router.test', recovery: false })
    let failure: { error: string; requestId: string } | undefined
    const harness = adminUiHarness(html, async (path, init) => {
      const response = await router(new Request(new URL(path, 'https://router.test'), init))
      if (path === '/admin/profiles/add' && response.status === 502) {
        failure = await response.clone().json() as { error: string; requestId: string }
      }
      return response
    }, { sessionToken: 'admin-secret', hostname: 'router.test' })
    harness.run()
    await harness.flush(10)

    const modelRef = 'nokeepai/Qwen4-35B-A3B-Unbound-GGUF:IQ4_XS'
    const revision = 'dfff6911c8723190bcb8429b2b0b36b42cb264df'
    const runtime = harness.byId('model-add-runtime')
    runtime.dataset.modelAddRuntime = 'true'
    runtime.value = 'strata'
    harness.byId('model-add-mode').value = 'single'
    await harness.change(runtime)
    const ref = harness.byId('model-add-ref')
    expect.soft(harness.byId('model-add-revision-field').hidden).toBe(true)
    ref.value = modelRef
    await harness.change(ref)
    expect.soft(harness.byId('model-add-revision-field').hidden).toBe(false)
    const revisionInput = harness.byId('model-add-revision')
    const output = harness.byId('model-add-output')
    await harness.clickAction('model-add')
    expect.soft(failure).toMatchObject({ error: 'strata_revision_unavailable', requestId: expect.stringMatching(/\S/) })
    expect.soft(output.textContent).toMatch(/Hugging Face.*commit SHA/i)
    expect.soft(output.textContent).toContain(`(request ${failure?.requestId})`)

    revisionInput.value = 'ReleaseCandidate'
    await harness.clickAction('model-add')
    await harness.clickAction('model-add')
    expect.soft(revisionInput.value).toBe('ReleaseCandidate')
    const namedLookup = 'https://huggingface.co/api/models/nokeepai/Qwen4-35B-A3B-Unbound-GGUF/revision/ReleaseCandidate'
    expect.soft(lookupUrls.slice(-2)).toEqual([namedLookup, namedLookup])

    revisionInput.value = revision
    ref.value = 'example/Other-Qwen4-GGUF:IQ4_XS'
    await harness.change(ref)
    expect.soft(revisionInput.value).toBe('')
    await harness.clickAction('model-add')
    expect.soft(output.textContent).toMatch(/Hugging Face.*commit SHA/i)

    // Submit a changed reference without relying on an input or change event.
    revisionInput.value = 'a'.repeat(40)
    ref.value = modelRef
    await harness.clickAction('model-add')
    expect.soft(lookupUrls.at(-1)).toBe('https://huggingface.co/api/models/nokeepai/Qwen4-35B-A3B-Unbound-GGUF/revision/main')
    expect.soft(output.textContent).toMatch(/Hugging Face.*commit SHA/i)

    revisionInput.value = revision.toUpperCase()
    await harness.change(ref)
    await harness.clickAction('model-add')
    expect.soft(harness.byId('model-add-output').textContent).toBe('Model added.')
    const listed = await router(new Request('https://router.test/api/v1/models', { headers: bearer(token) }))
    expect(listed.status).toBe(200)
    const { models } = await listed.json() as { models: Array<{ modelRef: string }> }
    expect(models.find((model) => model.modelRef === modelRef)).toMatchObject({
      runtime: 'strata', active: false, strata: { revision: revision.toUpperCase(), resolvedRevision: revision }
    })
    expect(models.some((model) => model.modelRef === 'example/Other-Qwen4-GGUF:IQ4_XS')).toBe(false)
  })

  it('REQ-OBS-012 shows an assigned machine’s Strata deployment error beside the model', async () => {
    const model = {
      id: 'unbound', upstreamModel: 'example/Unbound-GGUF:IQ4_XS', publicAliases: ['unbound'],
      runtime: 'strata', active: true, version: 2
    }
    const error = 'Strata model selection: multiple vision projectors. Set Vision projector GGUF to the exact path.'
    const failed = (id: string, lastError: string, overrides: Record<string, unknown> = {}, version?: number) => ({
      id, status: 'online', runtime: 'strata', activeProfileIds: [model.id],
      metrics: { runtimeKind: 'strata', runtimeState: 'failed', activeRequests: 0, lastError, ...(version === undefined ? {} : { strataFailedProfileId: model.id, strataFailedProfileVersion: version }) }, ...overrides
    })
    const harness = await dashboardHarness({ status: statusFixture({
      profiles: [model, { ...model, id: 'copy', active: false }],
      nodes: [
        failed('another-mesh', 'Error from another mesh', { meshId: 'other' }, 2),
        failed('offline', 'Old offline error', { status: 'offline' }, 2),
        failed('paused', 'Old paused error', { deactivated: true }, 2),
        failed('other-profile', 'Error from another profile', { activeProfileIds: ['copy'] }, 2),
        failed('stale', 'Failure before the profile edit', {}, 1),
        failed('unattributed', 'Failure without an attempted profile version'),
        failed('battlestation', error, { displayName: 'Battlestation' }, 2)
      ],
      profileReadiness: [{ profileId: model.id, version: 1, ready: 0, downloading: 0, failed: 7 }]
    }) })
    const row = (id: string) => harness.byId('profile-list').children.find((node) => node.dataset.profileRow === id)!
    const modelText = descendants(row(model.id)).map((node) => node.textContent)
    expect.soft(modelText.join(' ')).toContain(' · 1 failed')
    expect(modelText).toContain('Battlestation: ' + error)
    expect(modelText.join(' ')).not.toMatch(/another mesh|offline error|paused error|another profile|before the profile edit|without an attempted/)
    expect(descendants(row('copy')).some((node) => node.textContent.includes('another profile'))).toBe(false)
    await harness.clickAction('node-detail', { nodeId: 'stale' })
    expect(descendants(harness.byId(ADMIN_UI_DRAWER.bodyId)).some((node) => node.textContent === 'Failure before the profile edit')).toBe(true)
  })

  it('REQ-OBS-012 keeps a last-reported Strata error in machine detail without showing it as current', async () => {
    const error = 'agent update failed: checksum mismatch'
    const detail = 'engine error: CUDA allocation failed'
    const nodes = [
      { id: 'offline', status: 'offline' }, { id: 'paused', status: 'online', deactivated: true },
      { id: 'draining', status: 'draining' }
    ].map((node) => ({ ...node, runtime: 'strata', metrics: { runtimeKind: 'strata', runtimeState: 'ready', runtimeDetail: detail } }))
    const harness = await dashboardHarness({ status: statusFixture({ nodes: [
      ...nodes,
      { id: 'live', status: 'online', runtime: 'strata', metrics: { runtimeKind: 'strata', runtimeState: 'ready', lastError: error, runtimeDetail: detail } },
      { id: 'install', status: 'online', runtime: 'strata', runtimeInstall: { state: 'failed', error: detail },
        metrics: { runtimeKind: 'strata', runtimeState: 'dependency-missing', lastError: detail, runtimeDetail: detail } }
    ] }) })
    for (const { id } of nodes) {
      await harness.clickAction('node-detail', { nodeId: id })
      const fields = descendants(harness.byId(ADMIN_UI_DRAWER.bodyId))
      expect.soft(fields.filter((node) => node.textContent === detail)).toHaveLength(1)
      expect.soft(fields.some((node) => node.textContent === 'Last reported runtime error')).toBe(true)
    }
    await harness.clickAction('node-detail', { nodeId: 'live' })
    const live = descendants(harness.byId(ADMIN_UI_DRAWER.bodyId)).map((node) => node.textContent)
    expect.soft(live).toContain(error)
    expect.soft(live).toContain(detail)
    await harness.clickAction('node-detail', { nodeId: 'install' })
    expect(descendants(harness.byId(ADMIN_UI_DRAWER.bodyId)).filter((node) => node.tagName === 'code' && node.textContent === detail)).toHaveLength(1)
  })

  it('explains and saves the text-only recovery for a custom Strata model with vision settings', async () => {
    const { router } = routerFixture({ releasesFetcher: githubReleasesFetcher([]) })
    const { token } = await mintKey(router)
    const modelRef = 'example/Qwen4-35B-A3B-GGUF:IQ4_XS'
    const created = await router(new Request('https://router.test/api/v1/models', {
      method: 'POST', headers: { ...bearer(token), 'content-type': 'application/json' },
      body: JSON.stringify({ modelRef, runtime: 'strata', mode: 'single', strata: {
        revision: 'a'.repeat(40), vision: 'cpu', projector: 'missing.gguf', visionTokens: 512
      } })
    }))
    expect(created.status).toBe(201)
    const { model: { id: profileId } } = await created.json() as { model: { id: string } }
    const html = adminUiHtml('https://router.test', { view: 'dashboard', phase: 'complete', customDomain: 'router.test', recovery: false })
    const harness = adminUiHarness(html, (path, init) => router(new Request(new URL(path, 'https://router.test'), init)), { sessionToken: 'admin-secret', hostname: 'router.test' })
    harness.run()
    await harness.flush(10)
    await harness.clickAction('status-refresh')
    await harness.clickAction('model-detail', { profileId })
    const fields = descendants(harness.byId(ADMIN_UI_DRAWER.bodyId))
    const projector = fields.find((node) => node.tagName === 'label' && node.textContent === 'Vision projector GGUF')
    expect.soft(projector?.children.map((node) => node.textContent).join(' ')).toContain('clear this field and Max image tokens')
    expect(harness.byId('model-edit-strata-visionTokens').value).toBe('512')
    expect(harness.byId('model-edit-strata-projector').value).toBe('missing.gguf')
    harness.byId('model-edit-strata-vision').value = 'off'
    harness.byId('model-edit-strata-projector').value = ''
    harness.byId('model-edit-strata-visionTokens').value = ''
    await harness.click(fields.find((node) => node.dataset.action === 'model-save')!)
    expect(harness.byId('model-edit-output').textContent).toBe('Model settings saved.')
    const listed = await router(new Request('https://router.test/api/v1/models', { headers: bearer(token) }))
    const { models } = await listed.json() as { models: Array<{ id: string; strata: Record<string, unknown> }> }
    const saved = models.find((model) => model.id === profileId)?.strata
    expect(saved).toMatchObject({ vision: 'off', resolvedRevision: 'a'.repeat(40) })
    expect(saved).not.toHaveProperty('projector')
    expect(saved).not.toHaveProperty('visionTokens')
  })

  it('REQ-RUN-026: adds and edits Strata through the existing console with defaults and resets visible in the API', async () => {
    const { router } = routerFixture({ releasesFetcher: githubReleasesFetcher([]) })
    const { token } = await mintKey(router)
    const profiles = async () => {
      const response = await router(new Request('https://router.test/api/v1/models', { headers: bearer(token) }))
      expect(response.status).toBe(200)
      return (await response.json() as { models: Array<{ id: string; runtime: string; strata?: { vramReserveMib: number } }> }).models
    }
    const html = adminUiHtml('https://router.test', { view: 'dashboard', phase: 'complete', customDomain: 'router.test', recovery: false })
    const harness = adminUiHarness(html, (path, init) => router(new Request(new URL(path, 'https://router.test'), init)), { sessionToken: 'admin-secret', hostname: 'router.test' })
    harness.run()
    await harness.flush(10)

    // The stub DOM doesn't parse static options, so scope this markup assertion to the served runtime selector.
    const choices = harness.html.match(/<select\b[^>]*\bid="model-add-runtime"[^>]*>([^]*?)<\/select>/)?.[1]
    expect(choices).toMatch(/<option\b[^>]*\bvalue="strata"/)
    const modelRef = 'qwen4-35b-a3b:UD-IQ4_XS'
    harness.byId('model-add-mode').value = 'single'
    harness.byId('model-add-runtime').value = 'strata'
    harness.byId('model-add-ref').value = modelRef
    harness.byId('model-add-name').value = 'Strata Coding'
    // Switching to a catalog reference must not submit a previous custom revision.
    harness.byId('model-add-revision').value = 'a'.repeat(40)
    await harness.clickAction('model-add')
    const model = (await profiles()).find((entry) => entry.runtime === 'strata')!
    expect(model).toMatchObject({
      modelRef, displayName: 'Strata Coding', active: false, contextWindow: 327680,
      strata: { contextWindow: 327680, kvStreaming: true, vramReserveMib: 3072, drafting: 'auto' }
    })
    const stratum = harness.byId('profile-list').children.find((row) => row.dataset.profileRow === model.id)!
    expect(descendants(stratum).find((node) => node.dataset.runtime)?.dataset.runtime).toBe('strata')
    expect(descendants(stratum).find((node) => node.dataset.servingMode)?.dataset.servingMode).toBe('single')

    const drawerFields = () => descendants(harness.byId(ADMIN_UI_DRAWER.bodyId))
    const control = (label: RegExp) => drawerFields().find((node) => node.tagName === 'label' && label.test(node.textContent))
      ?.children.find((node) => node.tagName === 'input' || node.tagName === 'select')
    const open = async (id: string) => {
      await harness.clickAction('model-detail', { profileId: id })
      expect(harness.byId(ADMIN_UI_DRAWER.containerId).hidden).toBe(false)
    }
    const save = async () => {
      const button = drawerFields().find((node) => node.dataset.action === 'model-save')!
      await harness.click(button)
      return (await profiles()).find((entry) => entry.id === model.id)
    }
    const reserve = /vram.*reserve/i
    await open(model.id)
    const context = harness.byId('model-edit-context')
    expect(context.value).toBe('327680')
    expect.soft(context).toHaveProperty('min', '262144')
    context.value = '262144'
    expect(control(reserve)?.value).toBe(String(model.strata!.vramReserveMib))
    control(reserve)!.value = '0'
    expect(await save()).toMatchObject({ contextWindow: 262144, strata: { contextWindow: 262144, vramReserveMib: 0 } })
    await open(model.id)
    expect(control(reserve)?.value).toBe('0')
    control(reserve)!.value = ''
    harness.byId('model-edit-context').value = ''
    expect(await save()).toMatchObject({ contextWindow: 327680, strata: { vramReserveMib: 3072 } })
    await open(model.id)
    expect(control(reserve)?.value).toBe('3072')

    const meshllm = (await profiles()).find((entry) => entry.runtime === 'meshllm')!
    await open(meshllm.id)
    expect(control(reserve)).toBeUndefined()
    expect(harness.byId('model-edit-vram').type).toBe('number')
  })

  it('REQ-RUN-026: shows both observed Strata versions plus effective context, drafting and vision in the existing machine drawer', async () => {
    const harness = await dashboardHarness({ status: statusFixture({ nodes: [{
      id: 'strata-node', displayName: 'Strata node', status: 'online', runtime: 'strata', activeProfileIds: [], agentVersion: 'v1.3.0',
      metrics: {
        runtimeKind: 'strata', runtimeState: 'ready', activeRequests: 0, apiReady: true,
        strataControlVersion: '0.1.78', strataEngineVersion: '0.1.77', strataContextWindow: 270336,
        strataDrafting: 'dflash2', strataVision: 'cpu', lastError: 'agent update failed: checksum mismatch'
      }
    }] }) })
    await harness.clickAction('node-detail', { nodeId: 'strata-node' })
    expect(harness.byId(ADMIN_UI_DRAWER.titleId).textContent).toBe('Strata node')
    const drawer = descendants(harness.byId(ADMIN_UI_DRAWER.bodyId))
    const labels = drawer.filter((node) => node.tagName === 'strong').map((node) => node.textContent)
    expect(labels).toContain('Effective context (tokens)')
    for (const label of ['Direct context tokens', 'Direct slots', 'Prompt cache', 'Last cached tokens', 'llama.cpp error']) {
      expect(labels).not.toContain(label)
    }
    const values = drawer.filter((node) => node.tagName === 'code').map((node) => node.textContent)
    expect(values.join('\n')).toMatch(/\b0\.1\.78\b/)
    expect(values.join('\n')).toMatch(/\b0\.1\.77\b/)
    expect(values.join('\n')).toMatch(/\b270[,. ]?336\b/)
    expect(values.join('\n')).toMatch(/\bdflash\s*2\b/i)
    expect(values.join('\n')).toMatch(/\bcpu\b/i)
    expect(values).toContain('agent update failed: checksum mismatch')
  })
})
