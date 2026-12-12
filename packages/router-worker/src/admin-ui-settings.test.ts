/**
 * settings, API keys and version control contracts.
 *
 * One slice of the console dashboard suite; shared fixtures live in
 * `./admin-ui-test-support`.
 */
import { ADMIN_UI_AGENT_VERSION, ADMIN_UI_RUNTIME_VERSION, adminUiHtml } from './admin-ui'
import { dashboardHarness, resetDashboardEnvironment, statusFixture } from './admin-ui-test-support'
import { descendants } from './admin-ui-harness'
import { afterEach, describe, expect, it, vi } from 'vitest'

describe('settings, API keys and version control contracts', () => {
  afterEach(resetDashboardEnvironment)

  it('REQ-ADM-006 the custom domain card lives in Settings', () => {
    // The harness never trees static HTML, so placement pins on served source order:
    // the card renders exactly once, after the Settings section opens (Settings is the
    // final section, so a greater index means containment) and past the Routing section.
    const html = adminUiHtml('https://router.test', { view: 'dashboard', phase: 'complete', customDomain: 'router.test', recovery: false })
    const settingsAt = html.indexOf('id="settings"')
    const routingAt = html.indexOf('id="routing"')
    const domainAt = html.indexOf('id="custom-domain-current"')
    expect(html.match(/id="custom-domain-current"/g)!.length).toBe(1)
    expect(routingAt).toBeLessThan(settingsAt)
    expect(domainAt).toBeGreaterThan(settingsAt)
  })

  it('REQ-ADM-020 saves the offline-machine prune window from Settings', async () => {
    const harness = await dashboardHarness()
    const input = harness.byId('prune-seconds')
    input.value = '3600'
    await harness.clickAction('settings-save', { out: 'settings-output' })
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/settings')
    expect(call).toBeDefined()
    expect(call!.init?.method).toBe('POST')
    expect(JSON.parse(String(call!.init?.body))).toEqual({ offlinePruneSeconds: 3600 })
  })

  it('REQ-ADM-004 copies the install command when the command block is clicked', async () => {
    const harness = await dashboardHarness()
    const block = harness.byId('installer-output')
    block.dataset.output = 'installer-command'
    block.textContent = 'curl -fsSL https://mesh.example.com/install.sh | sh'
    await harness.click(block)
    expect(harness.copied).toContain('curl -fsSL https://mesh.example.com/install.sh | sh')
  })

  it('REQ-ADM-022 manages API keys from Settings: list renders, create reveals the secret once, rotate and revoke call the API', async () => {
    const harness = await dashboardHarness({ respond: (path, init) => {
      const method = (init && init.method) || 'GET'
      if (path === '/api/v1/keys' && method === 'GET') return Response.json({ keys: [{ id: 'automation_a', createdAt: 1_700_000_000_000 }] })
      if (path === '/api/v1/keys' && method === 'POST') return Response.json({ id: 'automation_new', token: 'automation_secret_xyz', createdAt: 1_700_000_100_000 }, { status: 201 })
      if (path === '/api/v1/keys/automation_a/rotate' && method === 'POST') return Response.json({ id: 'automation_rot', token: 'automation_secret_rot', rotatedFrom: 'automation_a', createdAt: 1_700_000_200_000 }, { status: 201 })
      if (path === '/api/v1/keys/automation_a' && method === 'DELETE') return Response.json({ ok: true, id: 'automation_a' })
      return undefined
    } })
    // Active keys render from GET /api/v1/keys.
    expect(harness.byId('api-key-list').children.find((row) => row.dataset.apiKeyRow === 'automation_a')).toBeDefined()
    // Creating a key reveals the secret exactly once in the output.
    await harness.clickAction('api-key-create', { out: 'api-key-output' })
    await harness.flush(3)
    expect(harness.byId('api-key-output').textContent).toBe('automation_secret_xyz')
    // Rotate posts to the key's rotate endpoint; revoke deletes the key.
    await harness.clickAction('api-key-rotate', { keyId: 'automation_a', out: 'api-key-output' })
    await harness.flush(3)
    expect(harness.fetchCalls.find((entry) => entry.path === '/api/v1/keys/automation_a/rotate')?.init?.method).toBe('POST')
    await harness.clickAction('api-key-revoke', { keyId: 'automation_a', out: 'api-key-output' })
    await harness.flush(3)
    expect(harness.fetchCalls.find((entry) => entry.path === '/api/v1/keys/automation_a' && entry.init?.method === 'DELETE')).toBeDefined()
  })

  it('REQ-ADM-033 renders and saves MeshLLM and llama.cpp runtime version controls from Settings', async () => {
    const harness = await dashboardHarness({ respond: (path, init) => {
      const method = (init && init.method) || 'GET'
      if (path === '/admin/runtime-versions' && method === 'GET') return Response.json({
        meshllm: { tags: ['v0.73.0', 'v0.72.2'], desired: 'v0.73.0', stale: false },
        llamacpp: { tags: ['b9912', 'b9900'], desired: 'b9900', stale: false }
      })
      if (path === '/admin/runtime-versions' && method === 'POST') return Response.json({ ok: true, desired: { meshllm: 'v0.72.2', llamacpp: 'b9912' } })
      return undefined
    } })

    expect(harness.byId(ADMIN_UI_RUNTIME_VERSION.meshllmSelectId).value).toBe('v0.73.0')
    expect(harness.byId(ADMIN_UI_RUNTIME_VERSION.llamacppSelectId).value).toBe('b9900')
    harness.byId(ADMIN_UI_RUNTIME_VERSION.meshllmSelectId).value = 'v0.72.2'
    harness.byId(ADMIN_UI_RUNTIME_VERSION.llamacppSelectId).value = 'b9912'
    await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    await harness.flush(3)

    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(call, 'saving runtime versions posts to the admin parity endpoint').toBeDefined()
    expect(JSON.parse(String(call?.init?.body))).toEqual({ meshllm: 'v0.72.2', llamacpp: 'b9912' })
  })

  it('REQ-RUN-025 renders and saves the vllm runtime version control from Settings', async () => {
    const harness = await dashboardHarness({ respond: (path, init) => {
      const method = (init && init.method) || 'GET'
      if (path === '/admin/runtime-versions' && method === 'GET') return Response.json({
        meshllm: { tags: ['v0.73.0'], desired: 'v0.73.0', stale: false },
        llamacpp: { tags: ['b9912'], desired: 'b9912', stale: false },
        vllm: { tags: ['v0.27.1', 'v0.27.0'], desired: 'v0.27.1', stale: false }
      })
      if (path === '/admin/runtime-versions' && method === 'POST') return Response.json({ ok: true, desired: { meshllm: 'v0.73.0', llamacpp: 'b9912', vllm: 'v0.27.0' } })
      return undefined
    } })

    expect(harness.byId(ADMIN_UI_RUNTIME_VERSION.vllmSelectId).value).toBe('v0.27.1')
    harness.byId(ADMIN_UI_RUNTIME_VERSION.vllmSelectId).value = 'v0.27.0'
    await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    await harness.flush(3)

    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(call, 'saving runtime versions posts the vllm selection too').toBeDefined()
    expect(JSON.parse(String(call?.init?.body))).toMatchObject({ vllm: 'v0.27.0' })
  })

  it('REQ-ADM-033 renders Strata bundle tags and applies the selection with the other runtime versions', async () => {
    const harness = await dashboardHarness({ respond: (path, init) => {
      if (path !== '/admin/runtime-versions') return undefined
      if (init?.method === 'POST') return Response.json({ ok: true })
      return Response.json({
        meshllm: { tags: ['v0.73.0'], desired: 'v0.73.0', stale: false },
        llamacpp: { tags: ['b9912'], desired: 'b9912', stale: false },
        vllm: { tags: ['v0.27.1'], desired: 'v0.27.1', stale: false },
        strata: { tags: ['v0.2.29', 'v0.2.28'], desired: 'v0.2.29', stale: false, freshForMs: 600_000 }
      })
    } })

    const select = harness.byId('runtime-strata-version-select')
    expect(select.disabled).toBe(false)
    expect(select.children.filter((option) => option.tagName === 'option').map((option) => option.value)).toEqual(['v0.2.29', 'v0.2.28'])
    expect(select.value).toBe('v0.2.29')
    select.value = 'v0.2.28'
    await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    await harness.flush(3)

    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(call, 'the existing apply action saves all four selections').toBeDefined()
    expect(JSON.parse(String(call?.init?.body))).toEqual({ meshllm: 'v0.73.0', llamacpp: 'b9912', vllm: 'v0.27.1', strata: 'v0.2.28' })
  })

  it('REQ-ADM-033 shows an unavailable desired Strata release without applying a fallback', async () => {
    const harness = await dashboardHarness({ respond: (path, init) => {
      if (path !== '/admin/runtime-versions') return undefined
      if (init?.method === 'POST') return Response.json({ ok: true })
      return Response.json({
        meshllm: { tags: ['v0.73.0'], desired: 'v0.73.0', stale: false },
        llamacpp: { tags: ['b9912'], desired: 'b9912', stale: false },
        vllm: { tags: ['v0.27.1'], desired: 'v0.27.1', stale: false },
        strata: { tags: ['v0.2.29'], desired: 'v0.2.28', stale: true }
      })
    } })
    const select = harness.byId(ADMIN_UI_RUNTIME_VERSION.strataSelectId)
    expect(select.children.find((option) => option.value === select.value)?.textContent).toBe('v0.2.28 (unavailable)')
    await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    const saved = harness.fetchCalls.find((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(JSON.parse(String(saved?.init?.body))).not.toHaveProperty('strata')
  })

  it('REQ-ADM-033 keeps stale Strata alternatives visible without applying them', async () => {
    const baseline = 'v0.2.29'
    const desired = 'v0.2.28'
    const alternate = 'v0.2.27'
    const harness = await dashboardHarness({ respond: (path, init) => {
      if (path !== '/admin/runtime-versions') return undefined
      if (init?.method === 'POST') {
        const body = JSON.parse(String(init.body))
        return body.strata === undefined || body.strata === baseline
          ? Response.json({ ok: true }) : Response.json({ error: 'unknown_strata_version' }, { status: 400 })
      }
      return Response.json({
        llamacpp: { tags: ['b9912', 'b9900'], desired: 'b9912', stale: false },
        strata: { tags: [baseline, desired, alternate], desired, stale: true }
      })
    } })
    const select = harness.byId(ADMIN_UI_RUNTIME_VERSION.strataSelectId)
    const selected = select.children.find((option) => option.value === select.value)
    expect.soft(selected?.textContent).toContain(desired)
    expect.soft(selected?.disabled).toBe(true)
    expect.soft(select.children.find((option) => option.textContent.includes(alternate))?.disabled).toBe(true)
    expect.soft(select.children.find((option) => option.value === baseline)?.disabled).toBe(false)
    expect.soft(select.disabled).toBe(false)

    harness.byId(ADMIN_UI_RUNTIME_VERSION.llamacppSelectId).value = 'b9900'
    await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    expect.soft(harness.byId('runtime-version-output').textContent).toBe('Runtime versions saved.')
    select.value = baseline
    await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    const writes = harness.fetchCalls.filter((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(writes.map((entry) => JSON.parse(String(entry.init?.body)))).toEqual([
      { llamacpp: 'b9900' }, { llamacpp: 'b9900', strata: baseline }
    ])
  })

  it.each([
    { offset: 0, rollback: 0, sleep: 0 }, { offset: -60_000, rollback: 0, sleep: 0 },
    { offset: 60_000, rollback: 0, sleep: 0 }, { offset: 0, rollback: 500, sleep: 0 },
    { offset: 0, rollback: 3_000, sleep: 4_000 }
  ])('REQ-ADM-033 omits an expired Strata choice across repeated applies (offset $offset ms, rollback $rollback ms, sleep $sleep ms)', async ({ offset, rollback, sleep }) => {
    const baseline = 'v0.2.29'
    const alternate = 'v0.2.28'
    const fetchedAt = Date.UTC(2026, 11, 6)
    const expiresAt = fetchedAt + 10 * 60 * 1000
    const requestedAt = expiresAt - 1_000 - sleep
    let workerTime = requestedAt
    const clock = vi.spyOn(Date, 'now').mockReturnValue(workerTime + offset)
    const monotonic = vi.spyOn(performance, 'now').mockReturnValue(0)
    let savedStrata = baseline
    const harness = await dashboardHarness({ respond: (path, init) => {
      if (path !== '/admin/runtime-versions') return undefined
      if (init?.method === 'POST') {
        const body = JSON.parse(String(init.body))
        if (body.strata === alternate && workerTime >= expiresAt) return Response.json({ error: 'unknown_strata_version' }, { status: 400 })
        if (body.strata) savedStrata = body.strata
        return Response.json({ ok: true, desired: { strata: savedStrata } })
      }
      const response = Response.json({
        llamacpp: { tags: ['b9912', 'b9900'], desired: 'b9912', stale: false },
        strata: { tags: [baseline, alternate], desired: savedStrata, fetchedAt, freshForMs: Math.max(0, expiresAt - workerTime), stale: workerTime >= expiresAt }
      })
      // Sleep after the Worker generated its response but before the picker renders.
      if (sleep && workerTime === requestedAt) {
        workerTime += sleep
        clock.mockReturnValue(workerTime + offset)
      }
      return response
    } })
    const strata = harness.byId(ADMIN_UI_RUNTIME_VERSION.strataSelectId)
    const llama = harness.byId(ADMIN_UI_RUNTIME_VERSION.llamacppSelectId)
    const apply = () => harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    expect(strata.value).toBe(baseline)
    expect.soft(strata.children.find((option) => option.value === alternate)?.disabled).toBe(false)
    strata.value = alternate
    await apply()
    expect(savedStrata).toBe(alternate)

    await harness.click(harness.query('[data-nav="settings"]'))
    llama.value = 'b9900'
    await harness.click(harness.query('[data-nav="overview"]'))
    expect(harness.byId('settings').dataset.active).toBe('false')
    workerTime = expiresAt
    clock.mockReturnValue(workerTime + offset - rollback)
    monotonic.mockReturnValue(1_000)
    await harness.click(harness.query('[data-nav="settings"]'))
    expect(harness.byId('settings').dataset.active).toBe('true')
    const expectExpiredSelection = () => {
      const selected = strata.children.find((option) => option.value === strata.value)
      expect.soft(selected?.textContent).toContain(alternate)
      expect.soft(selected?.disabled).toBe(true)
    }
    await apply()
    expectExpiredSelection()
    expect.soft(strata.children.find((option) => option.value === baseline)?.disabled).toBe(false)
    expect.soft(harness.byId('runtime-version-output').textContent).toContain('Runtime versions saved.')
    llama.value = 'b9912'
    await apply()
    expectExpiredSelection()
    expect.soft(savedStrata).toBe(alternate)
    strata.value = baseline
    await apply()
    const writes = harness.fetchCalls.filter((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(writes.map((entry) => JSON.parse(String(entry.init?.body)))).toEqual([
      { llamacpp: 'b9912', strata: alternate }, { llamacpp: 'b9900' }, { llamacpp: 'b9912' }, { llamacpp: 'b9912', strata: baseline }
    ])
  })

  it('REQ-ADM-033 preserves a baseline chosen before leaving Settings across expiry', async () => {
    const baseline = 'v0.2.29'
    const alternate = 'v0.2.28'
    const now = Date.UTC(2026, 11, 6)
    const clock = vi.spyOn(Date, 'now').mockReturnValue(now)
    // The monotonic clock can pause during device sleep.
    vi.spyOn(performance, 'now').mockReturnValue(0)
    const harness = await dashboardHarness({ respond: (path, init) => {
      if (path !== '/admin/runtime-versions') return undefined
      if (init?.method === 'POST') return Response.json({ ok: true })
      return Response.json({
        llamacpp: { tags: ['b9912', 'b9900'], desired: 'b9912', stale: false },
        strata: { tags: [baseline, alternate], desired: alternate, stale: false, freshForMs: 1_000 }
      })
    } })
    const strata = harness.byId(ADMIN_UI_RUNTIME_VERSION.strataSelectId)
    expect(strata.value).toBe(alternate)
    await harness.click(harness.query('[data-nav="settings"]'))
    strata.value = baseline
    harness.byId(ADMIN_UI_RUNTIME_VERSION.llamacppSelectId).value = 'b9900'
    await harness.click(harness.query('[data-nav="overview"]'))
    expect(harness.byId('settings').dataset.active).toBe('false')
    clock.mockReturnValue(now + 1_000)
    await harness.click(harness.query('[data-nav="settings"]'))
    expect(harness.byId('settings').dataset.active).toBe('true')
    await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    expect(strata.value).toBe(baseline)
    expect(strata.children.find((option) => option.value === alternate)?.disabled).toBe(true)
    const write = harness.fetchCalls.find((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(JSON.parse(String(write?.init?.body))).toEqual({ llamacpp: 'b9900', strata: baseline })
  })

  it('REQ-ADM-033 does not send an empty runtime update on repeated Apply', async () => {
    const fetchedAt = Date.UTC(2026, 11, 6)
    const expiresAt = fetchedAt + 10 * 60 * 1000
    const clock = vi.spyOn(Date, 'now').mockReturnValue(expiresAt - 1)
    const harness = await dashboardHarness({ respond: (path, init) => {
      if (path !== '/admin/runtime-versions') return undefined
      if (init?.method === 'POST') return Response.json({ error: 'invalid_runtime_versions' }, { status: 400 })
      return Response.json({ strata: { tags: ['v0.2.29', 'v0.2.28'], desired: 'v0.2.28', fetchedAt, freshForMs: 1, stale: false } })
    } })
    clock.mockReturnValue(expiresAt)
    for (let attempt = 0; attempt < 2; attempt++) {
      await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
      expect.soft(harness.byId('runtime-version-output').textContent).toContain('No runtime versions changed.')
    }
    expect(harness.fetchCalls.some((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')).toBe(false)
  })

  it('REQ-ADM-033 shows off-page desired legacy versions and applies Strata without submitting them', async () => {
    const harness = await dashboardHarness({ respond: (path, init) => {
      if (path !== '/admin/runtime-versions') return undefined
      if (init?.method === 'POST') return Response.json({ ok: true })
      return Response.json({
        meshllm: { tags: ['v0.73.0'], desired: 'v0.70.0', stale: false },
        llamacpp: { tags: ['b9912'], desired: 'b9800', stale: false },
        vllm: { tags: ['v0.27.1'], desired: 'v0.26.0', stale: false },
        strata: { tags: ['v0.2.29', 'v0.2.28'], desired: 'v0.2.29', stale: false, freshForMs: 600_000 }
      })
    } })
    const legacy = [
      [ADMIN_UI_RUNTIME_VERSION.meshllmSelectId, 'v0.70.0'],
      [ADMIN_UI_RUNTIME_VERSION.llamacppSelectId, 'b9800'],
      [ADMIN_UI_RUNTIME_VERSION.vllmSelectId, 'v0.26.0']
    ] as const
    const selectedLabel = (id: string) => {
      const select = harness.byId(id)
      return select.children.find((option) => option.tagName === 'option' && option.value === select.value)?.textContent
    }
    for (const [id, desired] of legacy) expect.soft(selectedLabel(id) ?? '').toContain(desired)

    harness.byId(ADMIN_UI_RUNTIME_VERSION.strataSelectId).value = 'v0.2.28'
    await harness.clickAction('runtime-versions-set', { out: 'runtime-version-output' })
    await harness.flush(3)

    const saved = harness.fetchCalls.find((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(saved).toBeDefined()
    expect.soft(JSON.parse(String(saved?.init?.body))).toEqual({ strata: 'v0.2.28' })
    expect(harness.byId('runtime-version-output').textContent).toBe('Runtime versions saved.')
  })

  it('REQ-NODE-014 renders the MeshLLM binary source selector and switches source on change', async () => {
    const harness = await dashboardHarness({ respond: (path, init) => {
      const method = (init && init.method) || 'GET'
      if (path === '/admin/runtime-versions' && method === 'GET') return Response.json({
        meshllm: { tags: ['v0.73.1-codeflare.1'], desired: 'v0.73.1-codeflare.1', stale: false, source: 'fork', forkRepository: 'nikolanovoselec/mesh-llm', officialRepository: 'Mesh-LLM/mesh-llm' },
        llamacpp: { tags: ['b9912'], desired: 'b9912', stale: false }
      })
      if (path === '/admin/runtime-versions' && method === 'POST') return Response.json({ ok: true, source: 'official' })
      return undefined
    } })

    const select = harness.byId(ADMIN_UI_RUNTIME_VERSION.meshllmSourceSelectId)
    expect(select.dataset.sourceAvailable).toBe('true')
    expect(descendants(select).filter((el) => el.dataset.runtimeSourceOption).map((el) => el.dataset.runtimeSourceOption)).toEqual(['official', 'fork'])
    expect(select.value).toBe('fork')

    // Changing the source posts only the source and reloads the version list.
    select.value = 'official'
    await harness.change(select)
    await harness.flush(3)
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/runtime-versions' && entry.init?.method === 'POST')
    expect(call, 'switching source posts to the runtime-versions endpoint').toBeDefined()
    expect(JSON.parse(String(call?.init?.body))).toEqual({ meshllmSource: 'official' })
  })

  it('REQ-NODE-014 hides the binary source selector when no fork is configured', async () => {
    const harness = await dashboardHarness({ respond: (path, init) => {
      const method = (init && init.method) || 'GET'
      if (path === '/admin/runtime-versions' && method === 'GET') return Response.json({
        meshllm: { tags: ['v0.72.2'], desired: 'v0.72.2', stale: false, source: 'official', officialRepository: 'Mesh-LLM/mesh-llm' },
        llamacpp: { tags: ['b9912'], desired: 'b9912', stale: false }
      })
      return undefined
    } })

    const select = harness.byId(ADMIN_UI_RUNTIME_VERSION.meshllmSourceSelectId)
    expect(select.dataset.sourceAvailable).toBe('false')
    expect(select.hidden).toBe(true)
    expect(descendants(select).filter((el) => el.dataset.runtimeSourceOption)).toHaveLength(0)
  })

  it('REQ-ADM-023 loads and saves node name and VRAM settings from the node drawer', async () => {
    const nodes = [{ id: 'node-weak', displayName: 'Old weak node', status: 'online', agentVersion: 'v1.3.0', maxVramGbOverride: 4, metrics: { runtimeState: 'ready', readyModels: ['codeflare-mesh'], gpuMemoryTotalMiB: 8192, gpuMemoryUsedMiB: 4000, tokensPerSecond: 20, activeRequests: 0 } }]
    const harness = await dashboardHarness({ status: statusFixture({ nodes }) })
    await harness.clickAction('node-detail', { nodeId: 'node-weak' })
    // The drawer loads the persisted operator name and current override.
    expect(harness.byId('node-edit-name').value).toBe('Old weak node')
    expect(harness.byId('node-edit-vram').value).toBe('4')
    // Saving posts both operator-owned settings to the node config endpoint.
    harness.byId('node-edit-name').value = 'Mac mini'
    harness.byId('node-edit-vram').value = '2'
    await harness.clickAction('node-config-save', { nodeId: 'node-weak', out: 'node-output' })
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/nodes/node-weak/config')
    expect(JSON.parse(String(call?.init?.body))).toMatchObject({ displayName: 'Mac mini', maxVramGbOverride: 2 })
  })

  it('REQ-ADM-005 validating a custom domain sends the entered hostname', async () => {
    const harness = await dashboardHarness()
    harness.byId('custom-domain').value = 'mesh.example.com'
    await harness.clickAction('custom-domain-validate', { out: 'domain-output' })
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/custom-domain/validate')
    expect(call?.init?.method).toBe('POST')
    expect(JSON.parse(String(call?.init?.body))).toEqual({ hostname: 'mesh.example.com' })
  })

  it('REQ-ADM-008 saving the agent version posts the fleet-wide selection', async () => {
    const harness = await dashboardHarness()
    harness.byId(ADMIN_UI_AGENT_VERSION.selectId).value = 'v1.4.0'
    await harness.clickAction('agent-version-set', { out: 'agent-version-output' })
    const call = harness.fetchCalls.find((entry) => entry.path === '/admin/agent-version')
    expect(call?.init?.method).toBe('POST')
    expect(JSON.parse(String(call?.init?.body))).toEqual({ version: 'v1.4.0' })
  })

  it('REQ-ADM-033 refreshing runtime versions re-reads the version list and repopulates the output', async () => {
    const harness = await dashboardHarness()
    const reads = () => harness.fetchCalls.filter((entry) => entry.path === '/admin/runtime-versions' && (entry.init?.method ?? 'GET') === 'GET')
    const before = reads().length
    harness.byId('runtime-version-output').textContent = ''
    await harness.clickAction('runtime-versions-refresh', { out: 'runtime-version-output' })
    await harness.flush(3)
    expect(reads().length).toBe(before + 1)
    // Populated, not what it says: the wording is copy and the count is the contract.
    expect(harness.byId('runtime-version-output').textContent).not.toBe('')
  })

})
