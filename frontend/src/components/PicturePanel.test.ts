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

    expect(addSpy).toHaveBeenCalledWith('r1', 'att-1', 60, 30, 'Move lantern left', expect.any(String))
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
    await vp.trigger('pointerdown', { pointerId: 2, pointerType: 'mouse', button: 0, buttons: 1, clientX: 520, clientY: 320 })
    await vp.trigger('pointermove', { pointerId: 2, pointerType: 'mouse', buttons: 1, clientX: 545, clientY: 320 })
    await vp.trigger('pointerup', { pointerId: 2, pointerType: 'mouse', buttons: 0, clientX: 545, clientY: 320 })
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

  it('keeps a bottom spot on a tall picture visible above a 300px phone keyboard and when opened from a chat spot tag', async () => {
    setViewportSize(360, 780)
    const vvpListeners: Record<string, Array<() => void>> = {}
    const fakeVvp = {
      height: 780,
      offsetTop: 0,
      addEventListener: (ev: string, fn: () => void) => {
        ;(vvpListeners[ev] ||= []).push(fn)
      },
      removeEventListener: (ev: string, fn: () => void) => {
        vvpListeners[ev] = (vvpListeners[ev] || []).filter((f) => f !== fn)
      },
    }
    const origVvp = Object.getOwnPropertyDescriptor(window, 'visualViewport')
    Object.defineProperty(window, 'visualViewport', { configurable: true, value: fakeVvp })

    try {
      state.activePicture = {
        roomId: 'r1',
        messageId: 'm1',
        sender: 'Alice',
        attachment: { id: 'att-tall', kind: 'image', name: 'tall.png', url: '/api/files/att-tall', width: 400, height: 2400 },
      }
      state.pictureNotes = {
        'att-tall': [
          {
            id: 'n-bot',
            roomId: 'r1',
            attachmentId: 'att-tall',
            messageId: 'm-note-1',
            messageNum: 2,
            authorId: 'u2',
            authorName: 'Bob',
            spotNum: 1,
            xPct: 50,
            yPct: 92,
            body: 'Bottom pin note',
            createdAt: '2026-12-28T06:01:00Z',
          },
        ],
      }

      const w = mount(PicturePanel)
      await nextTick()

      const topbar = w.find('.cm-pic-bar').element as HTMLElement
      topbar.getBoundingClientRect = () => ({ left: 0, top: 0, width: 360, height: 96, right: 360, bottom: 96, x: 0, y: 0, toJSON() {} }) as DOMRect
      const vp = w.find('.cm-pic-viewport')
      ;(vp.element as HTMLElement).getBoundingClientRect = () => ({ left: 0, top: 96, width: 360, height: 684, right: 360, bottom: 780, x: 0, y: 96, toJSON() {} }) as DOMRect
      window.dispatchEvent(new Event('resize'))
      await nextTick()

      // Tap near bottom edge (50%, 95%) of tall.png, then open a 300px virtual keyboard
      const img = w.find('img.cm-pic-img')
      img.element.getBoundingClientRect = () => ({ left: 125, top: 112, width: 109, height: 653, right: 234, bottom: 765, x: 125, y: 112, toJSON() {} }) as DOMRect
      await img.trigger('click', { clientX: 180, clientY: 112 + 653 * 0.95 })
      await nextTick()
      const sheet = w.find('form.cm-pic-note-form')
      expect(sheet.exists()).toBe(true)
      ;(sheet.element as HTMLElement).getBoundingClientRect = () => ({ left: 0, top: 285, width: 360, height: 195, right: 360, bottom: 480, x: 0, y: 285, toJSON() {} }) as DOMRect

      fakeVvp.height = 480
      for (const fn of vvpListeners.resize || []) fn()
      await nextTick()
      await nextTick()

      const stageStyle = w.find('.cm-pic-stage').attributes('style') || ''
      const m = stageStyle.match(/translate3d\([^,]+,\s*([-\d.]+)px/)
      const panY = m ? Number(m[1]) : 0
      const dispHMatch = stageStyle.match(/height:\s*([\d.]+)px/)
      const dispH = dispHMatch ? Number(dispHMatch[1]) : 653
      const imgTop = 96 + (684 - dispH) / 2 + panY
      const spotY = imgTop + 0.95 * dispH
      expect(spotY).toBeLessThanOrEqual(285 - 16)
      expect(spotY).toBeGreaterThanOrEqual(96)

      // Also check opening from a chat spot tag before notes arrive
      fakeVvp.height = 780
      for (const fn of vvpListeners.resize || []) fn()
      await nextTick()
      state.pictureNotes = {}
      state.activePicture = {
        roomId: 'r1',
        messageId: 'm1',
        sender: 'Alice',
        selectNoteId: 'n-late',
        attachment: { id: 'att-tall-2', kind: 'image', name: 'tall2.png', url: '/api/files/att-tall-2', width: 400, height: 2400 },
      }
      await nextTick()
      state.pictureNotes = {
        'att-tall-2': [
          {
            id: 'n-late',
            roomId: 'r1',
            attachmentId: 'att-tall-2',
            messageId: 'm-note-2',
            messageNum: 3,
            authorId: 'u2',
            authorName: 'Bob',
            spotNum: 1,
            xPct: 50,
            yPct: 95,
            body: 'Late loaded note',
            createdAt: '2026-12-28T06:02:00Z',
          },
        ],
      }
      await nextTick()
      await nextTick()
      await nextTick()
      const lateStyle = w.find('.cm-pic-stage').attributes('style') || ''
      const lateM = lateStyle.match(/translate3d\([^,]+,\s*([-\d.]+)px/)
      const latePanY = lateM ? Number(lateM[1]) : 0
      expect(latePanY).toBeLessThan(-100)

      w.unmount()
    } finally {
      if (origVvp) Object.defineProperty(window, 'visualViewport', origVvp)
      else delete (window as unknown as { visualViewport?: unknown }).visualViewport
    }
  })

  it('recovers from stale touch pointers after window blur, pointercancel, lostpointercapture, or switching picture', async () => {
    setViewportSize(360, 780)
    const w = mount(PicturePanel)
    await nextTick()
    const vp = w.find('.cm-pic-viewport')
    const img = w.find('img.cm-pic-img')
    img.element.getBoundingClientRect = () => ({ left: 10, top: 200, width: 340, height: 255, right: 350, bottom: 455, x: 10, y: 200, toJSON() {} }) as DOMRect

    // 1. Interrupted touch followed by window blur
    await vp.trigger('pointerdown', { pointerId: 10, pointerType: 'touch', clientX: 180, clientY: 300 })
    window.dispatchEvent(new Event('blur'))
    await nextTick()
    await vp.trigger('pointerdown', { pointerId: 11, pointerType: 'touch', clientX: 180, clientY: 300 })
    await vp.trigger('pointerup', { pointerId: 11, pointerType: 'touch', clientX: 180, clientY: 300 })
    await img.trigger('click', { clientX: 180, clientY: 300 })
    await nextTick()
    expect(w.find('form.cm-pic-note-form').exists()).toBe(true)
    await w.find('button[aria-label="Cancel note"]').trigger('click')
    await nextTick()

    // 2. Interrupted touch followed by pointercancel
    await vp.trigger('pointerdown', { pointerId: 12, pointerType: 'touch', clientX: 180, clientY: 300 })
    await vp.trigger('pointercancel', { pointerId: 12, pointerType: 'touch', clientX: 180, clientY: 300 })
    await nextTick()
    await vp.trigger('pointerdown', { pointerId: 13, pointerType: 'touch', clientX: 180, clientY: 300 })
    await vp.trigger('pointerup', { pointerId: 13, pointerType: 'touch', clientX: 180, clientY: 300 })
    await img.trigger('click', { clientX: 180, clientY: 300 })
    await nextTick()
    expect(w.find('form.cm-pic-note-form').exists()).toBe(true)
    await w.find('button[aria-label="Cancel note"]').trigger('click')
    await nextTick()

    // 3. Interrupted touch followed by lostpointercapture
    await vp.trigger('pointerdown', { pointerId: 14, pointerType: 'touch', clientX: 180, clientY: 300 })
    await vp.trigger('lostpointercapture', { pointerId: 14, pointerType: 'touch', clientX: 180, clientY: 300 })
    await nextTick()
    await vp.trigger('pointerdown', { pointerId: 15, pointerType: 'touch', clientX: 180, clientY: 300 })
    await vp.trigger('pointerup', { pointerId: 15, pointerType: 'touch', clientX: 180, clientY: 300 })
    await img.trigger('click', { clientX: 180, clientY: 300 })
    await nextTick()
    expect(w.find('form.cm-pic-note-form').exists()).toBe(true)
    await w.find('button[aria-label="Cancel note"]').trigger('click')
    await nextTick()

    // 4. Interrupted touch followed by switching picture
    await vp.trigger('pointerdown', { pointerId: 16, pointerType: 'touch', clientX: 180, clientY: 300 })
    state.activePicture = {
      roomId: 'r1',
      messageId: 'm1',
      sender: 'Alice',
      attachment: { id: 'att-other', kind: 'image', name: 'other.png', url: '/api/files/att-other', width: 400, height: 400 },
    }
    await nextTick()
    const img2 = w.find('img.cm-pic-img')
    img2.element.getBoundingClientRect = () => ({ left: 10, top: 200, width: 340, height: 340, right: 350, bottom: 540, x: 10, y: 200, toJSON() {} }) as DOMRect
    await vp.trigger('pointerdown', { pointerId: 17, pointerType: 'touch', clientX: 180, clientY: 300 })
    await vp.trigger('pointerup', { pointerId: 17, pointerType: 'touch', clientX: 180, clientY: 300 })
    await img2.trigger('click', { clientX: 180, clientY: 300 })
    await nextTick()
    expect(w.find('form.cm-pic-note-form').exists()).toBe(true)

    w.unmount()
  })

  it('opens the clicked pin after confirming Discard on an unsaved note', async () => {
    const w = mount(PicturePanel)
    await nextTick()
    const img = w.find('img.cm-pic-img')
    img.element.getBoundingClientRect = () => ({ left: 200, top: 100, width: 800, height: 600, right: 1000, bottom: 700, x: 200, y: 100, toJSON() {} }) as DOMRect
    await img.trigger('click', { clientX: 600, clientY: 400 })
    await nextTick()
    await w.find('textarea.cm-pic-note-input').setValue('half written')
    await w.findAll('button.cm-pic-pin')[0].trigger('click')
    await nextTick()
    expect(w.find('.cm-pic-confirm').exists()).toBe(true)
    await w.findAll('.cm-pic-confirm button').find((b) => b.text() === 'Discard note')!.trigger('click')
    await nextTick()
    expect(w.find('.cm-pic-note-card').exists()).toBe(true)
    expect(w.find('.cm-pic-note-card').text()).toContain('Should this railing be warmer?')
    w.unmount()
  })

  it('guards reload token collision, slow post race, focus trap, note wheel, modifier keys, and mouse released outside', async () => {
    const pushSpy = vi.spyOn(window.history, 'pushState')
    const goSpy = vi.spyOn(window.history, 'go').mockImplementation(() => {})
    try {
      // 1. Random history token: an existing state token from before reload must never match a newly opened overlay
      window.history.replaceState({ cmPictureOverlay: 1 }, '')
      const triggerBtn = document.createElement('button')
      triggerBtn.textContent = 'Open pic'
      document.body.appendChild(triggerBtn)
      triggerBtn.focus()

      const w = mount(PicturePanel, { attachTo: document.body })
      await nextTick()

      // Token pushed on open must not equal numeric 1 (or any previous static counter)
      const openPush = pushSpy.mock.calls.at(-1)?.[0] as { cmPictureOverlay?: unknown; cmPictureStep?: number } | undefined
      expect(typeof openPush?.cmPictureOverlay).toBe('string')
      expect(openPush?.cmPictureStep).toBe(1)

      // 2. Focus moved inside overlay on open and Tab stays trapped inside overlay
      const overlayEl = w.find('.cm-pic-overlay').element as HTMLElement
      expect(overlayEl.contains(document.activeElement)).toBe(true)
      const tabEv = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true })
      document.dispatchEvent(tabEv)
      expect(overlayEl.contains(document.activeElement)).toBe(true)

      // 3. Modifier keys (Ctrl+, Ctrl0, Alt+ArrowLeft) must NOT be preventDefault'd
      for (const init of [
        { key: '+', ctrlKey: true },
        { key: '0', ctrlKey: true },
        { key: 'ArrowLeft', altKey: true },
      ]) {
        const ev = new KeyboardEvent('keydown', { ...init, bubbles: true, cancelable: true })
        document.dispatchEvent(ev)
        expect(ev.defaultPrevented).toBe(false)
      }

      // 4. Wheel over a note card must NOT preventDefault or zoom the picture
      await w.findAll('button.cm-pic-pin')[0].trigger('click')
      await nextTick()
      const noteText = w.find('.cm-pic-note-text').element as HTMLElement
      const wheelOnNote = new WheelEvent('wheel', { deltaY: -120, bubbles: true, cancelable: true })
      noteText.dispatchEvent(wheelOnNote)
      await nextTick()
      expect(wheelOnNote.defaultPrevented).toBe(false)
      expect(w.find('.cm-pic-zoom-readout').text()).toBe('100%')

      // 5. Mouse released outside window (e.buttons === 0 on return) ends drag immediately
      const vp = w.find('.cm-pic-viewport')
      await vp.trigger('pointerdown', { pointerId: 1, pointerType: 'mouse', button: 0, buttons: 1, clientX: 8, clientY: 300 })
      await vp.trigger('pointermove', { pointerId: 1, pointerType: 'mouse', buttons: 0, clientX: 250, clientY: 300 })
      await nextTick()
      expect(vp.classes()).not.toContain('dragging')

      // 6. Typing first character pushes step 2 (draft guard) with no pushState in popstate
      const img = w.find('img.cm-pic-img')
      img.element.getBoundingClientRect = () => ({ left: 200, top: 100, width: 800, height: 600, right: 1000, bottom: 700, x: 200, y: 100, toJSON() {} }) as DOMRect
      await img.trigger('click', { clientX: 500, clientY: 350 })
      await nextTick()
      const pushesBeforeType = pushSpy.mock.calls.length
      await w.find('textarea.cm-pic-note-input').setValue('draft text')
      await nextTick()
      expect(pushSpy.mock.calls.length).toBe(pushesBeforeType + 1)
      const draftPush = pushSpy.mock.calls.at(-1)?.[0] as { cmPictureStep?: number } | undefined
      expect(draftPush?.cmPictureStep).toBe(2)

      // Back 1 (step 2 -> step 1) asks without calling pushState
      const pushesBeforeBack = pushSpy.mock.calls.length
      window.history.replaceState({ cmPictureOverlay: openPush?.cmPictureOverlay, cmPictureStep: 1 }, '')
      window.dispatchEvent(new PopStateEvent('popstate'))
      await nextTick()
      expect(w.find('.cm-pic-confirm').exists()).toBe(true)
      expect(pushSpy.mock.calls.length).toBe(pushesBeforeBack)

      // 7. Slow post that resolves after user discarded and started a new note must NOT wipe the new note
      await w.findAll('.cm-pic-confirm button').find((b) => b.text() === 'Keep writing')!.trigger('click')
      await nextTick()
      let resolvePost!: (v: unknown) => void
      const addSpy = vi.spyOn(actions, 'addPictureNote').mockImplementation(
        () => new Promise<unknown>((res) => { resolvePost = res }) as ReturnType<typeof actions.addPictureNote>,
      )
      await w.find('form.cm-pic-note-form').trigger('submit')
      await nextTick()
      // Discard & switch picture while slow post is in flight
      await w.find('button[aria-label="Close picture"]').trigger('click')
      await nextTick()
      await w.findAll('.cm-pic-confirm button').find((b) => b.text() === 'Discard note')!.trigger('click')
      await nextTick()
      // Focus returns to trigger button on close
      expect(document.activeElement).toBe(triggerBtn)

      // Open another picture and begin typing a new note
      state.activePicture = {
        roomId: 'r1',
        messageId: 'm9',
        sender: 'Alice',
        attachment: { id: 'att-2', kind: 'image', name: 'second.png', url: '/api/files/att-2', width: 800, height: 600 },
      }
      await nextTick()
      const img2 = w.find('img.cm-pic-img')
      img2.element.getBoundingClientRect = () => ({ left: 200, top: 100, width: 800, height: 600, right: 1000, bottom: 700, x: 200, y: 100, toJSON() {} }) as DOMRect
      await img2.trigger('click', { clientX: 500, clientY: 350 })
      await nextTick()
      await w.find('textarea.cm-pic-note-input').setValue('half a thought')
      await nextTick()

      // Now the slow earlier post resolves
      resolvePost({
        id: 'n-late', roomId: 'r1', attachmentId: 'att-1', messageId: 'm-late', messageNum: 99,
        authorId: 'u1', authorName: 'Alice', spotNum: 3, xPct: 37.5, yPct: 41.7, body: 'draft text',
      })
      await nextTick()
      await nextTick()
      expect((w.find('textarea.cm-pic-note-input').element as HTMLTextAreaElement).value).toBe('half a thought')

      addSpy.mockRestore()
      w.unmount()
      triggerBtn.remove()
    } finally {
      pushSpy.mockRestore()
      goSpy.mockRestore()
    }
  })

  it('ignores bubbling lostpointercapture from the img during a touch drag while still clearing capture lost on the viewport itself', async () => {
    setViewportSize(360, 780)
    const w = mount(PicturePanel)
    await nextTick()
    const vp = w.find('.cm-pic-viewport')
    const img = w.find('img.cm-pic-img')
    ;(vp.element as HTMLElement).getBoundingClientRect = () => ({ left: 0, top: 96, width: 360, height: 684, right: 360, bottom: 780, x: 0, y: 96, toJSON() {} }) as DOMRect
    window.dispatchEvent(new Event('resize'))
    await nextTick()

    // Zoom in so panning is active
    await w.find('button[aria-label="Zoom in"]').trigger('click')
    await w.find('button[aria-label="Zoom in"]').trigger('click')
    await nextTick()

    // Start touch drag on the img; after >6px the browser transfers capture from img to viewport,
    // firing a bubbling lostpointercapture on img which must NOT end the drag.
    await img.trigger('pointerdown', { pointerId: 21, pointerType: 'touch', clientX: 220, clientY: 350 })
    await img.trigger('pointermove', { pointerId: 21, pointerType: 'touch', clientX: 205, clientY: 350 })
    const imgLost = new Event('lostpointercapture', { bubbles: true })
    Object.defineProperty(imgLost, 'pointerId', { value: 21 })
    img.element.dispatchEvent(imgLost)
    await nextTick()
    expect(vp.classes()).toContain('dragging')

    // Continuing the finger drag by 100px must still pan the picture
    await vp.trigger('pointermove', { pointerId: 21, pointerType: 'touch', clientX: 120, clientY: 350 })
    await nextTick()
    const styleAfterDrag = w.find('.cm-pic-stage').attributes('style') || ''
    const panMatch = styleAfterDrag.match(/translate3d\(([-\d.]+)px/)
    const panX = panMatch ? Number(panMatch[1]) : 0
    expect(panX).toBeLessThanOrEqual(-80)

    // Losing capture on the viewport itself DOES end the drag and clear the pointer
    const vpLost = new Event('lostpointercapture', { bubbles: true })
    Object.defineProperty(vpLost, 'pointerId', { value: 21 })
    vp.element.dispatchEvent(vpLost)
    await nextTick()
    expect(vp.classes()).not.toContain('dragging')

    w.unmount()
  })

  it('dims and disables Post note when the note box is empty and lights it up once text is entered', async () => {
    const w = mount(PicturePanel)
    await nextTick()
    const img = w.find('img.cm-pic-img')
    img.element.getBoundingClientRect = () => ({ left: 200, top: 100, width: 800, height: 600, right: 1000, bottom: 700, x: 200, y: 100, toJSON() {} }) as DOMRect
    await img.trigger('click', { clientX: 500, clientY: 350 })
    await nextTick()

    const submitBtn = w.find('button.cm-pic-submit')
    expect(submitBtn.exists()).toBe(true)
    expect(submitBtn.text()).toBe('Post note')
    expect((submitBtn.element as HTMLButtonElement).disabled).toBe(true)

    await w.find('textarea.cm-pic-note-input').setValue('   ')
    await nextTick()
    expect((submitBtn.element as HTMLButtonElement).disabled).toBe(true)

    await w.find('textarea.cm-pic-note-input').setValue('Warmer gold here')
    await nextTick()
    expect((submitBtn.element as HTMLButtonElement).disabled).toBe(false)

    // Stylesheets must visually dim disabled .cm-send and .cm-pic-submit (no bright glow or hover lift when off)
    const fsMod = (await import(/* @vite-ignore */ 'node:fs' as string)) as {
      readFileSync: (p: string, enc: string) => string
    }
    const shipCss = fsMod.readFileSync('src/styles/ship.css', 'utf8')
    expect(shipCss).toMatch(/\.cm-send:disabled\s*\{[^}]*opacity:\s*0\.[3-5]/s)
    expect(shipCss).toMatch(/\.cm-send:disabled\s*\{[^}]*box-shadow:\s*none/s)
    expect(shipCss).not.toMatch(/\.cm-send:hover\s*\{/)

    const picVue = fsMod.readFileSync('src/components/PicturePanel.vue', 'utf8')
    expect(picVue).toMatch(/\.cm-pic-submit:disabled\s*\{[^}]*opacity:\s*0\.[3-5]/s)
    expect(picVue).toMatch(/\.cm-pic-submit:disabled\s*\{[^}]*box-shadow:\s*none/s)

    w.unmount()
  })
})
