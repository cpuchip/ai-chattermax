import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RosterPanel from './RosterPanel.vue'
import { state, actions } from '../store'
import { ensureEmojiLoaded, getRecentEmoji } from '../lib/emoji'

describe('RosterPanel emoji mood picker', () => {
  beforeEach(async () => {
    await ensureEmojiLoaded()
    window.localStorage.clear()
    document.body.innerHTML = ''
    state.me = { id: 'u1', displayName: 'Alice', mood: '' }
    state.currentRoomId = 'r1'
    state.roster = { r1: [{ id: 'u1', name: 'Alice', kind: 'human', mood: '' }] }
    state.cast = {}
    state.dndCharacters = {}
    state.personas = []
  })

  it('sets a custom emoji mood through EmojiPicker, displays it, and clears on tap', async () => {
    const spy = vi.spyOn(actions, 'setMood').mockImplementation((m) => {
      if (state.me) state.me.mood = m
    })
    const w = mount(RosterPanel, { attachTo: document.body })

    await w.find('button[aria-label="More mood emojis"]').trigger('click')
    await flushPromises()

    const search = document.body.querySelector('input.cm-emoji-search') as HTMLInputElement
    search.value = 'fox'
    search.dispatchEvent(new Event('input'))
    await flushPromises()

    const first = document.body.querySelector('button.cm-emoji-cell') as HTMLButtonElement
    expect(first.getAttribute('aria-label')).toBe('cheering fox')
    first.click()
    await flushPromises()

    expect(spy).toHaveBeenCalledWith('🦊')
    expect(getRecentEmoji()[0]?.emoji).toBe('🦊')

    const customBtn = w.find('button[aria-label="Clear mood 🦊"]')
    expect(customBtn.exists()).toBe(true)
    await customBtn.trigger('click')
    await flushPromises()
    expect(spy).toHaveBeenCalledWith('')

    spy.mockRestore()
    w.unmount()
  })
})
