import { describe, it, expect, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import BridgeView from './BridgeView.vue'
import * as bridge from '../lib/bridge'
import sample from '../bridge-sample.json'

const AS_OF = '2026-01-02T03:04:05Z'
beforeEach(() => vi.restoreAllMocks())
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
    expect(w.find('.topic').text()).toContain('Made-up sample cards')
    await row(w, 'Roadblocks').trigger('click')
    await row(w, 'final light').trigger('click')
    const panel = w.find('.cm-bridge-panel')
    expect(panel.text()).toContain("The video can't be put together")
    expect(panel.text()).toContain('Waiting for')
    expect(panel.find('a').attributes('rel')).toContain('noopener')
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

  it('shows card text as text, never as markup', async () => {
    const w = await show({ as_of: AS_OF, status: 'ok', items: [{ id: 1, title: '<img src=x>', level: 'none', text: '<b>hi</b>' }] })
    await row(w, 'No rush').trigger('click')
    await row(w, '<img src=x>').trigger('click')
    expect(w.find('.cm-bridge-panel b').exists()).toBe(false)
    expect(w.find('.cm-bridge-panel').text()).toContain('<b>hi</b>')
  })
})
