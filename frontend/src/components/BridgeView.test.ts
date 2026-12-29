import { afterEach, describe, it, expect, vi, beforeEach } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import BridgeView from './BridgeView.vue'
import * as bridge from '../lib/bridge'
import { state } from '../store'
import sample from '../bridge-sample.json'

const AS_OF = '2026-01-02T03:04:05Z'
enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.restoreAllMocks()
  state.currentServerId = 'srv-a'
})
afterEach(() => vi.useRealTimers())
async function show(raw: unknown = sample) {
  vi.spyOn(bridge, 'loadBridge').mockResolvedValue(bridge.parseBridge(raw))
  const w = mount(BridgeView)
  await flushPromises()
  return w
}
const row = (w: Awaited<ReturnType<typeof show>>, text: string) => w.findAll('.cm-bridge-row').find((b) => b.text().includes(text))!

describe('BridgeView', () => {
  it('walks to the roadblocks, opens the card and comes back', async () => {
    const w = await show()
    expect(w.find('.topic').text()).toContain('Made-up cards and people')
    await row(w, 'Roadblocks').trigger('click')
    await row(w, 'final light').trigger('click')
    const panel = w.find('.cm-bridge-panel')
    expect(panel.text()).toContain("The video can't be put together")
    expect(panel.text()).toContain('Waiting for')
    expect(panel.find('a').attributes('rel')).toContain('noopener')
    expect(panel.find('a').text()).toBe('For agents: the task on github.com')
    await w.trigger('keydown', { key: 'Escape' })
    expect(w.find('.cm-bridge-panel h2').text()).toBe('Roadblocks')
    await w.trigger('keydown', { key: 'Escape' })
    expect(w.find('.cm-bridge-panel h2').text()).toBe('1 roadblock, 2 questions')
  })

  it("says so when the list can't be read", async () => {
    const w = await show({ status: 'unknown', items: [] })
    expect(w.find('.cm-bridge-room').classes()).toContain('unknown')
    expect(w.text()).toContain("We can't read the list")
    expect(w.text()).not.toContain('All calm')
  })

  it("says so when loading fails", async () => {
    vi.spyOn(bridge, 'loadBridge').mockRejectedValue(new Error('offline'))
    const w = mount(BridgeView)
    await flushPromises()
    expect(w.text()).toContain("We can't read the list")
  })

  it('says how old a stale list is, and looks calm only when it is', async () => {
    const stale = await show({ as_of: new Date(Date.now() - 3 * 3600e3).toISOString(), status: 'stale', items: [] })
    expect(stale.text()).toContain('3 hours old')
    expect(stale.text()).not.toContain('All calm')
    const calm = await show({ as_of: AS_OF, status: 'ok', items: [] })
    expect(calm.text()).toContain('All calm')
  })

  it('never claims an owner is working, only that a card is theirs', async () => {
    const w = await show()
    expect(w.text()).not.toMatch(/working/i)
    expect(row(w, 'erin').text()).toContain('1 card')
  })

  it('opens your chair first, then the card, and steps back through both', async () => {
    const w = await show()
    const h2 = () => w.find('.cm-bridge-panel h2').text()
    await row(w, "captain's chairs").trigger('click')
    expect(w.findAll('.cm-bridge-row').map((r) => r.text())).toEqual(['You1 card', 'dave1 card'])
    await row(w, 'You').trigger('click')
    expect(h2()).toBe('Your chair')
    await row(w, 'final light').trigger('click')
    expect(w.find('.cm-bridge-panel dl').text()).toContain('You')
    for (const back of ['Your chair', "The captain's chairs", '1 roadblock, 2 questions']) {
      await w.trigger('keydown', { key: 'Escape' })
      expect(h2()).toBe(back)
    }
  })

  it("says nothing waits for you only when it can read the list", async () => {
    const mine = async (status: string) => {
      const w = await show({ as_of: AS_OF, status, me: 'bob', items: [] })
      await row(w, "captain's chairs").trigger('click')
      await row(w, 'You').trigger('click')
      return w.find('.cm-bridge-panel').text()
    }
    expect(await mine('ok')).toContain('Nothing waits for you')
    expect(await mine('unknown')).not.toContain('Nothing waits for you')
  })

  it('reads again every minute, and drops old good news when a read fails or hangs', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout'] })
    const calm = bridge.parseBridge({ as_of: AS_OF, status: 'ok', items: [] })
    const w = await show({ as_of: AS_OF, status: 'ok', items: [] })
    expect(w.text()).toContain('All calm')
    const load = vi.mocked(bridge.loadBridge)
    load.mockRejectedValueOnce(new Error('offline'))
    await vi.advanceTimersByTimeAsync(30_000)
    expect(w.text()).not.toContain('All calm')
    expect(w.text()).toContain("We can't read the list")
    await vi.advanceTimersByTimeAsync(30_000)
    expect(w.text()).toContain('All calm')
    let late = (_: bridge.BridgeList) => {}
    load.mockReturnValueOnce(new Promise((done) => { late = done }))
    await vi.advanceTimersByTimeAsync(50_000)
    expect(w.text()).toContain("We can't read the list")
    late(calm)
    await flushPromises()
    expect(w.text()).toContain("We can't read the list")
  })

  it('rests while nobody can see it, and reads at once when they come back', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout'] })
    await show({ as_of: AS_OF, status: 'ok', items: [] })
    const load = vi.mocked(bridge.loadBridge)
    const seen = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    await vi.advanceTimersByTimeAsync(180_000)
    expect(load).toHaveBeenCalledTimes(1)
    seen.mockReturnValue('visible')
    document.dispatchEvent(new Event('visibilitychange'))
    expect(load).toHaveBeenCalledTimes(2)
  })

  it('keeps your card open when the list is read again', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'setTimeout', 'clearTimeout'] })
    const w = await show()
    await row(w, 'Roadblocks').trigger('click')
    await row(w, 'final light').trigger('click')
    await vi.advanceTimersByTimeAsync(60_000)
    expect(w.find('.cm-bridge-panel').text()).toContain("The video can't be put together")
  })

  it('never says all calm when there are more cards than it was sent', async () => {
    const w = await show({ as_of: AS_OF, status: 'ok', has_more: true, items: [] })
    expect(w.text()).not.toContain('All calm')
    expect(w.text()).toContain('There are more cards than you see here')
    const some = await show({ as_of: AS_OF, status: 'ok', has_more: true, items: [{ id: 1, title: 'Stuck', level: 'roadblock' }] })
    expect(some.text()).toContain('At least 1 roadblock')
  })

  it('says the cards are made up only when they are', async () => {
    const made = await show()
    expect(made.text()).toContain('Made-up cards and people')
    expect(made.find('.screen').text()).toContain('made up')
    expect(made.find('.screen').text()).not.toContain('As of')
    expect((await show({ as_of: AS_OF, status: 'ok', items: [] })).text()).not.toContain('Made-up')
  })

  it('counts what does not fit in the picture', async () => {
    const items = Array.from({ length: 10 }, (_, n) => ({ id: n, title: 'Task ' + n, level: 'none', owner: 'p' + n }))
    const w = await show({ as_of: AS_OF, status: 'ok', items })
    expect(w.find('.board.none .cm-bridge-more').text()).toBe('+7 more')
    expect(w.findAll('.cm-bridge-who')).toHaveLength(8)
    expect(w.findAll('.cm-bridge-name').some((n) => n.text() === '+2 more')).toBe(true)
  })

  it('shows card text as text, never as markup', async () => {
    const w = await show({ as_of: AS_OF, status: 'ok', items: [{ id: 1, title: '<img src=x>', level: 'none', text: '<b>hi</b>' }] })
    await row(w, 'No rush').trigger('click')
    await row(w, '<img src=x>').trigger('click')
    expect(w.find('.cm-bridge-panel b').exists()).toBe(false)
    expect(w.find('.cm-bridge-panel').text()).toContain('<b>hi</b>')
  })

  it('shows Answer in the chat with real @slug only when waiting on me (case-insensitive), preserves draft, skips duplicate on 2nd tap, and handles missing agent/waiter', async () => {
    state.rooms = [
      { id: 'r-random', serverId: 'srv-a', slug: 'random', name: 'Random', visibility: 'public' },
      { id: 'r-agent', serverId: 'srv-a', slug: 'ops', name: 'Ops', visibility: 'public' },
    ]
    state.drafts = { 'r-agent': 'Existing line' }
    state.currentRoomId = 'r-random'
    state.ui.view = 'bridge'
    state.pendingComposerFocus = false

    const w = await show({
      as_of: AS_OF,
      status: 'ok',
      me: 'alice',
      items: [
        {
          id: 1,
          title: 'Ship "v2" <now>?',
          level: 'roadblock',
          stopped: 'Waiting on approval.',
          text: 'Line one\nLine two',
          shortened: true,
          owner: 'bob',
          owner_slug: 'bob-bot',
          owner_room_id: 'r-agent',
          waiting_on: 'Alice',
          waiting_known: true,
          link: 'https://github.com/org/repo/issues/1',
        },
        {
          id: 2,
          title: 'Other question',
          level: 'needs_answer',
          text: 'For Dave.',
          owner: 'carol',
          waiting_on: 'nobody-here',
          waiting_known: false,
          link: 'https://github.com/org/repo/issues/2',
        },
        {
          id: 3,
          title: 'No agent here',
          level: 'needs_answer',
          text: 'Needs reply.',
          owner: 'ghost',
          waiting_on: 'alice',
          waiting_known: true,
          link: 'https://github.com/org/repo/issues/3',
        },
      ],
    })

    // Card waiting on somebody else: NO big button, unknown waiter labeled clearly
    await row(w, 'Needs an answer').trigger('click')
    await row(w, 'Other question').trigger('click')
    expect(w.find('.cm-bridge-answer').exists()).toBe(false)
    expect(w.find('.cm-bridge-panel dl').text()).toContain('(not in this chat)')
    expect(w.find('.cm-bridge-agent-link').text()).toBe('For agents: the task on github.com')
    await w.trigger('keydown', { key: 'Escape' })

    // Card waiting on me with NO matching persona in chat: honest note instead of broken button
    await row(w, 'No agent here').trigger('click')
    expect(w.find('.cm-bridge-answer').exists()).toBe(false)
    expect(w.find('.cm-bridge-panel').text()).toContain('No agent named ghost is in this chat.')
    await w.trigger('keydown', { key: 'Escape' })
    await w.trigger('keydown', { key: 'Escape' })

    // Card waiting on me (Alice vs alice): multiline text, shortened note, @slug draft, 2nd tap idempotent
    await row(w, 'Roadblocks').trigger('click')
    await row(w, 'Ship "v2" <now>?').trigger('click')
    expect(w.find('.cm-bridge-text').text()).toBe('Line one\nLine two')
    expect(w.find('.cm-bridge-panel').text()).toContain('This text was shortened.')
    expect(w.find('.cm-bridge-panel script').exists()).toBe(false)
    const controls = w.findAll('.cm-bridge-panel button.cm-bridge-answer, .cm-bridge-panel a.cm-bridge-agent-link')
    expect(controls).toHaveLength(2)
    expect(controls[0].text()).toBe('See it in the chat')
    expect(controls[1].text()).toBe('For agents: the task on github.com')

    await controls[0].trigger('click')
    expect(state.ui.view).toBe('chat')
    expect(state.currentRoomId).toBe('r-agent')
    expect(state.drafts['r-agent']).toBe('Existing line\n@bob-bot, about "Ship "v2" <now>?": ')
    expect(state.pendingComposerFocus).toBe(true)

    // Second tap leaves draft untouched (no duplicate opening line)
    state.ui.view = 'bridge'
    await controls[0].trigger('click')
    expect(state.drafts['r-agent']).toBe('Existing line\n@bob-bot, about "Ship "v2" <now>?": ')

    state.drafts = {}
    state.rooms = []
    state.pendingComposerFocus = false
  })

  it('drops an in-flight read and reads again at once when the server changes', async () => {
    let finishA!: (v: bridge.BridgeList) => void
    let signalA: AbortSignal | undefined
    const load = vi.spyOn(bridge, 'loadBridge')
      .mockImplementationOnce((signal) => {
        signalA = signal
        return new Promise((done) => { finishA = done })
      })
      .mockResolvedValueOnce(bridge.parseBridge({
        as_of: AS_OF,
        status: 'ok',
        items: [{ id: 9, title: 'Card from B', level: 'roadblock' }],
      }))
    const w = mount(BridgeView)
    await flushPromises()
    expect(load).toHaveBeenCalledTimes(1)

    state.currentServerId = 'srv-b'
    await flushPromises()
    expect(signalA?.aborted).toBe(true)
    expect(load).toHaveBeenCalledTimes(2)
    expect(w.text()).toContain('1 roadblock')

    finishA(bridge.parseBridge({
      as_of: AS_OF,
      status: 'ok',
      items: [{ id: 1, title: 'Stale from A', level: 'needs_answer' }],
    }))
    await flushPromises()
    expect(w.text()).toContain('1 roadblock')
    expect(w.text()).not.toContain('question')
  })
})
