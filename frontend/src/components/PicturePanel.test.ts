import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import PicturePanel from './PicturePanel.vue'
import { state, actions } from '../store'

describe('PicturePanel T647 Slice 1', () => {
  beforeEach(() => {
    state.me = { id: 'u1', displayName: 'Alice' }
    state.currentRoomId = 'r1'
    state.activePicture = {
      roomId: 'r1',
      messageId: 'm1',
      sender: 'Bob',
      attachment: {
        id: 'att-1',
        kind: 'image',
        name: 'bridge-sketch.png',
        mime: 'image/png',
        size: 42000,
        url: '/api/files/att-1',
        width: 800,
        height: 600,
      },
    }
    state.pictureNotes = {
      'att-1': [
        {
          id: 'n1',
          roomId: 'r1',
          attachmentId: 'att-1',
          messageId: 'm2',
          messageNum: 12,
          authorId: 'u2',
          authorName: 'Bob',
          spotNum: 1,
          xPct: 25,
          yPct: 40,
          body: 'Should this railing be warmer?',
          createdAt: '2026-12-28T06:00:00Z',
        },
      ],
    }
  })

  it('shows picture with Made by author, existing numbered pins, tap-to-place note, and zero builder jargon', async () => {
    const addSpy = vi.spyOn(actions, 'addPictureNote').mockImplementation(async (_r, attId, xPct, yPct, body) => {
      const created = {
        id: 'n2',
        roomId: 'r1',
        attachmentId: attId,
        messageId: 'm3',
        messageNum: 13,
        authorId: 'u1',
        authorName: 'Alice',
        spotNum: 2,
        xPct,
        yPct,
        body,
        createdAt: '2026-12-28T06:01:00Z',
      }
      state.pictureNotes[attId] = [...(state.pictureNotes[attId] ?? []), created]
      return created
    })

    const w = mount(PicturePanel)
    const txt = w.text()
    expect(txt).toContain('bridge-sketch.png')
    expect(txt).toContain('Made by Bob')
    expect(txt).toContain('Should this railing be warmer?')
    expect(txt).not.toMatch(/sandbox|iframe|origin|60\s*s undo/i)

    // Existing pin renders at 25%, 40%
    const pins = w.findAll('.cm-pic-pin')
    expect(pins.length).toBe(1)
    expect(pins[0].text()).toBe('1')

    // Tap a spot on the image (60%, 30%) -> draft pin + note input appear
    const img = w.find('img.cm-pic-img')
    img.element.getBoundingClientRect = () => ({
      left: 100, top: 200, width: 400, height: 200, right: 500, bottom: 400, x: 100, y: 200, toJSON() {},
    }) as DOMRect
    // Escape in the note input cancels only the draft, NOT the whole picture panel
    await img.trigger('click', { clientX: 340, clientY: 260 })
    await nextTick()
    const draftBox = w.find('textarea.cm-pic-note-input')
    await draftBox.trigger('keydown', { key: 'Escape' })
    await nextTick()
    expect(state.activePicture).not.toBeNull()
    expect(w.find('textarea.cm-pic-note-input').exists()).toBe(false)

    // Tap again and post note
    await img.trigger('click', { clientX: 340, clientY: 260 })
    await nextTick()

    expect(w.find('.cm-pic-pin.draft').exists()).toBe(true)
    const input = w.find('textarea.cm-pic-note-input')
    expect(input.exists()).toBe(true)
    await input.setValue('Move lantern left')
    await w.find('form.cm-pic-note-form').trigger('submit')
    await nextTick()

    expect(addSpy).toHaveBeenCalledWith('r1', 'att-1', 60, 30, 'Move lantern left')
    expect(w.findAll('.cm-pic-pin:not(.draft)').length).toBe(2)
    expect(w.text()).toContain('Move lantern left')

    // Removed attachment disables pinning and shows "File removed"
    state.activePicture!.attachment.removedAt = '2026-12-28T06:02:00Z'
    await nextTick()
    expect(w.text()).toContain('File removed')
    expect(w.find('form.cm-pic-note-form').exists()).toBe(false)

    // Opening Settings or Alerts closes the picture panel cleanly
    actions.openSettings()
    expect(state.activePicture).toBeNull()
    state.activePicture = { roomId: 'r1', messageId: 'm1', sender: 'Bob', attachment: { id: 'att-1', kind: 'image', url: '/api/files/att-1' }, selectNoteId: 'n1' }
    await nextTick()
    expect(w.find('.cm-pic-pin.active').exists()).toBe(true)
    expect(w.find('a.cm-pic-quiet').exists()).toBe(true)
    actions.openAlerts()
    expect(state.activePicture).toBeNull()

    w.unmount()
  })
})
