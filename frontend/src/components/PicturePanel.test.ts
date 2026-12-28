import { describe, it, expect, beforeEach, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import PicturePanel from './PicturePanel.vue'
import { state, actions } from '../store'

function setViewportSize(w: number, h: number) {
  Object.defineProperty(window, 'innerWidth', { value: w, configurable: true, writable: true })
  Object.defineProperty(window, 'innerHeight', { value: h, configurable: true, writable: true })
  window.dispatchEvent(new Event('resize'))
}

describe('PicturePanel', () => {
  beforeEach(() => {
    setViewportSize(1440, 900)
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
        {
          id: 'n2',
          roomId: 'r1',
          attachmentId: 'att-1',
          messageId: 'm4',
          messageNum: 14,
          authorId: 'u1',
          authorName: 'Alice',
          spotNum: 2,
          xPct: 85,
          yPct: 50,
          body: 'Make the arch slightly taller.',
          createdAt: '2026-12-28T06:05:00Z',
        },
      ],
    }
  })

  it('opens full-window, places notes beside spot, supports zoom/fit, note arrows, hide numbers, and discard guard', async () => {
    const addSpy = vi.spyOn(actions, 'addPictureNote').mockImplementation(async (_r, attId, xPct, yPct, body) => {
      const created = {
        id: 'n3',
        roomId: 'r1',
        attachmentId: attId,
        messageId: 'm5',
        messageNum: 15,
        authorId: 'u1',
        authorName: 'Alice',
        spotNum: 3,
        xPct,
        yPct,
        body,
        createdAt: '2026-12-28T06:10:00Z',
      }
      state.pictureNotes[attId] = [...(state.pictureNotes[attId] ?? []), created]
      return created
    })
    const jumpSpy = vi.spyOn(actions, 'jumpToMessage').mockResolvedValue()

    const w = mount(PicturePanel)
    await nextTick()
    expect(w.find('.cm-pic-overlay[role="dialog"][aria-modal="true"]').exists()).toBe(true)
    expect(w.text()).toContain('bridge-sketch.png')
    expect(w.text()).toContain('Made by Bob')
    expect(w.find('a.cm-pic-quiet[download]').exists()).toBe(true)
    expect(w.find('img.cm-pic-img').attributes('alt')).toBe('bridge-sketch.png')
    expect(w.text()).not.toMatch(/sandbox|iframe|origin|60\s*s undo/i)

    // Existing pins render at their spots
    const pins = w.findAll('button.cm-pic-pin')
    expect(pins.length).toBe(2)
    expect(pins[0].text()).toBe('1')
    expect(pins[1].text()).toBe('2')

    // Tapping pin 1 opens note card with author, body, prev/next arrows, Show in the chat
    await pins[0].trigger('click')
    await nextTick()
    expect(w.find('.cm-pic-note-card').exists()).toBe(true)
    expect(w.find('.cm-pic-note-card').text()).toContain('Should this railing be warmer?')
    expect(w.find('.cm-pic-note-card').text()).toContain('Bob')
    expect(w.find('[data-action="show-in-chat"]').text()).toBe('Show in the chat')

    // Next arrow steps to note 2
    await w.find('[data-action="next-note"]').trigger('click')
    await nextTick()
    expect(w.find('.cm-pic-note-card').text()).toContain('Make the arch slightly taller.')

    // Hide numbers switch hides pins and open note card; Show numbers brings them back
    await w.find('[data-action="toggle-numbers"]').trigger('click')
    await nextTick()
    expect(w.findAll('button.cm-pic-pin').length).toBe(0)
    expect(w.find('.cm-pic-note-card').exists()).toBe(false)
    expect(w.find('[data-action="toggle-numbers"]').text()).toBe('Show numbers')
    await w.find('[data-action="toggle-numbers"]').trigger('click')
    await nextTick()
    expect(w.findAll('button.cm-pic-pin').length).toBe(2)

    // Zoom in and Fit back
    expect(w.find('.cm-pic-zoom-readout').text()).toBe('100%')
    await w.find('button[aria-label="Zoom in"]').trigger('click')
    await nextTick()
    expect(w.find('.cm-pic-zoom-readout').text()).toBe('135%')
    await w.find('[data-action="fit"]').trigger('click')
    await nextTick()
    expect(w.find('.cm-pic-zoom-readout').text()).toBe('100%')

    // Tap a spot on the image (60%, 30%) -> draft pin + note input appear
    const img = w.find('img.cm-pic-img')
    img.element.getBoundingClientRect = () => ({
      left: 100, top: 200, width: 400, height: 200, right: 500, bottom: 400, x: 100, y: 200, toJSON() {},
    }) as DOMRect

    // Empty draft: Escape closes only the draft, NOT the whole overlay
    await img.trigger('click', { clientX: 340, clientY: 260 })
    await nextTick()
    const draftBox = w.find('textarea.cm-pic-note-input')
    await draftBox.trigger('keydown', { key: 'Escape' })
    await nextTick()
    expect(state.activePicture).not.toBeNull()
    expect(w.find('textarea.cm-pic-note-input').exists()).toBe(false)

    // Half-written note: clicking Close asks before discarding
    await img.trigger('click', { clientX: 340, clientY: 260 })
    await nextTick()
    await w.find('textarea.cm-pic-note-input').setValue('Move lantern left')
    await w.find('button[aria-label="Close picture"]').trigger('click')
    await nextTick()
    expect(w.find('[role="alertdialog"]').exists()).toBe(true)
    expect(state.activePicture).not.toBeNull()

    // Keep writing keeps the draft intact, then submit posts note
    await w.find('[data-action="keep-note"]').trigger('click')
    await nextTick()
    expect(w.find('[role="alertdialog"]').exists()).toBe(false)
    await w.find('form.cm-pic-note-form').trigger('submit')
    await nextTick()

    expect(addSpy).toHaveBeenCalledWith('r1', 'att-1', 60, 30, 'Move lantern left')
    expect(w.findAll('button.cm-pic-pin').length).toBe(3)
    expect(w.find('.cm-pic-note-card').text()).toContain('Move lantern left')

    // Show in the chat closes picture and jumps to message
    await w.find('[data-action="show-in-chat"]').trigger('click')
    await nextTick()
    expect(jumpSpy).toHaveBeenCalledWith('r1', false, 'm5')
    expect(state.activePicture).toBeNull()

    w.unmount()
  })

  it('never blows up a tiny 64px picture past its own pixels, ignores drag/pinch for pinning, and handles removed + phone back', async () => {
    state.activePicture = {
      roomId: 'r1',
      messageId: 'm1',
      sender: 'Bob',
      attachment: {
        id: 'att-tiny',
        kind: 'image',
        name: 'tiny.png',
        mime: 'image/png',
        size: 320,
        url: '/api/files/att-tiny',
        width: 64,
        height: 64,
      },
    }
    state.pictureNotes = { 'att-tiny': [] }

    const w = mount(PicturePanel)
    await nextTick()
    const stageStyle = w.find('.cm-pic-stage').attributes('style') || ''
    expect(stageStyle).toContain('width: 64px')
    expect(stageStyle).toContain('height: 64px')

    // Drag gesture (> 6px) must NOT place a pin
    const vp = w.find('.cm-pic-viewport')
    const img = w.find('img.cm-pic-img')
    img.element.getBoundingClientRect = () => ({
      left: 500, top: 300, width: 64, height: 64, right: 564, bottom: 364, x: 500, y: 300, toJSON() {},
    }) as DOMRect
    const captureSpy = vi.fn()
    ;(vp.element as HTMLElement).setPointerCapture = captureSpy
    // Plain click without movement must NOT capture pointer (otherwise browsers retarget click away from img)
    await vp.trigger('pointerdown', { pointerId: 1, pointerType: 'mouse', button: 0, clientX: 520, clientY: 320 })
    await vp.trigger('pointerup', { pointerId: 1, pointerType: 'mouse', clientX: 520, clientY: 320 })
    expect(captureSpy).not.toHaveBeenCalled()
    // Drag (> 6px) DOES capture pointer and suppresses note pinning
    await vp.trigger('pointerdown', { pointerId: 2, pointerType: 'mouse', button: 0, clientX: 520, clientY: 320 })
    await vp.trigger('pointermove', { pointerId: 2, pointerType: 'mouse', clientX: 545, clientY: 320 })
    await vp.trigger('pointerup', { pointerId: 2, pointerType: 'mouse', clientX: 545, clientY: 320 })
    expect(captureSpy).toHaveBeenCalledWith(2)
    await img.trigger('click', { clientX: 545, clientY: 320 })
    await nextTick()
    expect(w.find('form.cm-pic-note-form').exists()).toBe(false)

    // Removed attachment disables pinning and shows "File removed"
    state.activePicture!.attachment.removedAt = '2026-12-28T06:02:00Z'
    await nextTick()
    expect(w.text()).toContain('File removed')

    // Opening Settings / Alerts closes the picture cleanly
    actions.openSettings()
    expect(state.activePicture).toBeNull()

    // Re-open on phone width and simulate phone Back (popstate)
    setViewportSize(360, 780)
    state.activePicture = {
      roomId: 'r1',
      messageId: 'm1',
      sender: 'Bob',
      attachment: { id: 'att-tiny', kind: 'image', url: '/api/files/att-tiny', width: 64, height: 64 },
    }
    await nextTick()
    // Simulate Back popping the picture overlay history entry
    window.history.replaceState({}, '')
    window.dispatchEvent(new PopStateEvent('popstate'))
    await nextTick()
    expect(state.activePicture).toBeNull()

    w.unmount()
  })
})
