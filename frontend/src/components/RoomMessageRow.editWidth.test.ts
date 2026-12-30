import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import RoomMessageRow from './RoomMessageRow.vue'
import type { Message } from '../api'

function makeMsg(): Message {
  return {
    id: 'm-edit-1',
    num: 12,
    senderId: 'u-alice',
    sender: 'Alice',
    senderKind: 'human',
    body: 'This message has enough words that editing it in a narrow box is painful.',
    ts: '2026-12-30T19:32:00Z',
  }
}

describe('RoomMessageRow desktop inline edit width', () => {
  it('marks .cm-msg.editing, hides .cm-reactwrap while editing, and lets .cm-body grow wide in ship.css', async () => {
    const w = mount(RoomMessageRow, {
      props: {
        message: makeMsg(),
        grouped: false,
        callsMe: false,
        isMine: true,
        isFirstUnread: false,
        isPinned: false,
        isEditing: true,
        editDraft: makeMsg().body,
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

    expect(w.find('.cm-msg').classes()).toContain('editing')
    expect(w.find('.cm-edit-input').exists()).toBe(true)
    expect(w.find('.cm-reactwrap').exists()).toBe(false)
    w.unmount()

    const fsMod = (await import(/* @vite-ignore */ 'node:fs' as string)) as {
      readFileSync: (p: string, enc: string) => string
    }
    const shipCss = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    const editBodyRule = shipCss.match(/\.cm-msg\.editing\s+\.cm-body\s*\{[^}]*\}/)?.[0] ?? ''
    expect(editBodyRule).toMatch(/\bflex\s*:\s*1\b/i)
  })
})
