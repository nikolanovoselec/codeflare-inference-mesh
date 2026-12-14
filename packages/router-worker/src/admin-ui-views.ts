import {
  ADMIN_UI_ACTIONS,
  ADMIN_UI_AGENT_VERSION,
  ADMIN_UI_DRAWER,
  ADMIN_UI_MESHES,
  ADMIN_UI_MESH_HEALTH,
  ADMIN_UI_NAV,
  ADMIN_UI_NODES_TABLE,
  ADMIN_UI_PLAYGROUND,
  ADMIN_UI_RUNTIME_VERSION,
  ADMIN_UI_TOKS_TRACE,
  ADMIN_UI_TOPOLOGY,
  ADMIN_UI_WIZARD
} from './admin-ui-contract'
import { button, commandRow, escapeHtml, field, navItem, output, sectionPanel, stepper, textInput, wizardStep } from './admin-ui-components'

/**
 * The three entry views. Pure composition: structure comes from
 * admin-ui-components, ids and orders from admin-ui-contract, and all
 * dynamic content is rendered client-side from authenticated responses.
 */

function platformSelect(prefix: string): string {
  return `<select id="${prefix}installer-platform" name="platform" data-installer-platform="true" data-prefix="${prefix}"><option value="linux">Linux</option><option value="macos">macOS</option><option value="windows">Windows</option></select>`
}

function emptySlotSelect(slotId: string, selectId: string, name: string, marker: string): string {
  return `<span class="slot" id="${slotId}"><select id="${selectId}" name="${name}" ${marker} disabled></select></span>`
}

function enrollControls(prefix: string): string {
  return `<div class="form-actions">${button({ action: 'setup-token-create', label: 'Create setup token', out: `${prefix}setup-token-output`, prefix })}</div>
${output({ id: `${prefix}setup-token-output`, kind: 'setup-token', extraClass: 'token-grid' })}
<div class="form-grid">${field({ id: `${prefix}installer-platform`, label: 'Platform', control: platformSelect(prefix) })}</div>
<p class="field-hint">Create a token and your install command appears below. Click it to copy, then run it on the machine.</p>
${output({ id: `${prefix}installer-output`, kind: 'installer-command', pre: true, extraClass: 'copyable' })}`
}

function setupHero(): string {
  const stats = [
    { id: 'claim', label: 'Claim', value: 'own the router' },
    { id: 'domain', label: 'Domain', value: 'move to Access' },
    { id: 'access', label: 'Access', value: 'role-gated console' },
    { id: 'route', label: 'Route', value: 'AI Gateway alias' },
    { id: 'node', label: 'Node', value: 'first machine' }
  ]
  return `<section class="dashboard-hero setup-hero" data-setup-hero="true" aria-labelledby="setup-hero-title">
<div class="hero-copy">
<p class="eyebrow">First-run setup</p>
<h1 id="setup-hero-title"><span data-scramble>Codeflare</span> <span class="hero-accent">Inference Mesh</span></h1>
<p>Bring the router under operator control, protect it with Cloudflare Access, connect the serving route, and enroll the first machine.</p>
</div>
<div class="tile-grid hero-stats setup-stats" aria-label="Setup milestones">${stats.map((item) => `<div class="tile" data-setup-stat="${escapeHtml(item.id)}"><strong>${escapeHtml(item.label)}</strong><code>${escapeHtml(item.value)}</code></div>`).join('')}</div>
</section>`
}

export function setupWizardView(active: boolean): string {
  const steps = [
    { step: 'connect', label: 'Connect' },
    { step: 'domain', label: 'Domain' },
    { step: 'access', label: 'Access' },
    { step: 'gateway', label: 'Gateway' },
    { step: 'node', label: 'First node' },
    { step: 'review', label: 'Review' }
  ]
  const connect = wizardStep({
    step: 'connect',
    title: 'Claim this deployment',
    description: 'Claims this router and issues one setup access token. Save it to return to setup until Access is live. Gateway and node credentials appear later, at the steps that use them.',
    active: true,
    body: `<div class="wizard-actions">${button({ action: 'first-run-setup', label: 'Claim deployment', variant: 'primary', out: 'setup-output' })}</div>
${output({ id: 'setup-output', kind: 'setup-tokens', extraClass: 'token-grid' })}
<div class="wizard-actions"><button class="btn" type="button" data-wizard-next id="wizard-continue-connect" hidden>Continue</button></div>
<details class="gate-alt" id="connect-signin"><summary>Already claimed? Sign in</summary>
<form class="signin-form" id="login-form" data-login-form="true">
${field({ id: 'admin-token', label: 'Admin token', control: textInput({ id: 'admin-token', name: 'adminToken', type: 'password', autocomplete: 'current-password' }) })}
<label class="check"><input name="rememberToken" id="remember-token" type="checkbox"> Remember on this device</label>
<button class="btn" type="submit">Sign in</button>
${output({ id: 'login-output', kind: 'login-feedback' })}
</form></details>`
  })
  const domain = wizardStep({
    step: 'domain',
    title: 'Set the custom domain',
    description: 'The console and all mesh traffic move to this hostname permanently. Pick a zone from your account and choose a hostname inside it.',
    body: `<div class="form-grid">
${field({ id: 'wizard-domain-zone', label: 'Zone', control: '<span class="slot" id="wizard-zone-slot"><select id="wizard-domain-zone" name="zoneId" data-zone-select="true" disabled></select></span>', hint: 'Zones load from your Cloudflare account.' })}
${field({ id: 'wizard-domain-hostname', label: 'Hostname', control: textInput({ id: 'wizard-domain-hostname', name: 'hostname', inputmode: 'url', placeholder: 'e.g. mesh.example.com' }) })}
</div>
<div class="wizard-actions"><button class="btn btn-ghost" type="button" data-wizard-back>Back</button>${button({ action: 'setup-domain', label: 'Provision domain', variant: 'primary', out: 'wizard-domain-output' })}</div>
${output({ id: 'wizard-domain-output', kind: 'setup-domain', pre: true })}`
  })
  const access = wizardStep({
    step: 'access',
    title: 'Gate access with roles',
    description: 'Cloudflare Access protects the custom domain. Add admin and, optionally, user identities: an email or an existing Access group name for each. Admins reconfigure everything; users get a read-only console with the playground. Each person signs in with a one-time PIN.',
    body: `<div class="form-grid">
${field({ id: 'wizard-admin-ident', label: 'Admin email or Access group', control: textInput({ id: 'wizard-admin-ident', name: 'adminIdent', placeholder: 'you@example.com or an Access group name' }), hint: 'Admins see and reconfigure everything. At least one is required.' })}
</div>
<div class="wizard-actions"><button class="btn" type="button" data-action="access-ident-add" data-ident-input="wizard-admin-ident" data-ident-list="admin">Add admin</button></div>
<ul class="email-chips" id="wizard-admin-idents" data-ident-chips="admin"></ul>
<div class="form-grid">
${field({ id: 'wizard-user-ident', label: 'User email or Access group (optional)', control: textInput({ id: 'wizard-user-ident', name: 'userIdent', placeholder: 'read-only: dashboard, stats, playground' }), hint: 'Leave empty to let anyone who can pass Access read the console.' })}
</div>
<div class="wizard-actions"><button class="btn" type="button" data-action="access-ident-add" data-ident-input="wizard-user-ident" data-ident-list="user">Add user</button></div>
<ul class="email-chips" id="wizard-user-idents" data-ident-chips="user"></ul>
<div class="wizard-actions"><button class="btn btn-ghost" type="button" data-wizard-back>Back</button>${button({ action: 'setup-access', label: 'Enable Access', variant: 'primary', out: 'wizard-access-output' })}</div>
${output({ id: 'wizard-access-output', kind: 'setup-access', pre: true })}
<div class="handoff-panel" id="wizard-handoff" hidden>
<p>Access is live. Continue setup on the custom domain. This bootstrap page locks when setup finishes.</p>
<a class="btn btn-primary" id="wizard-handoff-link" href="#">Continue on custom domain</a>
</div>`
  })
  const gateway = wizardStep({
    step: 'gateway',
    title: 'Connect AI Gateway',
    description: 'Choose your AI Gateway (or create one) and name the provider. The dynamic route your clients call is created for you. You can also do this later under Routing.',
    body: `<div class="wizard-actions" id="wizard-gateway-empty" hidden>${button({ action: 'gateway-provision-default', label: 'Provision Configuration', variant: 'primary', out: 'wiz-gateway-output' })}</div>
<div class="form-grid" id="wizard-gateway-selects">
${field({ id: 'wiz-gateway-select', label: 'Gateway', control: '<span class="slot" id="wiz-gateway-slot"><select id="wiz-gateway-select" name="gatewayId" data-gateway-select="true" disabled></select></span>' })}
${field({ id: 'wiz-gateway-provider-name', label: 'Provider name', control: textInput({ id: 'wiz-gateway-provider-name', name: 'providerName', value: 'Codeflare Inference Mesh' }), hint: 'The name of the provider created on your AI Gateway.' })}
</div>
<div class="form-grid"><div id="wiz-gateway-new-wrap" hidden>${field({ id: 'wiz-gateway-new', label: 'New gateway name', control: textInput({ id: 'wiz-gateway-new', name: 'newGatewayId', placeholder: 'e.g. inference-mesh' }) })}</div></div>
<p class="field-hint">The dynamic route <code>codeflare-mesh</code> is created for you; you never choose a route or model.</p>
<div class="wizard-actions">${button({ action: 'gateway-sync', label: 'Provision Configuration', variant: 'primary', out: 'wiz-gateway-output', prefix: 'wiz-' })}</div>
${output({ id: 'wiz-gateway-output', kind: 'gateway-sync', pre: true })}
<div class="wizard-actions"><button class="btn btn-ghost" type="button" data-wizard-back>Back</button><button class="btn" type="button" data-wizard-next>Continue</button></div>`
  })
  const node = wizardStep({
    step: 'node',
    title: 'Enroll your first node',
    description: 'Create a short-lived setup token, then run the install command on the machine that will serve inference. You can also do this later under Nodes.',
    body: `${enrollControls('wiz-')}
<div class="wizard-actions"><button class="btn btn-ghost" type="button" data-wizard-back>Back</button><button class="btn" type="button" data-wizard-next>Continue</button></div>`
  })
  const review = wizardStep({
    step: 'review',
    title: 'Review and finish',
    description: 'What this router knows so far. Finishing locks the bootstrap origin; everything stays adjustable from the dashboard.',
    body: `<div class="tile-grid" id="review-summary"></div>
<div class="wizard-actions"><button class="btn btn-ghost" type="button" data-wizard-back>Back</button>${button({ action: 'setup-complete', label: 'Finish setup', variant: 'primary', out: 'wizard-complete-output' })}</div>
${output({ id: 'wizard-complete-output', kind: 'setup-complete', pre: true })}`
  })
  return `<section class="view view-gate" id="view-setup" data-wizard="${escapeHtml(ADMIN_UI_WIZARD.steps.join(' '))}"${active ? '' : ' hidden'} aria-label="Guided setup">
<div class="gate-flow">${setupHero()}<div class="setup-layout"><aside class="setup-rail" aria-label="Setup progress">${stepper(steps, 'connect')}</aside><div class="setup-panels">${connect}${domain}${access}${gateway}${node}${review}</div></div></div>
</section>`
}

function dashboardHero(): string {
  return `<section class="dashboard-hero" id="dashboard-hero" data-dashboard-hero="true" aria-labelledby="dashboard-hero-title">
<div class="hero-copy">
<p class="eyebrow">Operator console</p>
<h1 id="dashboard-hero-title"><span data-scramble>Codeflare</span> <span class="hero-accent">Inference Mesh</span></h1>
<p>Direct llama.cpp speed, MeshLLM routing, and fleet state in one operator console.</p>
</div>
<div class="tile-grid hero-stats" id="overview-tiles" data-output="status" aria-label="Fleet status"><p class="empty-note">Status loads automatically.</p></div>
</section>`
}

function overviewSection(): string {
  return sectionPanel({
    id: 'overview',
    title: 'Overview',
    description: 'Live state of the router, meshes, and machines.',
    actions: button({ action: 'status-refresh', label: 'Refresh', variant: 'primary' }),
    active: true,
    body: `<div class="topology" id="${ADMIN_UI_TOPOLOGY.containerId}">
<div class="topo-controls"><label for="${ADMIN_UI_TOPOLOGY.meshSelectId}">Mesh</label><span class="slot"><select id="${ADMIN_UI_TOPOLOGY.meshSelectId}" name="topologyMesh" data-topo-mesh-select="true"><option value="all">All</option></select></span></div>
<p class="topo-caption" id="${ADMIN_UI_TOPOLOGY.captionId}" data-output="topology-caption"></p>
<div class="toks-trace" id="${ADMIN_UI_TOKS_TRACE.containerId}" data-output="toks-trace" role="img" aria-label="Tokens per second, rolling window"></div>
<div class="topo-canvas" id="${ADMIN_UI_TOPOLOGY.canvasId}" data-output="topology" role="group" aria-label="Mesh topology"></div>
<div class="topo-list" id="${ADMIN_UI_TOPOLOGY.listId}" data-output="topology-list"></div>
</div>
<div class="subpanel"><h3>Mesh status</h3><div class="mesh-cards" id="overview-mesh"></div></div>`
  })
}

function nodesSection(): string {
  return sectionPanel({
    id: 'nodes',
    title: 'Nodes',
    description: 'The machines running your models. Serving = runtime ready and private inference path reachable. Preparing = downloading, loading, or awaiting a reachability check. Disconnected = checked in, but the router cannot reach a ready inference endpoint. Offline = has not checked in. Error = needs attention.',
    actions: button({ action: 'status-refresh', label: 'Refresh', variant: 'primary' }),
    body: `<div class="node-filters form-actions" role="group" aria-label="Filter machines">
<button class="btn btn-ghost" type="button" id="node-filter-all" data-action="nodes-filter" data-filter="all" aria-current="page">All</button>
<button class="btn btn-ghost" type="button" id="node-filter-ready" data-action="nodes-filter" data-filter="ready">Serving</button>
<button class="btn btn-ghost" type="button" id="node-filter-active" data-action="nodes-filter" data-filter="active">Not serving</button>
<button class="btn btn-ghost" type="button" id="node-filter-offline" data-action="nodes-filter" data-filter="offline">Offline</button>
<label for="node-search">Search</label>
<input class="node-search" id="node-search" type="search" name="nodeSearch" placeholder="Search machines…" data-node-search="true">
</div>
<div class="table-wrap"><table class="nodes-table" data-output="nodes-table">
<thead><tr>${ADMIN_UI_NODES_TABLE.columns.map((column) => `<th scope="col"><button class="sort-btn" type="button" data-action="nodes-sort" data-sort="${column}">${column === 'vram' ? 'VRAM' : column}</button></th>`).join('')}</tr></thead>
<tbody id="${ADMIN_UI_NODES_TABLE.bodyId}"><tr><td class="empty-note" colspan="${ADMIN_UI_NODES_TABLE.columns.length}">Nodes appear here once enrolled.</td></tr></tbody>
</table></div>
${output({ id: 'node-output', kind: 'node-revoke', pre: true })}
<div class="subpanel"><h3>Enroll a node</h3>${enrollControls('')}</div>`
  })
}

/** Native details/summary disclosure: the summary is the styled action button, the body its revealed content. */
function disclosure(input: { id: string; action: string; label: string; body: string }): string {
  return `<details class="disclosure" id="${input.id}">
<summary class="btn btn-primary" data-disclosure="${input.action}">${input.label}</summary>
<div class="disclosure-body">
${input.body}
</div></details>`
}

function meshesCard(): string {
  return `<div class="subpanel"><div class="card-head"><h3>Meshes</h3>
${disclosure({
    id: 'mesh-add-details',
    action: 'mesh-add',
    label: '+ Mesh',
    body: `<label for="${ADMIN_UI_MESHES.nameInputId}">Mesh name</label>
<div class="form-actions mesh-add-row"><input id="${ADMIN_UI_MESHES.nameInputId}" name="meshName" type="text" placeholder="e.g. Development" autocomplete="off">${button({ action: 'mesh-create', label: 'Add', variant: 'primary', out: ADMIN_UI_MESHES.outputId })}</div>
<span class="field-hint">Letters only. The mesh answers at codeflare-mesh-&lt;name&gt;.</span>`
  })}</div>
<p class="field-hint">Group machines into meshes and give each group its own model. Every mesh answers at its own route.</p>
<div class="row-list" id="${ADMIN_UI_MESHES.listId}" data-output="meshes"><p class="empty-note">Meshes appear here after you sign in.</p></div>
${output({ id: ADMIN_UI_MESHES.outputId, kind: 'mesh', pre: true })}</div>`
}

function addModelCard(): string {
  return disclosure({
    id: 'model-add-details',
    action: 'model-add',
    label: '+ Model',
    body: `<p class="field-hint">Add a model reference and choose its runtime. MeshLLM can run single-machine or split models; llama.cpp is direct and cache-local for single-machine coding sessions.</p>
<div class="form-grid">
${field({ id: 'model-add-name', label: 'Name', control: textInput({ id: 'model-add-name', name: 'name', placeholder: 'e.g. Fast Coder' }), hint: 'Shown in the console. Leave blank to name it after the model file.' })}
${field({ id: 'model-add-mode', label: 'Serving', control: '<span class="slot"><select id="model-add-mode" name="mode" data-model-add-mode="true"><option value="single">Single machine (full model each)</option><option value="split">Split across machines</option></select></span>' })}
${field({ id: 'model-add-runtime', label: 'Runtime', control: '<span class="slot"><select id="model-add-runtime" name="runtime" data-model-add-runtime="true"><option value="meshllm">mesh-llm (mesh / split)</option><option value="llamacpp">llama.cpp (direct cache-local)</option><option value="vllm">vLLM (direct CUDA)</option><option value="strata">Strata (direct CUDA)</option></select></span>', hint: 'llama.cpp is for single-machine coding sessions and requires body.user. vLLM serves Hugging Face repos directly on Linux + NVIDIA CUDA machines. Strata serves supported catalog builds or compatible split GGUF weights on a single Linux CUDA machine. Split serving always uses mesh-llm.' })}
</div>
<div class="form-grid">
${field({ id: 'model-add-ref', label: 'Model reference', control: textInput({ id: 'model-add-ref', name: 'modelRef', placeholder: 'e.g. unsloth/Qwen3-14B-GGUF:Q4_K_M' }), hint: 'The Hugging Face model to serve. The reference format follows the selected runtime.' })}
</div>
<div id="model-add-revision-field" hidden>
${field({ id: 'model-add-revision', label: 'Hugging Face revision (optional)', control: textInput({ id: 'model-add-revision', name: 'revision', placeholder: 'Commit SHA, tag, or branch', describedBy: true }), hint: 'Use a full commit SHA to pin exact weights without a revision lookup. Leave blank to resolve main.' })}
</div>
<div class="model-sources" id="model-add-sources" data-model-sources="single">
<h4>Where to find models</h4>
<p class="source-format" data-source-format="gguf">Reference format: <code>repo:quant</code> — for example <code>unsloth/Qwen3-14B-GGUF:Q4_K_M</code></p>
<p class="source-format" data-source-format="vllm">Reference format: <code>owner/repo</code>, no <code>:quant</code> suffix — for example <code>Qwen/Qwen3.8-27B-FP8</code></p>
<p class="source-format" data-source-format="strata">Reference format: <code>family:build</code> (e.g. <code>qwen4-35b-a3b:UD-IQ4_XS</code>) or <code>owner/repo:quant</code> for a compatible Qwen4 GGUF pair.</p>
${commandRow({ id: 'model-source-gguf', title: 'Unsloth GGUF', description: 'Ready-to-serve model files for single-machine serving. Pick a model, copy its repo:quant reference, paste it above.', actions: '<a class="btn" id="model-add-search-single" href="https://huggingface.co/unsloth?search_models=GGUF" target="_blank" rel="noopener">Browse Unsloth</a>' })}
${commandRow({ id: 'model-source-vllm', title: 'vLLM-servable repositories', description: 'vLLM loads safetensors repositories straight from Hugging Face — paste the repository id without a :quant suffix. GGUF files belong to the llama.cpp runtime.', actions: '<a class="btn" id="model-add-search-vllm" href="https://huggingface.co/models?library=safetensors&amp;pipeline_tag=text-generation&amp;sort=downloads" target="_blank" rel="noopener">Browse models</a>' })}
${commandRow({ id: 'model-source-layers', title: 'mesh-llm layer packages', description: 'Pre-split models for serving one model across several machines.', actions: '<a class="btn" id="model-add-search-split" href="https://huggingface.co/meshllm" target="_blank" rel="noopener">Browse packages</a>' })}
${commandRow({ id: 'model-source-split-guide', title: 'Prepare your own split model', description: 'Turn any model into layer packages with the splitter tool.', actions: '<a class="btn" id="model-add-split-guide" href="https://github.com/Mesh-LLM/hf-mesh-skippy-splitter" target="_blank" rel="noopener">Open guide</a>' })}
</div>
<div class="form-actions">${button({ action: 'model-add', label: 'Add', variant: 'primary', out: 'model-add-output' })}</div>
${output({ id: 'model-add-output', kind: 'model-add', pre: true })}`
  })
}

function modelsSection(): string {
  return sectionPanel({
    id: 'models',
    title: 'Mesh & Models',
    description: 'The AI models your machines can run, grouped into meshes. Deploy a model to serve it in its mesh; open Manage to rename it, move it, or see the machines running it.',
    body: `<p class="banner" id="${ADMIN_UI_MESH_HEALTH.bannerId}" data-mesh-key-banner="true" hidden>A required Worker secret (<code>MESH_STATE_KEY</code>) is missing, so machines cannot form a mesh to share a model. Set it in the deployment and redeploy.</p>
<div class="subpanel"><div class="card-head"><h3>Models</h3>
${addModelCard()}</div>
<div class="row-list" id="profile-list" data-output="profiles"><p class="empty-note">Your models appear here after you sign in. Deploy one to start serving it.</p></div>
${output({ id: 'models-output', kind: 'models', pre: true })}</div>
${meshesCard()}`
  })
}

function routingSection(): string {
  return sectionPanel({
    id: 'routing',
    title: 'Routing',
    description: 'How requests reach your models through the AI Gateway. Connected resources stay visible here; changes are synced through Cloudflare for you.',
    body: `<div class="subpanel"><h3>AI Gateway</h3>
<div class="state-card is-empty" id="gateway-current"><span class="state-label">AI Gateway</span><span class="state-value">Not connected yet</span></div>
<p class="field-hint">Choose the gateway that should expose <code>codeflare-mesh</code>. The route and provider stay managed by the router.</p>
<div class="wizard-actions" id="rt-gateway-empty" hidden>${button({ action: 'gateway-provision-default', label: 'Provision Gateway', variant: 'primary', out: 'gateway-output' })}</div>
<div class="form-grid" id="rt-gateway-selects">
${field({ id: 'rt-gateway-select', label: 'Gateway', control: '<span class="slot" id="rt-gateway-slot"><select id="rt-gateway-select" name="gatewayId" data-gateway-select="true" disabled></select></span>' })}
${field({ id: 'rt-gateway-provider-name', label: 'Provider name', control: textInput({ id: 'rt-gateway-provider-name', name: 'providerName', value: 'Codeflare Inference Mesh' }), hint: 'The provider created on your AI Gateway. Copy its API key below into the provider API Key field.' })}
</div>
<div class="form-grid"><div id="rt-gateway-new-wrap" hidden>${field({ id: 'rt-gateway-new', label: 'New gateway name', control: textInput({ id: 'rt-gateway-new', name: 'newGatewayId', placeholder: 'e.g. inference-mesh' }) })}</div></div>
<div class="form-actions">${button({ action: 'gateway-sync', label: 'Provision Gateway', variant: 'primary', out: 'gateway-output', prefix: 'rt-' })}</div>
${output({ id: 'gateway-output', kind: 'gateway-sync', pre: true })}</div>`
  })
}

function playgroundSection(): string {
  return sectionPanel({
    id: 'playground',
    title: 'Playground',
    description: 'Send a test prompt to your models and watch the answer stream back.',
    body: `<div class="form-grid">
${field({ id: ADMIN_UI_PLAYGROUND.targetSelectId, label: 'Target', control: emptySlotSelect(ADMIN_UI_PLAYGROUND.targetSlotId, ADMIN_UI_PLAYGROUND.targetSelectId, 'playgroundTarget', 'data-playground-target-select="true"'), hint: 'Where to send the test: the router directly, or one of your AI Gateways.' })}
${field({ id: ADMIN_UI_PLAYGROUND.selectId, label: 'Model or route', control: emptySlotSelect(ADMIN_UI_PLAYGROUND.slotId, ADMIN_UI_PLAYGROUND.selectId, 'playgroundModel', 'data-playground-model-select="true"'), hint: 'The direct target lists your switched-on models; a gateway target lists the dynamic routes on that gateway.' })}
</div>
${field({ id: ADMIN_UI_PLAYGROUND.promptId, label: 'Prompt', control: `<textarea class="prompt-input" id="${ADMIN_UI_PLAYGROUND.promptId}" name="prompt" rows="4" placeholder="Ask the mesh something to verify the full path."></textarea>` })}
${field({ id: ADMIN_UI_PLAYGROUND.toolsId, label: 'Tools (JSON, optional)', control: `<textarea class="prompt-input" id="${ADMIN_UI_PLAYGROUND.toolsId}" name="tools" rows="3" placeholder='[{"type":"function","function":{"name":"get_weather","parameters":{}}}]'></textarea>`, hint: 'Paste an OpenAI-format tools array to reproduce an agentic (tool-calling) request on the real route. Leave blank for a plain chat.' })}
${field({ id: ADMIN_UI_PLAYGROUND.maxTokensId, label: 'Max tokens', control: textInput({ id: ADMIN_UI_PLAYGROUND.maxTokensId, name: 'maxTokens', type: 'number', min: 1, placeholder: '2048' }), hint: 'Cap on the response length so a runaway generation is bounded. Blank uses the model default.' })}
<div class="form-actions">${button({ action: ADMIN_UI_PLAYGROUND.sendAction, label: 'Send prompt', variant: 'primary', out: ADMIN_UI_PLAYGROUND.outputId })}${button({ action: ADMIN_UI_PLAYGROUND.stopAction, label: 'Stop', variant: 'ghost', out: ADMIN_UI_PLAYGROUND.outputId })}</div>
${commandRow({ id: 'playground-speed', title: 'Direct router Speed Test', description: 'Runs one bounded request against the inference router, then refreshes the hero throughput summary.', chips: [{ kind: 'endpoint', label: 'POST /admin/playground/speed-test' }, { kind: 'scope', label: 'admin' }, { kind: 'status', label: 'direct' }], actions: button({ action: ADMIN_UI_PLAYGROUND.speedAction, label: 'Speed test', variant: 'ghost', out: ADMIN_UI_PLAYGROUND.speedOutputId }) })}
<div class="subpanel">
${commandRow({ id: 'playground-long-context', title: 'Long-context test', description: 'Calibrate with one synthetic request, then test four concurrent streams. Qualification requires at least 262,144 reported input tokens per stream. Use an idle four-slot native Strata node. When available, Strata timing shows queue, prompt-read start, and first token. Its request order is separate from the stream results.', chips: [{ kind: 'scope', label: 'admin' }, { kind: 'status', label: 'direct' }], actions: button({ action: ADMIN_UI_PLAYGROUND.longAction, label: 'Run long-context test', variant: 'ghost', out: ADMIN_UI_PLAYGROUND.speedOutputId }) })}
<div class="form-grid">
${field({ id: ADMIN_UI_PLAYGROUND.longPromptCharsId, label: 'Synthetic prompt characters per stream', control: textInput({ id: ADMIN_UI_PLAYGROUND.longPromptCharsId, name: 'longPromptChars', type: 'number', value: '131072', min: 8192, max: 1850000 }), hint: 'Characters are not tokens. Use the reported token count to calibrate before increasing load.' })}
${field({ id: ADMIN_UI_PLAYGROUND.longStreamsId, label: 'Streams', control: `<select id="${ADMIN_UI_PLAYGROUND.longStreamsId}"><option value="1">1 · Calibration</option><option value="4">4 · Concurrent</option></select>` })}
</div></div>
${output({ id: ADMIN_UI_PLAYGROUND.outputId, kind: 'playground', pre: true })}
${output({ id: ADMIN_UI_PLAYGROUND.speedOutputId, kind: 'playground-speed', pre: true })}`
  })
}

// Pinned to develop: integration deploys build from develop, so the linked docs always
// describe the console actually serving the link.
const API_REFERENCE_DOCS_URL = 'https://github.com/nikolanovoselec/codeflare-inference-mesh/blob/develop/documentation/lanes/api-reference-admin.md'

function apiReferenceDocsHref(method: string, path: string): string {
  const anchor = `${method} ${path}`
    .toLowerCase()
    .replace(/[{}]/g, '')
    .replace(/[^a-z0-9 -]/g, '')
    .trim()
    .replace(/\s+/g, '-')
  return `${API_REFERENCE_DOCS_URL}#${anchor}`
}

function settingsSection(): string {
  const apiRows = ADMIN_UI_ACTIONS
    .map((action) => `<span class="api-row" data-api-reference="${escapeHtml(action.id)}"><code>${action.method} ${escapeHtml(action.path)}${action.auth === 'admin' ? ' · admin' : ''}</code><a data-api-docs-link="${escapeHtml(action.id)}" href="${escapeHtml(apiReferenceDocsHref(action.method, action.path))}" target="_blank" rel="noopener noreferrer">Docs</a></span>`)
    .join('')
  return sectionPanel({
    id: 'settings',
    title: 'Settings',
    description: 'Machine software version, custom domain, activity log, session, and recovery.',
    body: `<h3>Machine software version</h3>
<div class="form-actions">${button({ action: 'agent-versions-refresh', label: 'Load available versions' })}</div>
${field({ id: ADMIN_UI_AGENT_VERSION.selectId, label: 'Version to run on every machine', control: emptySlotSelect(ADMIN_UI_AGENT_VERSION.slotId, ADMIN_UI_AGENT_VERSION.selectId, 'agentVersion', 'data-agent-version-select="true" data-stale="false"'), hint: 'Each machine updates to this version the next time it checks in.' })}
<div class="form-actions">${button({ action: 'agent-version-set', label: 'Apply to all machines', out: 'agent-version-output' })}</div>
${output({ id: 'agent-version-output', kind: 'agent-version', pre: true })}
<div class="subpanel"><h3>Runtime binaries</h3>
<p class="field-hint">Choose which runtime releases machines install. Each node downloads and manages its runtime at check-in; binaries are not bundled with the agent.</p>
<div class="form-actions">${button({ action: 'runtime-versions-refresh', label: 'Load runtime versions', out: 'runtime-version-output' })}</div>
${field({ id: ADMIN_UI_RUNTIME_VERSION.meshllmSourceSelectId, label: 'MeshLLM binary source', control: `<select id="${ADMIN_UI_RUNTIME_VERSION.meshllmSourceSelectId}" name="meshllmSource" data-runtime-source-select="meshllm" data-source-available="false" hidden disabled></select>`, hint: 'Switch the MeshLLM releases the fleet pulls between the official upstream and your configured fork. Appears only when a fork is configured.' })}
<span class="slot" id="${ADMIN_UI_RUNTIME_VERSION.slotId}"><div class="form-grid">
${field({ id: ADMIN_UI_RUNTIME_VERSION.meshllmSelectId, label: 'MeshLLM version', control: emptySlotSelect(`${ADMIN_UI_RUNTIME_VERSION.slotId}-meshllm`, ADMIN_UI_RUNTIME_VERSION.meshllmSelectId, 'meshllmVersion', 'data-runtime-version-select="meshllm" data-stale="false"'), hint: 'Used by split and mesh-served profiles.' })}
${field({ id: ADMIN_UI_RUNTIME_VERSION.llamacppSelectId, label: 'llama.cpp version', control: emptySlotSelect(`${ADMIN_UI_RUNTIME_VERSION.slotId}-llamacpp`, ADMIN_UI_RUNTIME_VERSION.llamacppSelectId, 'llamacppVersion', 'data-runtime-version-select="llamacpp" data-stale="false"'), hint: 'Used by direct single-node profiles with session cache affinity.' })}
${field({ id: ADMIN_UI_RUNTIME_VERSION.vllmSelectId, label: 'vLLM version', control: emptySlotSelect(`${ADMIN_UI_RUNTIME_VERSION.slotId}-vllm`, ADMIN_UI_RUNTIME_VERSION.vllmSelectId, 'vllmVersion', 'data-runtime-version-select="vllm" data-stale="false"'), hint: 'Used by direct vLLM profiles on Linux + NVIDIA CUDA machines.' })}
${field({ id: ADMIN_UI_RUNTIME_VERSION.strataSelectId, label: 'Strata release', control: emptySlotSelect(`${ADMIN_UI_RUNTIME_VERSION.slotId}-strata`, ADMIN_UI_RUNTIME_VERSION.strataSelectId, 'strataVersion', 'data-runtime-version-select="strata" data-stale="false"'), hint: 'Selects a signed bundle of Strata Control and engines for supported Linux and NVIDIA CUDA hosts.' })}
</div></span>
<div class="form-actions">${button({ action: 'runtime-versions-set', label: 'Apply runtime versions', out: 'runtime-version-output' })}</div>
${output({ id: 'runtime-version-output', kind: 'runtime-version', pre: true })}</div>
<div class="subpanel"><h3>API keys</h3>
<p class="field-hint">Create a key to operate the mesh over the <code>/api/v1</code> API. The secret is shown once, so copy it immediately. Rotate issues a fresh secret and retires the old one; revoke disables a key immediately.</p>
<div class="form-actions">${button({ action: 'api-key-create', label: 'Create API key', out: 'api-key-output' })}</div>
${output({ id: 'api-key-output', kind: 'api-key', pre: true, extraClass: 'copyable' })}
<div class="key-list" id="api-key-list"><p class="empty-note">API keys appear here after you create one.</p></div></div>
<div class="subpanel"><h3>Offline machines</h3>
${field({ id: 'prune-seconds', label: 'Remove a machine after it is offline for (seconds)', control: textInput({ id: 'prune-seconds', name: 'offlinePruneSeconds', type: 'number', min: 0 }), hint: 'A removed machine must re-enroll. 0 keeps offline machines forever. Example: 3600 = one hour, 2592000 = 30 days.' })}
<div class="form-actions">${button({ action: 'settings-save', label: 'Save', out: 'settings-output' })}</div>
${output({ id: 'settings-output', kind: 'settings', pre: true })}</div>
<div class="subpanel"><h3>Custom domain</h3>
<div class="state-card is-empty" id="custom-domain-current"><span class="state-label">Custom domain</span><span class="state-value">Not set yet</span></div>
<div class="form-grid">
${field({ id: 'custom-domain', label: 'Public address', control: textInput({ id: 'custom-domain', name: 'hostname', inputmode: 'url', placeholder: 'e.g. mesh.example.com' }), hint: 'Enter only the hostname. The matching Cloudflare zone is resolved automatically.' })}
</div>
<div class="form-actions">${button({ action: 'custom-domain-validate', label: 'Connect domain', out: 'domain-output' })}</div>
${output({ id: 'domain-output', kind: 'custom-domain', pre: true })}</div>
<div class="subpanel"><h3>Activity log</h3><div class="feed" id="audit-log"><p class="empty-note">Activity appears here after you sign in.</p></div></div>
<div class="subpanel"><h3>Session</h3><p class="empty-note">The admin token lives only in this browser's storage.</p><div class="form-actions">${button({ action: 'sign-out', label: 'Sign out and forget token', variant: 'ghost' })}</div></div>
<div class="subpanel"><h3>Recovery</h3><p class="empty-note">Lost the admin token? <code>POST /admin/recovery/reset</code> with the <code>ADMIN_RECOVERY_TOKEN</code> Worker secret mints a replacement.</p></div>
<div class="subpanel"><details><summary>API reference</summary><div class="api-list">${apiRows}</div></details></div>`
  })
}

export function dashboardView(active: boolean): string {
  const navItems = [
    navItem({ section: 'overview', label: 'Overview', hint: 'Live mesh health', current: true }),
    navItem({ section: 'nodes', label: 'Nodes', hint: 'Runtime roles' }),
    navItem({ section: 'models', label: 'Mesh & Models', hint: 'Meshes and models' }),
    navItem({ section: 'routing', label: 'Routing', hint: 'Gateway and domain' }),
    navItem({ section: 'playground', label: 'Playground', hint: 'Probe a route' }),
    navItem({ section: 'settings', label: 'Settings', hint: 'Versions and keys' })
  ].join('')
  return `<div class="view dash" id="view-dashboard"${active ? '' : ' hidden'}>
${dashboardHero()}
<nav class="side-nav" aria-label="Console sections" data-nav-sections="${escapeHtml(ADMIN_UI_NAV.sections.join(' '))}">${navItems}</nav>
<div class="mobile-menu" id="mobile-menu" aria-label="Console sections" data-mobile-menu="${escapeHtml(ADMIN_UI_NAV.sections.join(' '))}" hidden>${navItems}</div>
<div class="sections">${overviewSection()}${nodesSection()}${modelsSection()}${routingSection()}${playgroundSection()}${settingsSection()}</div>
<aside class="drawer" id="${ADMIN_UI_DRAWER.containerId}" role="dialog" aria-labelledby="${ADMIN_UI_DRAWER.titleId}" hidden>
<div class="drawer-head"><h2 id="${ADMIN_UI_DRAWER.titleId}"></h2><button class="btn btn-ghost" type="button" data-action="${ADMIN_UI_DRAWER.closeAction}">Close</button></div>
<div class="drawer-body" id="${ADMIN_UI_DRAWER.bodyId}"></div>
</aside>
</div>`
}

/**
 * Standalone page served on non-custom-domain hostnames after setup
 * completes (REQ-ADM-014). Deliberately free of the admin-ui-config
 * script: the bootstrap origin stops being a console entirely.
 */
export function consoleMovedHtml(hostname: string): string {
  const consoleUrl = `https://${escapeHtml(hostname)}/admin`
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>codeflare / inference-mesh</title>
<style>body{margin:0;display:grid;place-items:center;min-height:100vh;background:#09090b;color:#e4e4e7;font-family:'JetBrains Mono',ui-monospace,SFMono-Regular,Menlo,monospace}main{max-width:34rem;padding:2rem;text-align:center}h1{font-size:1.125rem;font-weight:600;margin:0 0 .75rem}p{font-size:.875rem;line-height:1.6;color:#a1a1aa;margin:0 0 1rem}a{color:#ff5c3c;text-decoration:none;word-break:break-all}a:hover{text-decoration:underline}</style>
</head>
<body>
<main data-view="moved">
<h1>Console has moved</h1>
<p>This origin is bootstrap-only. The operator console and all mesh traffic live on the custom domain.</p>
<p><a href="${consoleUrl}">${consoleUrl}</a></p>
</main>
</body>
</html>`
}
