import { describe, it, expect, beforeEach, vi } from 'vitest'
import {
  buildGiphySearchUrl,
  buildGiphyLookupUrl,
  isAllowedGiphyMediaUrl,
  isGiphyRatingAllowed,
  searchGiphy,
  lookupGiphyByIds,
  resetGiphyMemoryCache,
  validGiphyRating,
  getTapToLoadGifs,
  setTapToLoadGifs,
  formatGifForAgent,
} from './giphy'

describe('giphy browser client', () => {
  beforeEach(() => {
    localStorage.clear()
    resetGiphyMemoryCache()
    vi.restoreAllMocks()
  })

  it('validates GIPHY media hosts strictly over https with no port or userinfo', () => {
    expect(isAllowedGiphyMediaUrl('https://media.giphy.com/media/abc/giphy.gif')).toBe(true)
    expect(isAllowedGiphyMediaUrl('https://media3.giphy.com/media/v1.abc/xyz/giphy.gif?cid=1')).toBe(true)
    expect(isAllowedGiphyMediaUrl('https://i.giphy.com/abc.gif')).toBe(true)
    expect(isAllowedGiphyMediaUrl('http://media.giphy.com/media/abc/giphy.gif')).toBe(false)
    expect(isAllowedGiphyMediaUrl('https://media.giphy.com:8443/media/abc/giphy.gif')).toBe(false)
    expect(isAllowedGiphyMediaUrl('https://u:p@media.giphy.com/media/abc/giphy.gif')).toBe(false)
    expect(isAllowedGiphyMediaUrl('https://media.giphy.com.evil.example/a.gif')).toBe(false)
    expect(isAllowedGiphyMediaUrl('https://evil.example/a.gif')).toBe(false)
    expect(isAllowedGiphyMediaUrl('javascript:alert(1)')).toBe(false)
  })

  it('clamps rating to g unless explicitly pg and enforces it on resolved items', () => {
    expect(validGiphyRating('')).toBe('g')
    expect(validGiphyRating('g')).toBe('g')
    expect(validGiphyRating('pg')).toBe('pg')
    expect(validGiphyRating('PG')).toBe('pg')
    expect(validGiphyRating('pg-13')).toBe('g')
    expect(validGiphyRating('r')).toBe('g')

    expect(isGiphyRatingAllowed('y', 'g')).toBe(true)
    expect(isGiphyRatingAllowed('y', 'pg')).toBe(true)
    expect(isGiphyRatingAllowed('g', 'g')).toBe(true)
    expect(isGiphyRatingAllowed('pg', 'g')).toBe(false)
    expect(isGiphyRatingAllowed('g', 'pg')).toBe(true)
    expect(isGiphyRatingAllowed('pg', 'pg')).toBe(true)
    expect(isGiphyRatingAllowed('pg-13', 'pg')).toBe(false)
    expect(isGiphyRatingAllowed('r', 'pg')).toBe(false)
    expect(isGiphyRatingAllowed('', 'g')).toBe(false)
  })

  it('builds direct search and batched lookup URLs with rating and api_key', () => {
    const u = new URL(buildGiphySearchUrl('fake-key', 'happy cat', 'pg', 'https://mock-giphy.test'))
    expect(u.origin).toBe('https://mock-giphy.test')
    expect(u.pathname).toBe('/v1/gifs/search')
    expect(u.searchParams.get('api_key')).toBe('fake-key')
    expect(u.searchParams.get('q')).toBe('happy cat')
    expect(u.searchParams.get('rating')).toBe('pg')
    expect(u.searchParams.get('limit')).toBe('20')

    const lu = new URL(buildGiphyLookupUrl('fake-key', ['id1', 'id2'], 'g', 'https://mock-giphy.test'))
    expect(lu.pathname).toBe('/v1/gifs')
    expect(lu.searchParams.get('ids')).toBe('id1,id2')
    expect(lu.searchParams.get('rating')).toBe('g')
  })

  it('preserves GIPHY search order and preview URLs verbatim without caching', async () => {
    const urlA = 'https://media0.giphy.com/media/idA/giphy.gif?cid=111&rid=giphy.gif'
    const urlB = 'https://media4.giphy.com/media/idB/giphy.gif?cid=222&rid=giphy.gif'
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        data: [
          { id: 'z-first', title: 'Second Alpha', rating: 'g', images: { original: { url: urlA } } },
          { id: 'a-second', title: 'First Alpha', rating: 'g', images: { original: { url: urlB } } },
        ],
      }),
    })
    const results = await searchGiphy({
      apiKey: 'fake-key',
      query: 'cat',
      rating: 'r', // clamped to g
      apiBase: 'https://mock-giphy.test',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const calledUrl = new URL(fetchMock.mock.calls[0][0] as string)
    expect(calledUrl.searchParams.get('rating')).toBe('g')
    // Preserves GIPHY's exact order and exact preview URLs.
    expect(results.map((r) => r.externalId)).toEqual(['z-first', 'a-second'])
    expect(results[0]).toEqual({ provider: 'giphy', externalId: 'z-first', title: 'Second Alpha', previewUrl: urlA })
    expect(results[1]).toEqual({ provider: 'giphy', externalId: 'a-second', title: 'First Alpha', previewUrl: urlB })
    // Never stores results in localStorage.
    expect(localStorage.length).toBe(0)
  })

  it('returns rate_limited without retrying on HTTP 429', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: false, status: 429 })
    await expect(searchGiphy({
      apiKey: 'fake-key',
      query: 'cat',
      rating: 'g',
      apiBase: 'https://mock-giphy.test',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })).rejects.toThrow('rate_limited')
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('batches reader id lookups, caches in memory only, and blocks pg-13 IDs sent past the picker', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        data: [
          {
            id: 'okG',
            title: 'GIPHY Official Title',
            rating: 'g',
            images: { original: { url: 'https://media1.giphy.com/media/okG/giphy.gif' } },
          },
          {
            id: 'sneakyPG13',
            title: 'Too Spicy',
            rating: 'pg-13',
            images: { original: { url: 'https://media1.giphy.com/media/sneakyPG13/giphy.gif' } },
          },
          {
            id: 'badHost',
            title: 'Bad Host',
            rating: 'g',
            images: { original: { url: 'https://evil.example/a.gif' } },
          },
        ],
      }),
    })

    const res = await lookupGiphyByIds({
      ids: ['okG', 'sneakyPG13', 'badHost', 'missingId'],
      apiKey: 'fake-key',
      maxRating: 'g',
      apiBase: 'https://mock-giphy.test',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(res.okG).toEqual({
      status: 'ok',
      externalId: 'okG',
      title: 'GIPHY Official Title',
      url: 'https://media1.giphy.com/media/okG/giphy.gif',
      rating: 'g',
    })
    expect(res.sneakyPG13.status).toBe('blocked')
    expect(res.badHost.status).toBe('blocked')
    expect(res.missingId.status).toBe('blocked')
    // Must never persist API responses in localStorage.
    expect(localStorage.length).toBe(0)

    // Second lookup for the same IDs uses in-memory cache only (zero extra fetches).
    const res2 = await lookupGiphyByIds({
      ids: ['okG', 'sneakyPG13'],
      apiKey: 'fake-key',
      maxRating: 'g',
      apiBase: 'https://mock-giphy.test',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(res2.okG.status).toBe('ok')
    expect(res2.sneakyPG13.status).toBe('blocked')
  })

  it('coalesces 12 concurrent single-id lookups into one batched call and prefers small picker URLs', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({
        data: Array.from({ length: 12 }, (_, i) => ({
          id: `g${i}`,
          title: `G${i}`,
          rating: i === 0 ? 'y' : 'g',
          images: {
            fixed_width_small: { url: `https://media0.giphy.com/media/g${i}/100w.gif` },
            fixed_height: { url: `https://media0.giphy.com/media/g${i}/200.gif` },
            original: { url: `https://media0.giphy.com/media/g${i}/giphy.gif` },
          },
        })),
      }),
    })
    const results = await Promise.all(
      Array.from({ length: 12 }, (_, i) => lookupGiphyByIds({
        ids: [`g${i}`],
        apiKey: 'fake-key',
        maxRating: 'g',
        apiBase: 'https://mock-giphy.test',
        fetchImpl: fetchMock as unknown as typeof fetch,
      })),
    )
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(results[0].g0.status).toBe('ok')
    if (results[0].g0.status === 'ok') {
      expect(results[0].g0.url).toBe('https://media0.giphy.com/media/g0/200.gif')
    }

    const searchRes = await searchGiphy({
      apiKey: 'fake-key',
      query: 'cats',
      rating: 'g',
      apiBase: 'https://mock-giphy.test',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })
    expect(searchRes[0].previewUrl).toBe('https://media0.giphy.com/media/g0/100w.gif')
  })

  it('returns unreachable on network failure so UI can distinguish from blocked', async () => {
    const fetchMock = vi.fn().mockRejectedValue(new Error('offline'))
    const res = await lookupGiphyByIds({
      ids: ['netfail1'],
      apiKey: 'fake-key',
      maxRating: 'g',
      apiBase: 'https://mock-giphy.test',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })
    expect(res.netfail1.status).toBe('unreachable')
  })

  it('reuses the in-flight promise for the same id requested while fetch is still running', async () => {
    let release!: () => void
    const gate = new Promise<void>((r) => { release = r })
    const fetchMock = vi.fn().mockImplementation(async () => {
      await gate
      return {
        ok: true,
        status: 200,
        json: async () => ({
          data: [{ id: 'sameInFlight', title: 'Hi', rating: 'g', images: { fixed_height: { url: 'https://media0.giphy.com/media/sameInFlight/200.gif' } } }],
        }),
      }
    })
    const p1 = lookupGiphyByIds({ ids: ['sameInFlight'], apiKey: 'fake-key', maxRating: 'g', apiBase: 'https://mock-giphy.test', fetchImpl: fetchMock as unknown as typeof fetch })
    // Wait past the 50 ms coalesce window so p1's fetch is actively in flight.
    await new Promise((r) => setTimeout(r, 80))
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const p2 = lookupGiphyByIds({ ids: ['sameInFlight'], apiKey: 'fake-key', maxRating: 'g', apiBase: 'https://mock-giphy.test', fetchImpl: fetchMock as unknown as typeof fetch })
    await new Promise((r) => setTimeout(r, 80))
    expect(fetchMock).toHaveBeenCalledTimes(1)
    release()
    const [r1, r2] = await Promise.all([p1, p2])
    expect(r1.sameInFlight.status).toBe('ok')
    expect(r2.sameInFlight.status).toBe('ok')
  })

  it('pauses the whole key after HTTP 429 and marks >100 remaining ids as rate_limited', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: false, status: 429 })
    const ids = Array.from({ length: 120 }, (_, i) => `rl_${i}`)
    const res = await lookupGiphyByIds({
      ids,
      apiKey: 'rl-key',
      maxRating: 'g',
      apiBase: 'https://mock-giphy.test',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(res.rl_0.status).toBe('rate_limited')
    expect(res.rl_119.status).toBe('rate_limited')

    // A brand-new id requested during the 10 min pause does not call GIPHY.
    const res2 = await lookupGiphyByIds({
      ids: ['rl_brand_new'],
      apiKey: 'rl-key',
      maxRating: 'g',
      apiBase: 'https://mock-giphy.test',
      fetchImpl: fetchMock as unknown as typeof fetch,
    })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(res2.rl_brand_new.status).toBe('rate_limited')
  })

  it('persists only the boolean tap-to-load preference', () => {
    expect(getTapToLoadGifs()).toBe(false)
    setTapToLoadGifs(true)
    expect(getTapToLoadGifs()).toBe(true)
    setTapToLoadGifs(false)
    expect(getTapToLoadGifs()).toBe(false)
  })

  it('frames sender-supplied GIF titles cleanly for agent clients', () => {
    expect(formatGifForAgent('Happy Cat\u202e\n')).toBe('GIF, described by the sender as: Happy Cat')
    expect(formatGifForAgent('   ')).toBe('GIF (no description from sender)')
    expect(formatGifForAgent('a'.repeat(150)).length).toBe('GIF, described by the sender as: '.length + 100)
  })
})
