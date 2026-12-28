import { describe, it, expect, vi, afterEach } from 'vitest'
import { crewOf, isCalm, loadBridge, parseBridge, waitersOf } from './bridge'
import { api } from '../api'
import { state } from '../store'
import sample from '../bridge-sample.json'

afterEach(() => {
  vi.restoreAllMocks()
  state.currentServerId = ''
})

const card = (over = {}) => ({ id: 1, title: 'A task', level: 'none', text: '', owner: 'alice', waiting_on: '', link: 'https://example.com/1', updated_at: '2026-01-02T03:04:05Z', ...over })
const list = (items: unknown[], over = {}) => parseBridge({ as_of: '2026-01-02T03:04:05Z', status: 'ok', items, ...over })

describe('the bridge list', () => {
  it('reads the sample completely', () => {
    const l = parseBridge(sample)
    expect(l.status).toBe('ok')
    expect(l.items.map((i) => i.level)).toEqual(['roadblock', 'needs_answer', 'needs_answer', 'none', 'none', 'none'])
  })

  it('loads from the server API and returns unknown when disabled or no server is open', async () => {
    state.currentServerId = ''
    expect((await loadBridge()).status).toBe('unknown')

    state.currentServerId = 's1'
    vi.spyOn(api, 'bridgeConfig').mockResolvedValueOnce({ enabled: false })
    expect((await loadBridge()).status).toBe('unknown')

    vi.spyOn(api, 'bridgeConfig').mockResolvedValueOnce({
      enabled: true,
      as_of: '2026-01-02T03:04:05Z',
      status: 'ok',
      stale_after_s: 300,
      has_more: false,
      me: 'bob',
      items: [card()],
    })
    const loaded = await loadBridge()
    expect(loaded.status).toBe('ok')
    expect(loaded.items).toHaveLength(1)
  })

  it('is unknown, never calm, when anything in it cannot be read', () => {
    for (const bad of [null, 'x', {}, { status: 'ok', items: [] }, { as_of: '2026-01-02T03:04:05Z', status: 'fine', items: [] }]) {
      expect(parseBridge(bad).status).toBe('unknown')
      expect(isCalm(parseBridge(bad))).toBe(false)
    }
    const l = list([card(), card({ id: 2, level: 'urgent' })])
    expect(l.status).toBe('unknown')
    expect(l.items).toHaveLength(1)
  })

  it('is calm only when it is current and nobody is needed', () => {
    expect(isCalm(list([]))).toBe(true)
    expect(isCalm(list([card()]))).toBe(true)
    expect(isCalm(list([card()], { status: 'stale' }))).toBe(false)
    expect(isCalm(list([card({ waiting_on: 'bob' })]))).toBe(false)
    expect(isCalm(list([card({ level: 'needs_answer' })]))).toBe(false)
  })

  it('raises a hand only for an owner whose card waits for someone', () => {
    const l = list([card(), card({ id: 2, waiting_on: 'bob' }), card({ id: 3, owner: 'carol' }), card({ id: 4, owner: '', waiting_on: 'bob' })])
    expect(crewOf(l.items)).toEqual([{ name: 'alice', handUp: true }, { name: 'carol', handUp: false }])
  })

  it('puts you first among those waited for (case-insensitive), and guesses nobody when it does not know you', () => {
    const cards = [card({ waiting_on: 'dave' }), card({ id: 2, waiting_on: 'Bob' }), card({ id: 3, waiting_on: 'dave' })]
    expect(waitersOf(list(cards, { me: 'bob' }))).toEqual([{ name: 'bob', me: true, count: 1 }, { name: 'dave', me: false, count: 2 }])
    expect(waitersOf(list([], { me: 'bob' }))).toEqual([{ name: 'bob', me: true, count: 0 }])
    expect(waitersOf(list(cards)).some((w) => w.me)).toBe(false)
  })

  it('keeps only valid https links', () => {
    expect(list([card({ link: 'javascript:alert(1)' })]).items[0].link).toBe('')
    expect(list([card({ link: 'https://[not-a-host' })]).items[0].link).toBe('')
    expect(list([card({ link: 'https://github.com/org/repo/issues/1' })]).items[0].link).toBe('https://github.com/org/repo/issues/1')
  })

  it('forces sample false for server responses, passes an AbortSignal, and drops stale server switches', async () => {
    state.currentServerId = 'srv-a'
    let seenSignal: AbortSignal | undefined
    vi.spyOn(api, 'bridgeConfig').mockImplementationOnce(async (_id, signal) => {
      seenSignal = signal
      return {
        enabled: true,
        as_of: '2026-01-02T03:04:05Z',
        status: 'ok',
        sample: true,
        items: [card()],
      } as never
    })
    const live = await loadBridge()
    expect(live.status).toBe('ok')
    expect(live.sample).toBe(false)
    expect(seenSignal).toBeDefined()

    let resolveOld!: (v: never) => void
    vi.spyOn(api, 'bridgeConfig').mockImplementationOnce(() => new Promise((r) => { resolveOld = r }))
    const pending = loadBridge()
    state.currentServerId = 'srv-b'
    resolveOld({ enabled: true, as_of: '2026-01-02T03:04:05Z', status: 'ok', items: [card({ title: 'From A' })] } as never)
    expect((await pending).status).toBe('unknown')
  })
})
