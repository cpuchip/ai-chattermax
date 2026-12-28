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
  | { status: 'ok'; externalId: string; title: string; url: string; rating: string }
  | { status: 'blocked'; externalId: string }
  | { status: 'rate_limited'; externalId: string }

export const GIPHY_API_BASE = 'https://api.giphy.com'
export const GIPHY_SEARCH_DEBOUNCE_MS = 500
export const GIPHY_SEARCH_LIMIT = 20
export const GIPHY_MAX_IDS_PER_LOOKUP = 100
export const GIPHY_MAX_TITLE_CHARS = 100
const TAP_TO_LOAD_KEY = 'cm.tapToLoadGifs'
const ALLOWED_MEDIA_HOST_RE = /^(?:media[0-9]?|i)\.giphy\.com$/i

// In-memory cache scoped strictly to the current page visit so we never
// persist GIPHY API responses or URLs and never re-fetch the same id repeatedly.
const memoryLookupCache = new Map<string, ResolvedGif>()

export function resetGiphyMemoryCache(): void {
  memoryLookupCache.clear()
}

export function validGiphyRating(rating: string): GiphyRating {
  return rating.trim().toLowerCase() === 'pg' ? 'pg' : 'g'
}

export function isGiphyRatingAllowed(itemRating: string, maxRating: string): boolean {
  const item = itemRating.trim().toLowerCase()
  if (item === 'g') return true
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
    .replace(/[\u0000-\u001f\u007f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, '')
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

interface RawGiphyItem {
  id?: string
  title?: string
  rating?: string
  images?: {
    original?: { url?: string }
    fixed_height?: { url?: string }
  }
}

function pickGiphyMediaUrl(item: RawGiphyItem | undefined): string {
  return (
    (typeof item?.images?.original?.url === 'string' && item.images.original.url) ||
    (typeof item?.images?.fixed_height?.url === 'string' && item.images.fixed_height.url) ||
    ''
  )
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
    const previewUrl = pickGiphyMediaUrl(item)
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

/**
 * Resolve one or more GIPHY ids in batched calls (up to 100 ids per request)
 * and enforce the server's max rating on the reader's side. Missing items or
 * items above maxRating become { status: 'blocked' }. HTTP 429 stops with
 * { status: 'rate_limited' } without retrying. Cached in memory for this visit only.
 */
export async function lookupGiphyByIds(opts: LookupGiphyOptions): Promise<Record<string, ResolvedGif>> {
  const maxRating = validGiphyRating(opts.maxRating)
  const key = opts.apiKey.trim()
  const out: Record<string, ResolvedGif> = {}
  const missing: string[] = []
  const seen = new Set<string>()

  for (const rawId of opts.ids) {
    const id = rawId.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    const cacheKey = `${maxRating}:${id}`
    const cached = memoryLookupCache.get(cacheKey)
    if (cached) out[id] = cached
    else missing.push(id)
  }

  if (!missing.length || !key) return out

  const doFetch = opts.fetchImpl ?? fetch
  for (let i = 0; i < missing.length; i += GIPHY_MAX_IDS_PER_LOOKUP) {
    const chunk = missing.slice(i, i + GIPHY_MAX_IDS_PER_LOOKUP)
    const url = buildGiphyLookupUrl(key, chunk, maxRating, opts.apiBase ?? GIPHY_API_BASE)
    const res = await doFetch(url, {
      method: 'GET',
      signal: opts.signal,
      cache: 'no-store',
      referrerPolicy: 'no-referrer',
    })
    if (res.status === 429) {
      for (const id of chunk) {
        const entry: ResolvedGif = { status: 'rate_limited', externalId: id }
        memoryLookupCache.set(`${maxRating}:${id}`, entry)
        out[id] = entry
      }
      break // never retry in a loop against a rate limit
    }
    if (!res.ok) {
      for (const id of chunk) {
        out[id] = { status: 'blocked', externalId: id }
      }
      continue
    }
    const json = await res.json() as { data?: RawGiphyItem[] }
    const byId = new Map<string, RawGiphyItem>()
    for (const item of Array.isArray(json.data) ? json.data : []) {
      const id = typeof item?.id === 'string' ? item.id.trim() : ''
      if (id) byId.set(id, item)
    }
    for (const id of chunk) {
      const item = byId.get(id)
      const mediaUrl = pickGiphyMediaUrl(item)
      const rating = typeof item?.rating === 'string' ? item.rating : ''
      let resolved: ResolvedGif
      if (item && mediaUrl && isAllowedGiphyMediaUrl(mediaUrl) && isGiphyRatingAllowed(rating, maxRating)) {
        resolved = {
          status: 'ok',
          externalId: id,
          title: typeof item.title === 'string' ? item.title : '',
          url: mediaUrl,
          rating: rating.trim().toLowerCase(),
        }
      } else {
        resolved = { status: 'blocked', externalId: id }
      }
      memoryLookupCache.set(`${maxRating}:${id}`, resolved)
      out[id] = resolved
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
