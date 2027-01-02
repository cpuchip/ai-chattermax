import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import SceneRoomView from './SceneRoomView.vue'
import { state, actions } from '../store'
import { defaultRoomScene } from '../lib/sceneDefaults'
import type { Room, SceneDefinition } from '../api'

function makeRoom(overrides: Partial<Room> = {}): Room {
  return {
    id: 'room-phone',
    serverId: 'sv-1',
    slug: 'workshop',
    name: 'Workshop',
    visibility: 'public',
    hasScene: true,
    roomKind: 'working',
    workingPaused: false,
    stops: [],
    ...overrides,
  }
}

function parseStageTransform(styleAttr: string): { x: number; y: number; scale: number } {
  const m = styleAttr.match(/translate3d\(([-\d.]+)px,\s*([-\d.]+)px,\s*0(?:px)?\)\s*scale\(([-\d.]+)\)/)
  if (!m) throw new Error(`Missing transform in style: ${styleAttr}`)
  return { x: Number(m[1]), y: Number(m[2]), scale: Number(m[3]) }
}

function makeLegacySavedGrayScene(): SceneDefinition {
  return {
    version: 1,
    width: 1600,
    height: 900,
    layers: [{ name: 'room-base', file: '', z: 1 }],
    places: [
      { name: 'window', kind: 'window', x: 440, y: 22, w: 725, h: 368, z: 5, label: 'Window' },
      { name: 'table-pictures', kind: 'table', x: 10, y: 268, w: 172, h: 372, z: 10, label: 'Pictures', open: false },
      { name: 'table-ideas', kind: 'table', x: 218, y: 195, w: 228, h: 310, z: 10, label: 'Ideas', open: true },
      { name: 'table-building', kind: 'table', x: 1050, y: 312, w: 250, h: 222, z: 10, label: 'Building', open: true },
      { name: 'table-sound', kind: 'table', x: 1305, y: 295, w: 145, h: 290, z: 10, label: 'Sound', open: false },
      { name: 'standing-place', kind: 'floor', x: 700, y: 770, w: 198, h: 102, z: 12, label: 'Standing place' },
      { name: 'intercom', kind: 'figure', x: 1284, y: 476, w: 50, h: 238, z: 14, label: 'Intercom' },
      { name: 'kettle', kind: 'figure', x: 62, y: 545, w: 128, h: 190, z: 14, label: 'Kettle' },
      { name: 'shelf', kind: 'figure', x: 103, y: 186, w: 77, h: 44, z: 14, label: 'Shelf' },
      { name: 'console', kind: 'console', x: 670, y: 520, w: 260, h: 195, z: 15, label: 'Console' },
      { name: 'work-over-console', kind: 'console', x: 723, y: 297, w: 203, h: 225, z: 16, label: 'Work display' },
      { name: 'figure-1', kind: 'figure', x: 565, y: 310, w: 142, h: 297, z: 18, label: 'Figure 1' },
      { name: 'figure-2', kind: 'figure', x: 186, y: 350, w: 188, h: 258, z: 18, label: 'Figure 2' },
      { name: 'figure-3', kind: 'figure', x: 398, y: 264, w: 168, h: 255, z: 18, label: 'Figure 3' },
      { name: 'figure-4', kind: 'figure', x: 1165, y: 312, w: 140, h: 222, z: 18, label: 'Figure 4' },
      { name: 'figure-5', kind: 'figure', x: 1375, y: 372, w: 192, h: 350, z: 18, label: 'Figure 5' },
      { name: 'chair-3', kind: 'chair', x: 430, y: 443, w: 178, h: 205, z: 22, label: 'Chair 3' },
      { name: 'chair-4', kind: 'chair', x: 996, y: 463, w: 172, h: 205, z: 22, label: 'Chair 4' },
      { name: 'chair-1', kind: 'chair', x: 353, y: 588, w: 235, h: 245, z: 24, label: 'Chair 1' },
      { name: 'chair-2', kind: 'chair', x: 1012, y: 588, w: 235, h: 245, z: 24, label: 'Chair 2' },
    ],
  }
}

describe('SceneRoomView phone gray room fit and layout', () => {
  let roCallback: (() => void) | null = null
  let mockedRect = { width: 360, height: 433 }
  let isPhoneViewport = true

  beforeEach(() => {
    vi.restoreAllMocks()
    roCallback = null
    mockedRect = { width: 360, height: 433 }
    isPhoneViewport = true

    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: isPhoneViewport && query.includes('max-width: 820px'),
      media: query,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))

    vi.stubGlobal('ResizeObserver', class {
      constructor(cb: () => void) {
        roCallback = cb
      }
      observe() {}
      disconnect() {}
    })

    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      if (this.getAttribute('data-testid') === 'scene-viewport') {
        return {
          x: 0,
          y: 0,
          left: 0,
          top: 0,
          width: mockedRect.width,
          height: mockedRect.height,
          right: mockedRect.width,
          bottom: mockedRect.height,
          toJSON: () => ({}),
        } as DOMRect
      }
      return {
        x: 0, y: 0, left: 0, top: 0, width: 0, height: 0, right: 0, bottom: 0, toJSON: () => ({}),
      } as DOMRect
    })

    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 'sv-1', slug: 'sv', name: 'Hall', ownerUserId: 'u-alice' }]
    state.currentServerId = 'sv-1'
    state.connected = true
    state.registry = []
    state.sceneChairNotice = {}
    state.roomScenes['room-phone'] = {
      exists: true,
      canEdit: true,
      scene: defaultRoomScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }
    vi.spyOn(actions, 'loadRoomScene').mockResolvedValue(undefined)
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it.each([
    { label: '360x601 real-frame upright', width: 338, height: 341 },
    { label: '411x687 real-frame upright', width: 389, height: 427 },
    { label: '601x360 sideways', width: 579, height: 200 },
    { label: '601x360 sideways tight', width: 579, height: 164 },
  ])('opens fitted without clipping at $label', async ({ width, height }) => {
    vi.useFakeTimers()
    mockedRect = { width, height }
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()

    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()

    const stage = wrapper.find('.cm-scene-stage')
    const style = stage.attributes('style') || ''
    const cam = parseStageTransform(style)
    const stageW = Number(style.match(/width:\s*(\d+)px/)?.[1] || 1600)
    const stageH = Number(style.match(/height:\s*(\d+)px/)?.[1] || 900)
    if (width <= height * 1.15) {
      expect(stageW).toBe(900)
      expect(stageH).toBe(900)
      expect(cam.scale).toBeGreaterThanOrEqual(0.36)
    } else {
      expect(stageW).toBe(1600)
      expect(stageH).toBe(900)
    }
    expect(cam.x).toBeGreaterThanOrEqual(0)
    expect(cam.y).toBeGreaterThanOrEqual(0)
    expect(cam.x + stageW * cam.scale).toBeLessThanOrEqual(width + 0.5)
    expect(cam.y + stageH * cam.scale).toBeLessThanOrEqual(height + 0.5)

    wrapper.unmount()
  })

  it('keeps arrangement and camera frozen while a text field has focus (soft keyboard open)', async () => {
    vi.useFakeTimers()
    mockedRect = { width: 338, height: 341 }
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() }, attachTo: document.body })
    await nextTick()
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()

    const beforeStyle = wrapper.find('.cm-scene-stage').attributes('style') || ''
    expect(beforeStyle).toContain('width: 900px')
    expect(beforeStyle).toContain('height: 900px')

    // Focus the chat input (simulates opening the phone keyboard, shrinking viewport to 338x80).
    const inputEl = wrapper.find('.cm-scene-chat-input').element as HTMLInputElement
    inputEl.focus()
    mockedRect = { width: 338, height: 80 }
    roCallback?.()
    await vi.advanceTimersByTimeAsync(150)
    await nextTick()

    const whileTypingStyle = wrapper.find('.cm-scene-stage').attributes('style') || ''
    expect(whileTypingStyle).toContain('width: 900px')
    expect(whileTypingStyle).toContain('height: 900px')
    expect(parseStageTransform(whileTypingStyle).scale).toBeCloseTo(parseStageTransform(beforeStyle).scale, 3)

    wrapper.unmount()
  })

  it('summarizes 12 upright agents with "+ 4 more" on the last card and marks phone-room view class', async () => {
    vi.useFakeTimers()
    mockedRect = { width: 338, height: 341 }
    state.roomScenes['room-phone'] = {
      exists: true,
      canEdit: true,
      scene: defaultRoomScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [
        { id: 'u-alice', name: 'Alice', kind: 'human' },
        ...Array.from({ length: 12 }, (_, i) => ({
          id: `agent-${i + 1}`,
          name: `Helper ${i + 1}`,
          kind: 'persona' as const,
          status: 'working',
        })),
      ],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()

    expect(wrapper.find('.cm-scene-shell').classes()).toContain('is-phone-room-view')
    const stageStyle = wrapper.find('.cm-scene-stage').attributes('style') || ''
    expect(stageStyle).toContain('width: 900px')
    expect(stageStyle).toContain('height: 1060px')

    const figs = wrapper.findAll('.cm-scene-place.kind-figure')
    expect(figs.length).toBe(8)
    expect(figs[7].text()).toContain('+ 5 more')

    wrapper.unmount()
  })

  it('keeps painted and custom rooms opening centered/zoomed on phone without gray-default class', async () => {
    vi.useFakeTimers()
    mockedRect = { width: 360, height: 433 }
    const painted = makeLegacySavedGrayScene()
    painted.layers = [{ name: 'room-base', file: 'file-art-1', z: 1 }]
    state.roomScenes['room-phone'] = {
      exists: true,
      canEdit: true,
      scene: painted,
      layerStatuses: [{ name: 'room-base', file: 'file-art-1', url: '/api/files/file-art-1', missing: false }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()

    const stage = wrapper.find('.cm-scene-stage')
    expect(stage.classes()).not.toContain('is-gray-default')
    const cam = parseStageTransform(stage.attributes('style') || '')
    expect(cam.scale).toBeGreaterThan(0.45)
    wrapper.unmount()

    // Custom gray room (only one table moved) also keeps its saved coordinates and non-gray-default camera.
    const movedTable = makeLegacySavedGrayScene()
    movedTable.places = movedTable.places.map((p) => (p.name === 'table-ideas' ? { ...p, x: 250 } : p))
    state.roomScenes['room-phone'] = {
      exists: true,
      canEdit: true,
      scene: movedTable,
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }
    const w2 = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await w2.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()
    expect(w2.find('.cm-scene-stage').classes()).not.toContain('is-gray-default')
    expect(w2.find('[data-testid="scene-place-table-ideas"]').attributes('style')).toContain('left: 250px')
    w2.unmount()
  })

  it('shows the exact saved JSON in Edit scene rather than the upgraded or portrait display layout', async () => {
    mockedRect = { width: 360, height: 433 }
    const saved = makeLegacySavedGrayScene()
    state.roomScenes['room-phone'] = {
      exists: true,
      canEdit: true,
      scene: saved,
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await wrapper.find('[data-testid="scene-edit-btn"]').trigger('click')
    await nextTick()

    const ta = wrapper.find('.cm-scene-editor-ta')
    const parsed = JSON.parse((ta.element as HTMLTextAreaElement).value) as SceneDefinition
    expect(parsed.width).toBe(1600)
    expect(parsed.height).toBe(900)
    expect(parsed.places.find((p) => p.name === 'chair-3')?.x).toBe(430)
    expect(parsed.places.find((p) => p.name === 'chair-3')?.y).toBe(443)
    wrapper.unmount()
  })

  it('refits on phone rotation before manual zoom, and keeps manual zoom after user zooms in', async () => {
    vi.useFakeTimers()
    mockedRect = { width: 360, height: 433 }
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()

    // Rotate phone to sideways (601x192) before any manual zoom -> refits cleanly inside 192px height.
    mockedRect = { width: 601, height: 192 }
    roCallback?.()
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()

    const afterRotate = parseStageTransform(wrapper.find('.cm-scene-stage').attributes('style') || '')
    expect(afterRotate.y).toBeGreaterThanOrEqual(0)
    expect(afterRotate.y + 900 * afterRotate.scale).toBeLessThanOrEqual(192.5)

    // User manually zooms in -> subsequent resize does not throw away their zoom.
    await wrapper.find('[data-testid="scene-zoom-in"]').trigger('click')
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()
    const zoomed = parseStageTransform(wrapper.find('.cm-scene-stage').attributes('style') || '')
    expect(zoomed.scale).toBeGreaterThan(afterRotate.scale)

    mockedRect = { width: 601, height: 184 }
    roCallback?.()
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()
    const afterMinorResize = parseStageTransform(wrapper.find('.cm-scene-stage').attributes('style') || '')
    expect(afterMinorResize.scale).toBeCloseTo(zoomed.scale, 3)

    wrapper.unmount()
  })

  it('separates chairs on an already-saved legacy unpainted default gray room without altering chair sitting rules', async () => {
    const sitSpy = vi.spyOn(actions, 'sitInChair').mockResolvedValue({ chairs: [], here: [] })
    state.roomScenes['room-phone'] = {
      exists: true,
      canEdit: true,
      scene: makeLegacySavedGrayScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [
        { chair: 'chair-2', userId: 'u-bob', name: 'Bob', state: 'sitting', satAt: '2026-12-30T00:00:00Z' },
      ],
      here: [
        { id: 'u-alice', name: 'Alice', kind: 'human' },
        { id: 'u-bob', name: 'Bob', kind: 'human', chair: 'chair-2', state: 'sitting' },
      ],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()

    const box = (name: string) => {
      const style = wrapper.find(`[data-testid="scene-place-${name}"]`).attributes('style') || ''
      const get = (prop: string) => {
        const m = style.match(new RegExp(`${prop}:\\s*([\\d.]+)px`))
        return m ? Number(m[1]) : NaN
      }
      return { x: get('left'), y: get('top'), w: get('width'), h: get('height') }
    }

    const c1 = box('chair-1')
    const c2 = box('chair-2')
    const c3 = box('chair-3')
    const c4 = box('chair-4')
    const overlap = (a: typeof c1, b: typeof c1) =>
      Math.max(0, Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x)) *
      Math.max(0, Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y))

    expect(overlap(c1, c3)).toBe(0)
    expect(overlap(c2, c4)).toBe(0)
    expect(overlap(c1, c2)).toBe(0)
    expect(overlap(c3, c4)).toBe(0)

    // Chair rules unchanged: tapping taken chair-2 warns without sitting; tapping empty chair-3 sits.
    await wrapper.find('[data-testid="scene-place-chair-2"]').trigger('click')
    expect(sitSpy).not.toHaveBeenCalled()
    expect(wrapper.find('.cm-scene-alerts').text()).toContain('Chair 2 is already taken by Bob')

    await wrapper.find('[data-testid="scene-place-chair-3"]').trigger('click')
    expect(sitSpy).toHaveBeenCalledTimes(1)
    expect(sitSpy).toHaveBeenLastCalledWith('room-phone', 'chair-3')

    wrapper.unmount()
  })

  it('refits on desktop window resize even when a text input has focus', async () => {
    vi.useFakeTimers()
    isPhoneViewport = false
    mockedRect = { width: 726, height: 456 }
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()

    const before = parseStageTransform(wrapper.find('.cm-scene-stage').attributes('style') || '')
    expect(before.scale).toBeCloseTo((726 - 24) / 1600, 2)

    const input = document.createElement('input')
    document.body.appendChild(input)
    input.focus()

    // Desktop window shrinks vertically (e.g. 1280x600) while cursor is in message box -> must refit!
    mockedRect = { width: 726, height: 336 }
    roCallback?.()
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()

    const after = parseStageTransform(wrapper.find('.cm-scene-stage').attributes('style') || '')
    expect(after.scale).toBeLessThan(before.scale)
    expect(after.y + 900 * after.scale).toBeLessThanOrEqual(336.5)

    input.remove()
    wrapper.unmount()
  })

  it('refits to landscape when rotating a phone sideways even if the text input still holds focus', async () => {
    vi.useFakeTimers()
    mockedRect = { width: 338, height: 341 }
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()

    const input = document.createElement('input')
    document.body.appendChild(input)
    input.focus()

    // Keyboard opens (same width, smaller height) -> holds still at 900x900.
    mockedRect = { width: 338, height: 80 }
    roCallback?.()
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()
    expect(wrapper.find('.cm-scene-stage').attributes('style') || '').toContain('width: 900px')

    // Keyboard closes, then user turns phone sideways while input still holds focus (width changes 338 -> 579).
    mockedRect = { width: 579, height: 100 }
    roCallback?.()
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()

    const stageStyle = wrapper.find('.cm-scene-stage').attributes('style') || ''
    expect(stageStyle).toContain('width: 1600px')
    expect(stageStyle).toContain('height: 900px')
    const after = parseStageTransform(stageStyle)
    expect(after.y).toBeGreaterThanOrEqual(-0.5)
    expect(after.y + 900 * after.scale).toBeLessThanOrEqual(100.5)

    input.remove()
    wrapper.unmount()
  })

  it('replays a deferred scene height growth (900 -> 1060) once the phone keyboard closes', async () => {
    vi.useFakeTimers()
    mockedRect = { width: 338, height: 341 }
    state.roomScenes['room-phone'] = {
      exists: true,
      canEdit: true,
      scene: makeLegacySavedGrayScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [
        { id: 'u-alice', name: 'Alice', kind: 'human' },
        { id: 'bot-1', name: 'Helper 1', kind: 'persona' },
        { id: 'bot-2', name: 'Helper 2', kind: 'persona' },
        { id: 'bot-3', name: 'Helper 3', kind: 'persona' },
        { id: 'bot-4', name: 'Helper 4', kind: 'persona' },
      ],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await nextTick()
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(350)
    await nextTick()

    const before = parseStageTransform(wrapper.find('.cm-scene-stage').attributes('style') || '')
    expect(wrapper.find('.cm-scene-stage').attributes('style') || '').toContain('height: 900px')

    const input = document.createElement('input')
    document.body.appendChild(input)
    input.focus()

    // Keyboard opens -> freeze activates.
    mockedRect = { width: 338, height: 80 }
    roCallback?.()
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()

    // Fifth agent arrives while typing -> scene grows 900x900 -> 900x1060, deferred during freeze.
    state.roomScenes['room-phone'] = {
      ...state.roomScenes['room-phone'],
      here: [
        ...state.roomScenes['room-phone'].here,
        { id: 'bot-5', name: 'Helper 5', kind: 'persona' },
      ],
    }
    await nextTick()
    const duringFreeze = parseStageTransform(wrapper.find('.cm-scene-stage').attributes('style') || '')
    expect(duringFreeze.scale).toBeCloseTo(before.scale, 3)

    // Keyboard closes (height returns to 341) even if focus stays -> camera catches up to 900x1060 and fits whole!
    mockedRect = { width: 338, height: 341 }
    roCallback?.()
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()

    const afterClose = parseStageTransform(wrapper.find('.cm-scene-stage').attributes('style') || '')
    expect(afterClose.scale).toBeLessThan(before.scale)
    expect(afterClose.y + 1060 * afterClose.scale).toBeLessThanOrEqual(341.5)

    input.remove()
    wrapper.unmount()
  })
})
