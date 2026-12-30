import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import RoomMessageRow from './RoomMessageRow.vue'
import type { Message } from '../api'

function makeMsg(id = 'm-last'): Message {
  return {
    id,
    num: 10,
    senderId: 'u-alice',
    sender: 'Alice',
    senderKind: 'human',
    body: 'Newest message at the bottom of the feed',
    ts: '2026-12-30T19:00:00Z',
  }
}

function mountInFeed(btnRect: { top: number; bottom: number }, feedRect: { top: number; bottom: number }) {
  const feed = document.createElement('div')
  feed.className = 'cm-feed'
  feed.getBoundingClientRect = () =>
    ({ top: feedRect.top, bottom: feedRect.bottom, left: 0, right: 900, width: 900, height: feedRect.bottom - feedRect.top, x: 0, y: feedRect.top, toJSON() {} }) as DOMRect
  document.body.appendChild(feed)

  const wrapper = mount(RoomMessageRow, {
    attachTo: feed,
    props: {
      message: makeMsg(),
      grouped: false,
      callsMe: false,
      isMine: true,
      isFirstUnread: false,
      isPinned: false,
      isEditing: false,
      editDraft: '',
      editSaving: false,
      editError: '',
      editConflict: null,
      showEditChecking: false,
      isExpanded: false,
      isPickerOpen: false,
      isMenuOpen: false,
      isCopied: false,
      isUnsent: false,
      avatarBroken: false,
      dm: false,
      me: { id: 'u-alice', displayName: 'Alice' },
      canEdit: true,
      canDelete: true,
      canRemoveAtt: false,
      useStillEmoji: true,
      customEmojiVersion: 0,
      customEmojiIdMap: new Map(),
      failedJumboUrls: {},
      giphyKey: '',
      giphyRating: 'g',
      tapToLoadGifs: false,
      resolvedGifs: {},
      palette: ['👍'],
      attachedTasks: [],
      highlightTaskId: '',
      renderBody: (m) => m.body,
      parseJumbo: () => null,
    },
  })

  const moreBtn = wrapper.find('button[aria-label="More actions"]').element as HTMLElement
  moreBtn.getBoundingClientRect = () =>
    ({ top: btnRect.top, bottom: btnRect.bottom, left: 700, right: 732, width: 32, height: btnRect.bottom - btnRect.top, x: 700, y: btnRect.top, toJSON() {} }) as DOMRect

  return { wrapper, feed }
}

describe('RoomMessageRow desktop More actions menu flip', () => {
  it('flips .cm-more-pop upward (.open-up) for a bottom message near the feed edge, opens downward near top, and styles .open-up in ship.css', async () => {
    // 1. Bottom message near feed bottom (only 28px below button, 580px above) -> MUST flip upward
    const bottom = mountInFeed({ top: 640, bottom: 672 }, { top: 60, bottom: 700 })
    await bottom.wrapper.setProps({ isMenuOpen: true })
    await nextTick()
    const popBottom = bottom.wrapper.find('.cm-more-pop')
    expect(popBottom.exists()).toBe(true)
    expect(popBottom.classes()).toContain('open-up')
    bottom.wrapper.unmount()
    bottom.feed.remove()

    // 2. Top message near feed top (568px below button, 40px above) -> MUST open downward
    const top = mountInFeed({ top: 100, bottom: 132 }, { top: 60, bottom: 700 })
    await top.wrapper.setProps({ isMenuOpen: true })
    await nextTick()
    const popTop = top.wrapper.find('.cm-more-pop')
    expect(popTop.exists()).toBe(true)
    expect(popTop.classes()).not.toContain('open-up')
    top.wrapper.unmount()
    top.feed.remove()

    // 3. CSS rule flips anchor to bottom: 100% / top: auto
    const fsMod = (await import(/* @vite-ignore */ 'node:fs' as string)) as {
      readFileSync: (p: string, enc: string) => string
    }
    const shipCss = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    expect(shipCss).toMatch(/\.cm-more-pop\.open-up\s*\{[^}]*top:\s*auto/s)
    expect(shipCss).toMatch(/\.cm-more-pop\.open-up\s*\{[^}]*bottom:\s*100%/s)
  })

  it('measures against the real .cm-msgs scroller (above the composer) rather than falling back to window.innerHeight', async () => {
    const origInnerH = window.innerHeight
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 768 })
    const scroller = document.createElement('div')
    scroller.className = 'cm-msgs'
    scroller.getBoundingClientRect = () =>
      ({ top: 60, bottom: 640, left: 0, right: 900, width: 900, height: 580, x: 0, y: 60, toJSON() {} }) as DOMRect
    document.body.appendChild(scroller)

    try {
      const wrapper = mount(RoomMessageRow, {
        attachTo: scroller,
        props: {
          message: makeMsg('m-above-composer'),
          grouped: false,
          callsMe: false,
          isMine: true,
          isFirstUnread: false,
          isPinned: false,
          isEditing: false,
          editDraft: '',
          editSaving: false,
          editError: '',
          editConflict: null,
          showEditChecking: false,
          isExpanded: false,
          isPickerOpen: false,
          isMenuOpen: false,
          isCopied: false,
          isUnsent: false,
          avatarBroken: false,
          dm: false,
          me: { id: 'u-alice', displayName: 'Alice' },
          canEdit: true,
          canDelete: true,
          canRemoveAtt: false,
          useStillEmoji: true,
          customEmojiVersion: 0,
          customEmojiIdMap: new Map(),
          failedJumboUrls: {},
          giphyKey: '',
          giphyRating: 'g',
          tapToLoadGifs: false,
          resolvedGifs: {},
          palette: ['👍'],
          attachedTasks: [],
          highlightTaskId: '',
          renderBody: (m) => m.body,
          parseJumbo: () => null,
        },
      })
      const moreBtn = wrapper.find('button[aria-label="More actions"]').element as HTMLElement
      // Button near bottom of .cm-msgs (640), with 220px still left below to window.innerHeight (768)
      // Simulate pop height = 140: 768 - 530 = 238 >= 148 (window fallback would NOT flip!),
      // whereas 640 - 530 = 110 < 148 (real .cm-msgs MUST flip upward!).
      moreBtn.getBoundingClientRect = () =>
        ({ top: 498, bottom: 530, left: 700, right: 732, width: 32, height: 32, x: 700, y: 498, toJSON() {} }) as DOMRect

      await wrapper.setProps({ isMenuOpen: true })
      await nextTick()
      const pop = wrapper.find('.cm-more-pop')
      expect(pop.exists()).toBe(true)
      expect(pop.classes()).toContain('open-up')
      wrapper.unmount()
    } finally {
      scroller.remove()
      Object.defineProperty(window, 'innerHeight', { configurable: true, value: origInnerH })
    }
  })
})
