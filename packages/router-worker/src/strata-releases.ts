export const STRATA_RELEASE_REPOSITORY = 'Niko1221/Strata'
export const DEFAULT_STRATA_VERSION = 'v0.2.29'

const RELEASE_DOWNLOAD = `https://github.com/${STRATA_RELEASE_REPOSITORY}/releases/download/`
const FEED_NAME = 'strata-feed.json'
const SIGNATURE_NAME = `${FEED_NAME}.sig`
// Publisher's Ed25519 feed key (upstream source 3f72fa28), not a runtime override.
const KEY_ID = '5d1bc23abbeffd0d'
const PUBLIC_KEY = 'KjnXZB0T1r3dmBNot8h+c4rTicRtllg1LH9fUlTw4ZY='
const RELEASE_PAGE_SIZE = 20
const MAX_CANDIDATES = 5
const MAX_LIST_BYTES = 2 * 1024 * 1024
const MAX_FEED_BYTES = 256 * 1024
const MAX_SIGNATURE_BYTES = 1024
const PLATFORM = 'linux-x86_64'
// Keep the supported publisher release line and bundle shape aligned with the node installer.
const RELEASE_TAG = /^v0\.2\.(0|[1-9]\d{0,8})$/
const COMPONENT_VERSION = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/
const SHA256 = /^[a-f0-9]{64}$/
const NVIDIA_ARCH = /^(sm|compute)_\d{2,3}$/

export function isStrataReleaseTag(value: unknown): value is string {
  return typeof value === 'string' && RELEASE_TAG.test(value)
}

/** Discover bundle tags only, never individual app or component versions. */
export async function fetchStrataReleaseTags(fetcher: typeof fetch): Promise<readonly string[] | undefined> {
  try {
    const signal = AbortSignal.timeout(8000)
    const bytes = await readBounded(await fetcher(`https://api.github.com/repos/${STRATA_RELEASE_REPOSITORY}/releases?per_page=${RELEASE_PAGE_SIZE}`, {
      headers: { accept: 'application/vnd.github+json', 'user-agent': 'codeflare-inference-mesh-router' }, signal
    }), MAX_LIST_BYTES)
    const releases = list(parseJson(bytes))
    const candidates = new Set<string>()
    for (const raw of releases.slice(0, RELEASE_PAGE_SIZE)) {
      const release = object(raw)
      const tag = release?.tag_name
      if (!isStrataReleaseTag(tag) || tag === DEFAULT_STRATA_VERSION || release?.draft !== false || release.prerelease !== false ||
          typeof release.published_at !== 'string' || !Number.isFinite(Date.parse(release.published_at))) continue
      const assets = Array.isArray(release.assets) ? release.assets : []
      if (!assets.some((asset) => object(asset)?.name === FEED_NAME) || !assets.some((asset) => object(asset)?.name === SIGNATURE_NAME)) continue
      candidates.add(tag)
      if (candidates.size === MAX_CANDIDATES) break
    }
    const verified = await Promise.all([...candidates].map(async (tag) => await compatibleRelease(tag, fetcher, signal) ? [tag] : []))
    return [DEFAULT_STRATA_VERSION, ...verified.flat()]
  } catch {
    return undefined
  }
}

async function compatibleRelease(tag: string, fetcher: typeof fetch, signal: AbortSignal): Promise<boolean> {
  // Never use links supplied by release metadata. A temporary transport error
  // invalidates this refresh; a missing or invalid signed asset excludes its tag.
  const base = `${RELEASE_DOWNLOAD}${tag}/`
  const [feedBytes, signatureBytes] = await Promise.all([
    fetcher(base + FEED_NAME, { signal }).then((response) => readReleaseAsset(response, MAX_FEED_BYTES)),
    fetcher(base + SIGNATURE_NAME, { signal }).then((response) => readReleaseAsset(response, MAX_SIGNATURE_BYTES))
  ])
  if (!feedBytes || !signatureBytes) return false
  try {
    const signature = object(parseJson(signatureBytes))
    if (signature?.alg !== 'ed25519' || signature.key_id !== KEY_ID || typeof signature.value !== 'string') return false
    const detached = fromBase64(signature.value)
    if (detached.byteLength !== 64) return false
    const key = await crypto.subtle.importKey('raw', fromBase64(PUBLIC_KEY), 'Ed25519', false, ['verify'])
    if (!await crypto.subtle.verify('Ed25519', key, detached, feedBytes)) return false
    const feed = object(parseJson(feedBytes))
    if (feed?.schema_version !== 1 || feed.feed !== 'strata-updates' || feed.channel !== 'stable' ||
        object(feed.app)?.version !== tag.slice(1)) return false
    const control = object(feed.control)
    return packageFor(list(control?.packages), tag, 'control', control?.version) &&
      packageFor(list(object(feed.shape_engines)?.packages), tag, 'q4-lite') &&
      packageFor(list(object(feed.engine)?.packages), tag, 'engine')
  } catch {
    return false
  }
}

function packageFor(packages: unknown[], tag: string, component: 'control' | 'q4-lite' | 'engine', controlVersion?: unknown): boolean {
  const matching = packages.map(object).filter((pkg) => pkg?.platform === PLATFORM &&
    (component === 'control' || (pkg.backend === 'cuda' && pkg.variant === 'cuda13' &&
      (component === 'q4-lite' ? pkg.shape === 'q4_lite' : pkg.shape === undefined || pkg.shape === ''))))
  if (matching.length !== 1) return false
  const pkg = matching[0]!
  const version = component === 'control' ? controlVersion : pkg.version
  if (typeof version !== 'string' || !COMPONENT_VERSION.test(version) || pkg.format !== 'tar.gz' ||
      typeof pkg.sha256 !== 'string' || !SHA256.test(pkg.sha256) ||
      !positiveInteger(pkg.size) || !positiveInteger(pkg.installed_bytes)) return false
  const filename = `strata-${component}-${version}-${PLATFORM}${component === 'control' ? '' : '-cuda-cuda13'}.tar.gz`
  if (component === 'control') return pkg.url === filename || pkg.url === `${RELEASE_DOWNLOAD}${tag}/${filename}`
  const minDriver = object(pkg.min_driver)?.nvidia
  if (typeof minDriver !== 'string' || !/^\d{1,15}(\.\d{1,15}){1,2}$/.test(minDriver) ||
      !Array.isArray(pkg.archs) || !pkg.archs.length || !pkg.archs.every((arch) => typeof arch === 'string' && NVIDIA_ARCH.test(arch)) ||
      typeof pkg.manifest_sha256 !== 'string' || !SHA256.test(pkg.manifest_sha256)) return false
  if (pkg.url === filename) return true
  // Signed engine records can reuse assets from another release in this repo.
  if (typeof pkg.url !== 'string' || !pkg.url.startsWith(RELEASE_DOWNLOAD)) return false
  const [assetTag, asset, ...rest] = pkg.url.slice(RELEASE_DOWNLOAD.length).split('/')
  return rest.length === 0 && isStrataReleaseTag(assetTag) && asset === filename
}

function positiveInteger(value: unknown): boolean {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0
}

function object(value: unknown): Record<string, unknown> | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : undefined
}

function list(value: unknown): unknown[] {
  if (!Array.isArray(value)) throw new Error('Expected Strata release array')
  return value
}

function parseJson(bytes: Uint8Array<ArrayBuffer>): unknown {
  return JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(bytes))
}

function fromBase64(value: string): Uint8Array<ArrayBuffer> {
  return Uint8Array.from(atob(value), (char) => char.charCodeAt(0))
}

class InvalidStrataAsset extends Error {}

async function readReleaseAsset(response: Response, limit: number): Promise<Uint8Array<ArrayBuffer> | undefined> {
  if (response.status === 404 || response.status === 410) {
    await response.body?.cancel().catch(() => undefined)
    return undefined
  }
  if (!response.ok) {
    await response.body?.cancel().catch(() => undefined)
    throw new Error('Strata release asset unavailable')
  }
  try {
    return await readBounded(response, limit)
  } catch (error) {
    if (error instanceof InvalidStrataAsset) return undefined
    throw error
  }
}

async function readBounded(response: Response, limit: number): Promise<Uint8Array<ArrayBuffer>> {
  if (!response.body) throw new InvalidStrataAsset('Missing Strata response body')
  const reader = response.body.getReader()
  try {
    if (!response.ok || Number(response.headers.get('content-length')) > limit) throw new InvalidStrataAsset('Invalid Strata response')
    const chunks: Uint8Array[] = []
    let size = 0
    for (;;) {
      const { value, done } = await reader.read()
      if (done) break
      size += value.byteLength
      if (size > limit) throw new InvalidStrataAsset('Strata response exceeds byte limit')
      chunks.push(value)
    }
    const bytes = new Uint8Array(size)
    let offset = 0
    for (const chunk of chunks) {
      bytes.set(chunk, offset)
      offset += chunk.byteLength
    }
    return bytes
  } finally {
    await reader.cancel().catch(() => undefined)
  }
}
