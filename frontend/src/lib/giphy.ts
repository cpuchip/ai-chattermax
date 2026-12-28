// Direct browser client for GIPHY search and reader-side id lookup.
// Requests and media go straight from the browser to GIPHY; nothing is proxied
// through our server, copied, persisted, reordered, or filtered. Only GIPHY ids
// (and an optional sender description) are stored on messages.

export type GiphyRating = 'g' | 'pg'

/** Minimal GIF reference stored on a message (no media URL is ever stored). */
export interface GifSelection {
  provider: 'giphy'
  externalId: string
  title: string
}

/** Transient search result used inside the picker only. */
export interface GifSearchResult extends GifSelection {
  previewUrl: string
}

export type ResolvedGif =
  | { status: 'ok'; externalId: string; title: string; url: string; rating: string; width?: number; height?: number }
  | { status: 'blocked'; externalId: string }
  | { status: 'rate_limited'; externalId: string }
  | { status: 'unreachable'; externalId: string }

export const GIPHY_API_BASE = 'https://api.giphy.com'
export const GIPHY_SEARCH_DEBOUNCE_MS = 500
export const GIPHY_SEARCH_LIMIT = 20
export const GIPHY_MAX_IDS_PER_LOOKUP = 100
export const GIPHY_MAX_TITLE_CHARS = 100
export const GIPHY_LOOKUP_COALESCE_MS = 50
export const GIPHY_RATE_LIMIT_TTL_MS = 10 * 60 * 1000
const TAP_TO_LOAD_KEY = 'cm.tapToLoadGifs'
const ALLOWED_MEDIA_HOST_RE = /^(?:media[0-9]?|i)\.giphy\.com$/i

interface CacheEntry {
  value: ResolvedGif
  expiresAt: number // 0 = valid for current page visit
}

// In-memory cache scoped strictly to the current page visit so we never
// persist GIPHY API responses or URLs and never re-fetch the same id repeatedly.
const memoryLookupCache = new Map<string, CacheEntry>()

interface PendingBatch {
  apiKey: string
  maxRating: GiphyRating
  apiBase: string
  fetchImpl: typeof fetch
  ids: Set<string>
  timer: ReturnType<typeof setTimeout> | null
  promise: Promise<Record<string, ResolvedGif>>
  resolve: (v: Record<string, ResolvedGif>) => void
}

const pendingBatches = new Map<string, PendingBatch>()
// Running per-id promises so requesting the same id while its batch is still
// in flight reuses the active request instead of firing a duplicate call.
const inFlightById = new Map<string, Promise<ResolvedGif>>()
// Per-key 10-minute pause after HTTP 429 so new unseen ids do not keep calling GIPHY.
const rateLimitedUntilByKey = new Map<string, number>()

export function resetGiphyMemoryCache(): void {
  memoryLookupCache.clear()
  for (const b of pendingBatches.values()) {
    if (b.timer !== null) clearTimeout(b.timer)
  }
  pendingBatches.clear()
  inFlightById.clear()
  rateLimitedUntilByKey.clear()
}

export function clearGiphyCacheEntry(id: string, maxRating: string): void {
  memoryLookupCache.delete(`${validGiphyRating(maxRating)}:${id.trim()}`)
  rateLimitedUntilByKey.clear()
}

export function validGiphyRating(rating: string): GiphyRating {
  return rating.trim().toLowerCase() === 'pg' ? 'pg' : 'g'
}

export function isGiphyRatingAllowed(itemRating: string, maxRating: string): boolean {
  const item = itemRating.trim().toLowerCase()
  if (item === 'y' || item === 'g') return true
  return item === 'pg' && validGiphyRating(maxRating) === 'pg'
}

export function isAllowedGiphyMediaUrl(raw: string): boolean {
  if (!raw || raw.trim() !== raw) return false
  let u: URL
  try {
    u = new URL(raw)
  } catch {
    return false
  }
  if (u.protocol !== 'https:' || u.username !== '' || u.password !== '' || u.port !== '') {
    return false
  }
  return ALLOWED_MEDIA_HOST_RE.test(u.hostname)
}

export function cleanGifTitle(raw: string): string {
  const cleaned = raw
    .replace(/[\u0000-\u001f\u007f]|(?!\u200d)\p{Cf}/gu, '')
    .replace(/\s+/g, ' ')
    .trim()
  return [...cleaned].slice(0, GIPHY_MAX_TITLE_CHARS).join('').trim()
}

export function buildGiphySearchUrl(
  apiKey: string,
  query: string,
  rating: string,
  apiBase: string = GIPHY_API_BASE,
): string {
  const base = apiBase.replace(/\/+$/, '')
  const params = new URLSearchParams({
    api_key: apiKey,
    q: query,
    limit: String(GIPHY_SEARCH_LIMIT),
    rating: validGiphyRating(rating),
    lang: 'en',
  })
  return `${base}/v1/gifs/search?${params.toString()}`
}

export function buildGiphyLookupUrl(
  apiKey: string,
  ids: string[],
  rating: string,
  apiBase: string = GIPHY_API_BASE,
): string {
  const base = apiBase.replace(/\/+$/, '')
  const params = new URLSearchParams({
    api_key: apiKey,
    ids: ids.join(','),
    rating: validGiphyRating(rating),
  })
  return `${base}/v1/gifs?${params.toString()}`
}

interface RawGiphyRendition {
  url?: string
  width?: string | number
  height?: string | number
}

interface RawGiphyItem {
  id?: string
  title?: string
  rating?: string
  images?: {
    fixed_width_small?: RawGiphyRendition
    fixed_height_small?: RawGiphyRendition
    fixed_height?: RawGiphyRendition
    downsized?: RawGiphyRendition
    original?: RawGiphyRendition
  }
}

function pickPickerPreviewUrl(item: RawGiphyItem | undefined): string {
  const imgs = item?.images
  return (
    (typeof imgs?.fixed_width_small?.url === 'string' && imgs.fixed_width_small.url) ||
    (typeof imgs?.fixed_height_small?.url === 'string' && imgs.fixed_height_small.url) ||
    (typeof imgs?.fixed_height?.url === 'string' && imgs.fixed_height.url) ||
    (typeof imgs?.downsized?.url === 'string' && imgs.downsized.url) ||
    (typeof imgs?.original?.url === 'string' && imgs.original.url) ||
    ''
  )
}

function parseDim(v: string | number | undefined): number | undefined {
  const n = typeof v === 'number' ? v : Number.parseInt(String(v ?? ''), 10)
  return Number.isFinite(n) && n > 0 ? n : undefined
}

function pickEmbedMedia(item: RawGiphyItem | undefined): { url: string; width?: number; height?: number } {
  const imgs = item?.images
  for (const r of [imgs?.fixed_height, imgs?.downsized, imgs?.original]) {
    if (typeof r?.url === 'string' && r.url) {
      return { url: r.url, width: parseDim(r.width), height: parseDim(r.height) }
    }
  }
  return { url: '' }
}

export interface SearchGiphyOptions {
  apiKey: string
  query: string
  rating: string
  apiBase?: string
  signal?: AbortSignal
  fetchImpl?: typeof fetch
}

/**
 * Search GIPHY directly from the browser. Empty queries return [] without
 * hitting GIPHY (respecting the free-tier 100 calls/hour limit). Results keep
 * GIPHY's exact returned order and URLs verbatim; nothing is cached.
 */
export async function searchGiphy(opts: SearchGiphyOptions): Promise<GifSearchResult[]> {
  const q = opts.query.trim()
  const key = opts.apiKey.trim()
  if (!q || !key) return []

  const url = buildGiphySearchUrl(key, q, opts.rating, opts.apiBase ?? GIPHY_API_BASE)
  const doFetch = opts.fetchImpl ?? fetch
  const res = await doFetch(url, {
    method: 'GET',
    signal: opts.signal,
    cache: 'no-store',
    referrerPolicy: 'no-referrer',
  })
  if (res.status === 429) {
    throw new Error('rate_limited')
  }
  if (!res.ok) {
    throw new Error(`GIPHY search failed (${res.status})`)
  }
  const json = await res.json() as { data?: RawGiphyItem[] }
  const rows = Array.isArray(json.data) ? json.data : []
  const out: GifSearchResult[] = []
  for (const item of rows) {
    const id = typeof item?.id === 'string' ? item.id.trim() : ''
    const previewUrl = pickPickerPreviewUrl(item)
    if (!id || !previewUrl) continue
    out.push({
      provider: 'giphy',
      externalId: id,
      title: typeof item?.title === 'string' ? item.title : '',
      previewUrl,
    })
  }
  return out
}

export interface LookupGiphyOptions {
  ids: string[]
  apiKey: string
  maxRating: string
  apiBase?: string
  signal?: AbortSignal
  fetchImpl?: typeof fetch
}

function getCachedEntry(cacheKey: string): ResolvedGif | null {
  const entry = memoryLookupCache.get(cacheKey)
  if (!entry) return null
  if (entry.expiresAt > 0 && Date.now() >= entry.expiresAt) {
    memoryLookupCache.delete(cacheKey)
    return null
  }
  return entry.value
}

async function flushBatch(batchKey: string): Promise<void> {
  const batch = pendingBatches.get(batchKey)
  if (!batch) return
  pendingBatches.delete(batchKey)
  batch.timer = null

  const ids = [...batch.ids]
  const out: Record<string, ResolvedGif> = {}

  for (let i = 0; i < ids.length; i += GIPHY_MAX_IDS_PER_LOOKUP) {
    const chunk = ids.slice(i, i + GIPHY_MAX_IDS_PER_LOOKUP)
    const url = buildGiphyLookupUrl(batch.apiKey, chunk, batch.maxRating, batch.apiBase)
    let res: Response
    try {
      // Invoke detached from `batch` so browsers do not throw Illegal invocation on native window.fetch.
      const doFetch = batch.fetchImpl
      res = await doFetch(url, {
        method: 'GET',
        cache: 'no-store',
        referrerPolicy: 'no-referrer',
      })
    } catch {
      for (const id of chunk) {
        out[id] = { status: 'unreachable', externalId: id }
      }
      continue
    }
    if (res.status === 429) {
      const expiresAt = Date.now() + GIPHY_RATE_LIMIT_TTL_MS
      rateLimitedUntilByKey.set(`${batch.apiBase}|${batch.apiKey}`, expiresAt)
      // Mark this chunk AND every remaining id past the first 100 as rate_limited.
      for (let j = i; j < ids.length; j++) {
        const id = ids[j]
        const entry: ResolvedGif = { status: 'rate_limited', externalId: id }
        memoryLookupCache.set(`${batch.maxRating}:${id}`, { value: entry, expiresAt })
        out[id] = entry
      }
      break // never retry in a loop against a rate limit
    }
    if (!res.ok) {
      for (const id of chunk) {
        out[id] = { status: 'unreachable', externalId: id }
      }
      continue
    }
    let json: { data?: RawGiphyItem[] }
    try {
      json = await res.json() as { data?: RawGiphyItem[] }
    } catch {
      for (const id of chunk) {
        out[id] = { status: 'unreachable', externalId: id }
      }
      continue
    }
    const byId = new Map<string, RawGiphyItem>()
    for (const item of Array.isArray(json.data) ? json.data : []) {
      const id = typeof item?.id === 'string' ? item.id.trim() : ''
      if (id) byId.set(id, item)
    }
    for (const id of chunk) {
      const item = byId.get(id)
      const media = pickEmbedMedia(item)
      const rating = typeof item?.rating === 'string' ? item.rating : ''
      let resolved: ResolvedGif
      if (item && media.url && isAllowedGiphyMediaUrl(media.url) && isGiphyRatingAllowed(rating, batch.maxRating)) {
        resolved = {
          status: 'ok',
          externalId: id,
          title: typeof item.title === 'string' ? item.title : '',
          url: media.url,
          rating: rating.trim().toLowerCase(),
          ...(media.width && media.height ? { width: media.width, height: media.height } : {}),
        }
      } else {
        resolved = { status: 'blocked', externalId: id }
      }
      memoryLookupCache.set(`${batch.maxRating}:${id}`, { value: resolved, expiresAt: 0 })
      out[id] = resolved
    }
  }
  batch.resolve(out)
}

/**
 * Resolve one or more GIPHY ids in coalesced batched calls (50 ms window,
 * up to 100 ids per request) and enforce the server's max rating on the
 * reader's side. Missing items or items above maxRating become
 * { status: 'blocked' }. Network/HTTP errors become { status: 'unreachable' }.
 * HTTP 429 stops with { status: 'rate_limited' } for 10 min without retrying.
 */
export async function lookupGiphyByIds(opts: LookupGiphyOptions): Promise<Record<string, ResolvedGif>> {
  const maxRating = validGiphyRating(opts.maxRating)
  const key = opts.apiKey.trim()
  const apiBase = opts.apiBase ?? GIPHY_API_BASE
  const doFetch = opts.fetchImpl ?? fetch
  const rateKey = `${apiBase}|${key}`
  const batchKey = `${rateKey}|${maxRating}`
  const out: Record<string, ResolvedGif> = {}
  const missing: string[] = []
  const waitInFlight: Array<[string, Promise<ResolvedGif>]> = []
  const seen = new Set<string>()

  const rlUntil = rateLimitedUntilByKey.get(rateKey) ?? 0
  if (rlUntil > 0 && Date.now() >= rlUntil) {
    rateLimitedUntilByKey.delete(rateKey)
  }
  const keyPaused = rlUntil > Date.now()

  for (const rawId of opts.ids) {
    const id = rawId.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    const cached = getCachedEntry(`${maxRating}:${id}`)
    if (cached) {
      out[id] = cached
      continue
    }
    if (keyPaused) {
      out[id] = { status: 'rate_limited', externalId: id }
      continue
    }
    const flightKey = `${batchKey}:${id}`
    const running = inFlightById.get(flightKey)
    if (running) {
      waitInFlight.push([id, running])
      continue
    }
    missing.push(id)
  }

  if (!key || (!missing.length && !waitInFlight.length)) return out

  let batchPromise: Promise<Record<string, ResolvedGif>> | null = null
  if (missing.length) {
    let batch = pendingBatches.get(batchKey)
    if (!batch) {
      let resolveFn!: (v: Record<string, ResolvedGif>) => void
      const promise = new Promise<Record<string, ResolvedGif>>((res) => { resolveFn = res })
      batch = {
        apiKey: key,
        maxRating,
        apiBase,
        fetchImpl: doFetch,
        ids: new Set(),
        timer: null,
        promise,
        resolve: resolveFn,
      }
      pendingBatches.set(batchKey, batch)
      batch.timer = setTimeout(() => { void flushBatch(batchKey) }, GIPHY_LOOKUP_COALESCE_MS)
    }
    batchPromise = batch.promise
    for (const id of missing) {
      batch.ids.add(id)
      const flightKey = `${batchKey}:${id}`
      const p = batch.promise
        .then((res) => res[id] ?? { status: 'unreachable' as const, externalId: id })
        .finally(() => { inFlightById.delete(flightKey) })
      inFlightById.set(flightKey, p)
    }
  }

  if (waitInFlight.length) {
    const settled = await Promise.all(waitInFlight.map(async ([id, p]) => [id, await p] as const))
    for (const [id, val] of settled) out[id] = val
  }
  if (batchPromise) {
    const resolved = await batchPromise
    for (const id of missing) {
      if (resolved[id]) out[id] = resolved[id]
    }
  }
  return out
}

export function getTapToLoadGifs(): boolean {
  try {
    return localStorage.getItem(TAP_TO_LOAD_KEY) === '1'
  } catch {
    return false
  }
}

export function setTapToLoadGifs(on: boolean): void {
  try {
    if (on) localStorage.setItem(TAP_TO_LOAD_KEY, '1')
    else localStorage.removeItem(TAP_TO_LOAD_KEY)
  } catch {
    /* private mode */
  }
}

export function formatGifForAgent(title: string): string {
  const clean = cleanGifTitle(title)
  return clean ? `GIF, described by the sender as: ${clean}` : 'GIF (no description from sender)'
}
