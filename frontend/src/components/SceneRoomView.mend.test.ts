import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import SceneRoomView from './SceneRoomView.vue'
import { state, actions } from '../store'
import { api, type Room, type SceneDefinition } from '../api'

function makeRoom(overrides: Partial<Room> = {}): Room {
  return {
    id: 'room-1',
    serverId: 'sv-1',
    slug: 'bridge',
    name: 'Bridge',
    visibility: 'public',
    hasScene: true,
    roomKind: 'working',
    workingPaused: false,
    stops: [],
    ...overrides,
  }
}

function makeScene(): SceneDefinition {
  return {
    version: 1,
    width: 1600,
    height: 900,
    layers: [
      { name: 'room-base', file: 'file-1', z: 1 },
      { name: 'backdrop', file: '', z: 2 },
    ],
    places: [
      { name: 'table-ideas', kind: 'table', x: 230, y: 200, w: 165, h: 245, z: 10, label: 'Ideas', open: true },
      { name: 'chair-1', kind: 'chair', x: 295, y: 555, w: 270, h: 290, z: 20, label: 'Chair 1' },
      { name: 'chair-2', kind: 'chair', x: 640, y: 555, w: 270, h: 290, z: 20, label: 'Chair 2' },
    ],
  }
}

function dispatchPointer(el: Element, type: string, init: { pointerId?: number; clientX: number; clientY: number; pointerType?: string }) {
  const ev = new Event(type, { bubbles: true, cancelable: true }) as PointerEvent
  Object.defineProperty(ev, 'pointerId', { value: init.pointerId ?? 1 })
  Object.defineProperty(ev, 'clientX', { value: init.clientX })
  Object.defineProperty(ev, 'clientY', { value: init.clientY })
  if (init.pointerType !== undefined) {
    Object.defineProperty(ev, 'pointerType', { value: init.pointerType })
  }
  el.dispatchEvent(ev)
}

describe('SceneRoomView gray-room mends', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      media: '',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 'sv-1', slug: 'sv', name: 'Hall', ownerUserId: 'u-alice' }]
    state.currentServerId = 'sv-1'
    state.connected = true
    state.registry = []
    state.sceneChairNotice = {}
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: true,
      scene: makeScene(),
      layerStatuses: [
        { name: 'room-base', file: 'file-1', url: '/api/files/file-1', missing: false },
        { name: 'backdrop', missing: true },
      ],
      chairs: [
        { chair: 'chair-2', userId: 'u-bob', name: 'Bob', state: 'sitting', satAt: '2026-12-30T00:00:00Z' },
      ],
      here: [
        { id: 'u-alice', name: 'Alice', kind: 'human' },
        { id: 'u-bob', name: 'Bob', kind: 'human', chair: 'chair-2', state: 'sitting' },
      ],
    }
    vi.spyOn(actions, 'loadRoomScene').mockResolvedValue(undefined)
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('mend 1a: after dragging empty stage, stage chairs and list chair buttons answer again', async () => {
    const sitSpy = vi.spyOn(actions, 'sitInChair').mockResolvedValue({ chairs: [], here: [] })
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    const viewport = wrapper.find('[data-testid="scene-viewport"]').element
    const stageChair1 = wrapper.find('[data-testid="scene-place-chair-1"]')
    const listChair1 = wrapper.find('[data-testid="scene-list-chair-1"]')

    // Drag on an empty spot of the stage viewport (>2px).
    dispatchPointer(viewport, 'pointerdown', { pointerId: 1, clientX: 50, clientY: 50 })
    dispatchPointer(viewport, 'pointermove', { pointerId: 1, clientX: 110, clientY: 85 })
    dispatchPointer(viewport, 'pointerup', { pointerId: 1, clientX: 110, clientY: 85 })

    // Immediately clicking the list chair button must sit (never blocked by stage drag).
    await listChair1.trigger('click')
    expect(sitSpy).toHaveBeenCalledTimes(1)
    expect(sitSpy).toHaveBeenLastCalledWith('room-1', 'chair-1')

    // Drag again, then tap the stage chair with pointerdown -> pointerup -> click.
    dispatchPointer(viewport, 'pointerdown', { pointerId: 2, clientX: 50, clientY: 50 })
    dispatchPointer(viewport, 'pointermove', { pointerId: 2, clientX: 90, clientY: 70 })
    dispatchPointer(viewport, 'pointerup', { pointerId: 2, clientX: 90, clientY: 70 })

    dispatchPointer(stageChair1.element, 'pointerdown', { pointerId: 3, clientX: 310, clientY: 570 })
    dispatchPointer(stageChair1.element, 'pointerup', { pointerId: 3, clientX: 310, clientY: 570 })
    await stageChair1.trigger('click')
    expect(sitSpy).toHaveBeenCalledTimes(2)
    expect(sitSpy).toHaveBeenLastCalledWith('room-1', 'chair-1')

    wrapper.unmount()
  })

  it('mend 1b: a drag that begins on a chair never counts as a tap, while the next clean tap sits', async () => {
    const sitSpy = vi.spyOn(actions, 'sitInChair').mockResolvedValue({ chairs: [], here: [] })
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    const stageChair1 = wrapper.find('[data-testid="scene-place-chair-1"]')
    const stageTable = wrapper.find('[data-testid="scene-place-table-ideas"]')

    // Start dragging directly on chair-1 (>4px movement), release on chair-1, browser fires click.
    dispatchPointer(stageChair1.element, 'pointerdown', { pointerId: 10, clientX: 320, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointermove', { pointerId: 10, clientX: 342, clientY: 594 })
    dispatchPointer(stageChair1.element, 'pointerup', { pointerId: 10, clientX: 342, clientY: 594 })
    await stageChair1.trigger('click')
    expect(sitSpy).not.toHaveBeenCalled()

    // Same for a drag starting on a non-chair place button.
    dispatchPointer(stageTable.element, 'pointerdown', { pointerId: 11, clientX: 250, clientY: 220 })
    dispatchPointer(stageTable.element, 'pointermove', { pointerId: 11, clientX: 270, clientY: 240 })
    dispatchPointer(stageTable.element, 'pointerup', { pointerId: 11, clientX: 270, clientY: 240 })
    await stageTable.trigger('click')
    expect(wrapper.find('.cm-scene-status').exists()).toBe(false)

    // Next clean tap on chair-1 sits cleanly.
    dispatchPointer(stageChair1.element, 'pointerdown', { pointerId: 12, clientX: 320, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointerup', { pointerId: 12, clientX: 320, clientY: 580 })
    await stageChair1.trigger('click')
    expect(sitSpy).toHaveBeenCalledTimes(1)
    expect(sitSpy).toHaveBeenLastCalledWith('room-1', 'chair-1')

    wrapper.unmount()
  })

  it('mend 1c: touch movement of 10px on a chair still sits (15px threshold), while 24px touch or 10px mouse does not', async () => {
    const sitSpy = vi.spyOn(actions, 'sitInChair').mockResolvedValue({ chairs: [], here: [] })
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    const stageChair1 = wrapper.find('[data-testid="scene-place-chair-1"]')

    // Touch finger moves 10px on chair -> still counts as a tap and sits (<= 15px).
    dispatchPointer(stageChair1.element, 'pointerdown', { pointerId: 20, pointerType: 'touch', clientX: 320, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointermove', { pointerId: 20, pointerType: 'touch', clientX: 310, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointerup', { pointerId: 20, pointerType: 'touch', clientX: 310, clientY: 580 })
    await stageChair1.trigger('click')
    expect(sitSpy).toHaveBeenCalledTimes(1)

    // Touch finger moves 24px on chair -> drag (> 15px), does NOT sit.
    dispatchPointer(stageChair1.element, 'pointerdown', { pointerId: 21, pointerType: 'touch', clientX: 320, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointermove', { pointerId: 21, pointerType: 'touch', clientX: 296, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointerup', { pointerId: 21, pointerType: 'touch', clientX: 296, clientY: 580 })
    await stageChair1.trigger('click')
    expect(sitSpy).toHaveBeenCalledTimes(1)

    // Mouse moves 10px on chair -> drag (> 6px), does NOT sit.
    dispatchPointer(stageChair1.element, 'pointerdown', { pointerId: 22, pointerType: 'mouse', clientX: 320, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointermove', { pointerId: 22, pointerType: 'mouse', clientX: 310, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointerup', { pointerId: 22, pointerType: 'mouse', clientX: 310, clientY: 580 })
    await stageChair1.trigger('click')
    expect(sitSpy).toHaveBeenCalledTimes(1)

    wrapper.unmount()
  })

  it('point 4: a drag that begins on a stage chair or table moves the picture without activating the button, while clean taps still work', async () => {
    vi.useFakeTimers()
    const sitSpy = vi.spyOn(actions, 'sitInChair').mockResolvedValue({ chairs: [], here: [] })
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await vi.advanceTimersByTimeAsync(250)
    await nextTick()
    // Zoom in so the stage is larger than the viewport and can pan freely.
    await wrapper.find('[data-testid="scene-zoom-in"]').trigger('click')
    await vi.advanceTimersByTimeAsync(250)
    await nextTick()
    const stage = wrapper.find('.cm-scene-stage')
    const stageChair1 = wrapper.find('[data-testid="scene-place-chair-1"]')
    const stageTable = wrapper.find('[data-testid="scene-place-table-ideas"]')

    const beforeChairDrag = stage.attributes('style') || ''

    // Touch drag starting directly on chair-1 (>15px) must move the picture and NOT sit.
    dispatchPointer(stageChair1.element, 'pointerdown', { pointerId: 30, pointerType: 'touch', clientX: 320, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointermove', { pointerId: 30, pointerType: 'touch', clientX: 250, clientY: 520 })
    dispatchPointer(stageChair1.element, 'pointerup', { pointerId: 30, pointerType: 'touch', clientX: 250, clientY: 520 })
    await stageChair1.trigger('click')
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()
    const afterChairDrag = stage.attributes('style') || ''
    expect(afterChairDrag).not.toBe(beforeChairDrag)
    expect(sitSpy).not.toHaveBeenCalled()

    // Mouse drag starting directly on table-ideas (>6px) must move the picture and NOT focus/open the table.
    dispatchPointer(stageTable.element, 'pointerdown', { pointerId: 31, pointerType: 'mouse', clientX: 200, clientY: 180 })
    dispatchPointer(stageTable.element, 'pointermove', { pointerId: 31, pointerType: 'mouse', clientX: 260, clientY: 225 })
    dispatchPointer(stageTable.element, 'pointerup', { pointerId: 31, pointerType: 'mouse', clientX: 260, clientY: 225 })
    await stageTable.trigger('click')
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()
    const afterTableDrag = stage.attributes('style') || ''
    expect(afterTableDrag).not.toBe(afterChairDrag)
    expect(wrapper.find('.cm-scene-status').exists()).toBe(false)

    // Clean touch tap on chair-1 (8px wobble <= 15px) does NOT move the picture and DOES sit.
    dispatchPointer(stageChair1.element, 'pointerdown', { pointerId: 32, pointerType: 'touch', clientX: 320, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointermove', { pointerId: 32, pointerType: 'touch', clientX: 312, clientY: 580 })
    dispatchPointer(stageChair1.element, 'pointerup', { pointerId: 32, pointerType: 'touch', clientX: 312, clientY: 580 })
    await stageChair1.trigger('click')
    await vi.advanceTimersByTimeAsync(100)
    await nextTick()
    expect(stage.attributes('style') || '').toBe(afterTableDrag)
    expect(sitSpy).toHaveBeenCalledTimes(1)

    wrapper.unmount()
  })

  it('mend 3: Remove scene asks first, explains what goes permanently, supports Cancel, and removes on confirm', async () => {
    const deleteSpy = vi.spyOn(actions, 'deleteRoomScene').mockResolvedValue(undefined)
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })

    await wrapper.find('[data-testid="scene-edit-btn"]').trigger('click')
    expect(wrapper.find('[data-testid="scene-editor-remove-dialog"]').exists()).toBe(false)

    // First click on "Remove scene" must NOT delete; it opens a confirmation dialog.
    await wrapper.find('[data-testid="scene-editor-remove"]').trigger('click')
    expect(deleteSpy).not.toHaveBeenCalled()

    const dialog = wrapper.find('[data-testid="scene-editor-remove-dialog"]')
    expect(dialog.exists()).toBe(true)
    expect(dialog.attributes('role')).toBe('alertdialog')
    const copy = dialog.text()
    expect(copy).toContain('cannot be undone')
    expect(copy).toContain('3 places')
    expect(copy).toContain('2 layers')
    expect(copy).toContain('1 painted')
    expect(copy).toContain('1 seated')
    expect(copy).toContain('Chat messages and uploaded pictures')

    // Cancel closes the confirmation without deleting.
    await wrapper.find('[data-testid="scene-editor-remove-cancel"]').trigger('click')
    expect(wrapper.find('[data-testid="scene-editor-remove-dialog"]').exists()).toBe(false)
    expect(deleteSpy).not.toHaveBeenCalled()

    // Confirming calls deleteRoomScene exactly once.
    await wrapper.find('[data-testid="scene-editor-remove"]').trigger('click')
    await wrapper.find('[data-testid="scene-editor-remove-confirm"]').trigger('click')
    expect(deleteSpy).toHaveBeenCalledTimes(1)
    expect(deleteSpy).toHaveBeenCalledWith('room-1')

    wrapper.unmount()
  })

  it('point 6: tapping a table in phone room view shows status inside the viewport, uses chair label in list, and differentiates Stop too failure', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query.includes('max-width: 820px'),
      media: query,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    state.roomScenes['room-1'].scene!.places.push({
      name: 'table-pictures',
      kind: 'table',
      x: 10,
      y: 268,
      w: 172,
      h: 372,
      z: 10,
      label: 'Pictures',
      open: false,
    })
    const workSpy = vi.spyOn(actions, 'updateRoomWork').mockRejectedValueOnce(new TypeError('Failed to fetch'))
    const wrapper = mount(SceneRoomView, {
      props: {
        room: makeRoom({
          workingPaused: true,
          stops: [{ userId: 'u-bob', name: 'Bob', stoppedAt: '2026-12-30T00:00:00Z' }],
        }),
      },
    })
    await nextTick()

    // In the list, Bob's seat uses the chair label ("Chair 2"), not the raw id ("chair-2").
    expect(wrapper.find('[data-testid="scene-list"]').text()).toContain('sitting in Chair 2')
    expect(wrapper.find('[data-testid="scene-list"]').text()).not.toContain('sitting in chair-2')

    // Failing "Stop too" while Bob's stop already stands must NOT falsely claim agents are not stopped.
    await wrapper.find('[data-testid="scene-stop-btn"]').trigger('click')
    await Promise.resolve()
    await nextTick()
    expect(workSpy).toHaveBeenCalledTimes(1)
    expect(wrapper.find('.cm-scene-alerts').text()).toContain('Could not add your stop. Try again.')
    expect(wrapper.find('.cm-scene-alerts').text()).not.toContain('The agents are NOT stopped')

    // Switch to phone room picture (list is hidden) and tap open + dark tables.
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="scene-list"]').exists()).toBe(false)

    await wrapper.find('[data-testid="scene-place-table-ideas"]').trigger('click')
    await nextTick()
    const vpStatus = wrapper.find('[data-testid="scene-viewport-status"]')
    expect(vpStatus.exists()).toBe(true)
    expect(vpStatus.text()).toContain('Ideas: open table.')

    await wrapper.find('[data-testid="scene-place-table-pictures"]').trigger('click')
    await nextTick()
    expect(wrapper.find('[data-testid="scene-viewport-status"]').text()).toContain('Pictures: not in use yet.')

    wrapper.unmount()
  })
})

describe('store scene.focus tracking (mend 2)', () => {
  const sentFrames: Array<Record<string, unknown>> = []
  let activeSockets: MockWebSocket[] = []

  class MockWebSocket {
    static OPEN = 1
    static CLOSED = 3
    readyState = MockWebSocket.OPEN
    onopen: (() => void) | null = null
    onclose: (() => void) | null = null
    onmessage: ((ev: { data: string }) => void) | null = null
    constructor(public url: string) {
      activeSockets.push(this)
    }
    send(raw: string) {
      sentFrames.push(JSON.parse(raw))
    }
    close() {
      this.readyState = MockWebSocket.CLOSED
      this.onclose?.()
    }
    triggerOpen() {
      this.readyState = MockWebSocket.OPEN
      this.onopen?.()
    }
  }

  beforeEach(() => {
    vi.restoreAllMocks()
    sentFrames.length = 0
    activeSockets = []
    vi.stubGlobal('WebSocket', MockWebSocket)
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' })
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 'sv-1', slug: 'sv', name: 'Hall', ownerUserId: 'u-alice' }]
    state.currentServerId = 'sv-1'
    state.rooms = [
      makeRoom({ id: 'room-a', name: 'Alpha' }),
      makeRoom({ id: 'room-b', name: 'Beta' }),
    ]
    state.dms = [{ id: 'dm-1', otherUser: { id: 'u-bob', displayName: 'Bob' } } as any]
    state.currentRoomId = ''
    state.currentDMId = ''
    state.ui.view = 'chat'
    state.bridgeEnabled = true
    state.sharedPageEnabled = true
    state.shipEnabled = true
    state.shipOpen = false
    vi.spyOn(api, 'logout').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadPins').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadRoomTasks').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadRoomCards').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadRoomNotifPref').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadRoomScene').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadSharedPage').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadMeOpen').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadDndRoster').mockResolvedValue(undefined)
    vi.spyOn(actions, 'refreshServerState').mockResolvedValue(undefined)
    vi.spyOn(actions, 'checkFilesHealth').mockResolvedValue(undefined)
    vi.spyOn(actions, 'selectServer').mockResolvedValue(undefined)
    vi.spyOn(api, 'servers').mockResolvedValue(state.servers)
    vi.spyOn(api, 'notifications').mockResolvedValue([])
    vi.spyOn(api, 'commands').mockResolvedValue([])
    vi.spyOn(api, 'rooms').mockResolvedValue(state.rooms)
    vi.spyOn(api, 'personas').mockResolvedValue([])
  })

  afterEach(async () => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' })
    await actions.logout()
  })

  it('sends scene.focus with the single active room or empty string across room, DM, view, ship, visibility, and reconnect transitions', async () => {
    await actions.logout()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 'sv-1', slug: 'sv', name: 'Hall', ownerUserId: 'u-alice' }]
    state.currentServerId = 'sv-1'
    state.rooms = [
      makeRoom({ id: 'room-a', name: 'Alpha' }),
      makeRoom({ id: 'room-b', name: 'Beta' }),
    ]
    state.bridgeEnabled = true
    state.sharedPageEnabled = true
    state.shipEnabled = true

    await actions.afterAuth()
    expect(activeSockets.length).toBeGreaterThan(0)
    const ws = activeSockets[activeSockets.length - 1]
    ws.triggerOpen()
    await nextTick()

    const focusChannels = () => sentFrames.filter((f) => f.type === 'scene.focus').map((f) => f.channel)
    sentFrames.length = 0

    // Select room-a -> scene.focus('room-a')
    actions.selectRoom('room-a')
    await nextTick()
    expect(focusChannels()).toContain('room-a')
    sentFrames.length = 0

    // Switch to room-b -> scene.focus('room-b')
    actions.selectRoom('room-b')
    await nextTick()
    expect(focusChannels()).toEqual(['room-b'])
    sentFrames.length = 0

    // Switch to DM -> scene.focus('')
    actions.selectDM('dm-1')
    await nextTick()
    expect(focusChannels()).toEqual([''])
    sentFrames.length = 0

    // Back to room-a -> scene.focus('room-a')
    actions.selectRoom('room-a')
    await nextTick()
    expect(focusChannels()).toEqual(['room-a'])
    sentFrames.length = 0

    // Open Settings -> scene.focus('')
    actions.openSettings()
    await nextTick()
    expect(focusChannels()).toEqual([''])
    sentFrames.length = 0

    // Back to room-a, then open Ship overlay -> scene.focus(''), close Ship -> scene.focus('room-a')
    actions.selectRoom('room-a')
    await nextTick()
    sentFrames.length = 0
    actions.openShip()
    await nextTick()
    expect(focusChannels()).toEqual([''])
    sentFrames.length = 0
    actions.closeShip()
    await nextTick()
    expect(focusChannels()).toEqual(['room-a'])
    sentFrames.length = 0

    // Hide tab -> scene.focus(''), show tab -> scene.focus('room-a')
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' })
    document.dispatchEvent(new Event('visibilitychange'))
    await nextTick()
    expect(focusChannels()).toEqual([''])
    sentFrames.length = 0

    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' })
    document.dispatchEvent(new Event('visibilitychange'))
    await nextTick()
    expect(focusChannels()).toEqual(['room-a'])
    sentFrames.length = 0

    // Reconnect sends scene.focus('room-a') BEFORE re-subscribing channels
    ws.onclose?.()
    ws.triggerOpen()
    await nextTick()
    const focusIdx = sentFrames.findIndex((f) => f.type === 'scene.focus' && f.channel === 'room-a')
    const firstSubIdx = sentFrames.findIndex((f) => f.type === 'subscribe')
    expect(focusIdx).toBeGreaterThanOrEqual(0)
    if (firstSubIdx >= 0) {
      expect(focusIdx).toBeLessThan(firstSubIdx)
    }
  })
})
