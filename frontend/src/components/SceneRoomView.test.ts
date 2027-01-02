import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import SceneRoomView from './SceneRoomView.vue'
import { state, actions } from '../store'
import type { Room, SceneDefinition } from '../api'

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
      { name: 'helper-art', file: 'file-2', z: 18 },
    ],
    places: [
      { name: 'table-ideas', kind: 'table', x: 230, y: 200, w: 165, h: 245, z: 10, label: 'Ideas', open: true },
      { name: 'table-pictures', kind: 'table', x: 15, y: 265, w: 175, h: 370, z: 10, label: 'Pictures', open: false },
      { name: 'chair-1', kind: 'chair', x: 295, y: 555, w: 270, h: 290, z: 20, label: 'Chair 1' },
      { name: 'chair-2', kind: 'chair', x: 400, y: 410, w: 195, h: 215, z: 20, label: 'Chair 2' },
      { name: 'figure-1', kind: 'figure', x: 520, y: 300, w: 96, h: 130, z: 18, label: 'Helper', personaId: 'agent-1', layer: 'helper-art' },
      { name: 'window', kind: 'window', x: 420, y: 60, w: 760, h: 330, z: 5, label: '<img src=x onerror=alert(1)>' },
    ],
  }
}

describe('SceneRoomView', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    state.me = { id: 'u-alice', displayName: 'Alice' }
    state.servers = [{ id: 'sv-1', slug: 'sv', name: 'Hall', ownerUserId: 'u-alice' }]
    state.currentServerId = 'sv-1'
    state.registry = []
    state.sceneChairNotice = {}
    vi.spyOn(actions, 'loadRoomScene').mockResolvedValue(undefined)
  })

  it('renders gray box fallback on missing or errored layers, shows owner-only reason, and escapes labels as text', async () => {
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: true,
      scene: makeScene(),
      layerStatuses: [
        { name: 'room-base', file: 'file-1', missing: true, missingReason: 'the message carrying this picture was deleted' },
        { name: 'helper-art', file: 'file-2', url: '/api/files/file-2', missing: false },
      ],
      chairs: [],
      here: [
        { id: 'u-alice', name: 'Alice', kind: 'human' },
        { id: 'agent-1', name: 'Helper', kind: 'persona', status: 'working' },
        { id: 'agent-2', name: 'Scout', kind: 'persona' }, // no painted figure -> gray box with name
      ],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })

    // Missing room-base renders gray box with name + owner reason.
    const baseLayer = wrapper.find('[data-layer-name="room-base"]')
    expect(baseLayer.find('img').exists()).toBe(false)
    expect(baseLayer.text()).toContain('room-base')
    expect(baseLayer.text()).toContain('the message carrying this picture was deleted')

    // Connected agent-1 has painted layer; triggering @error falls back to gray box.
    const figLayer = wrapper.find('[data-layer-name="helper-art"]')
    expect(figLayer.find('img').attributes('src')).toBe('/api/files/file-2')
    await figLayer.find('img').trigger('error')
    expect(wrapper.find('[data-layer-name="helper-art"] img').exists()).toBe(false)
    expect(wrapper.find('[data-layer-name="helper-art"]').text()).toContain('helper-art')

    // Connected agent-2 without a painted figure gets a gray figure box with its name.
    const grayFig = wrapper.find('[data-testid="scene-figure-agent-2"]')
    expect(grayFig.exists()).toBe(true)
    expect(grayFig.classes()).toContain('gray')
    expect(grayFig.text()).toContain('Scout')

    // Label containing HTML renders strictly as text, never an injected <img>.
    const winPlace = wrapper.find('[data-testid="scene-place-window"]')
    expect(winPlace.find('img').exists()).toBe(false)
    expect(winPlace.text()).toContain('<img src=x onerror=alert(1)>')

    // Dark table shows "Not in use yet".
    expect(wrapper.find('[data-testid="scene-place-table-pictures"]').text()).toContain('Not in use yet')

    // Owner sees Edit scene button.
    expect(wrapper.find('[data-testid="scene-edit-btn"]').exists()).toBe(true)
  })

  it('hides disconnected agents, hides Edit scene for members, handles chairs, and keeps STOP visible', async () => {
    state.me = { id: 'u-bob', displayName: 'Bob' }
    const sitSpy = vi.spyOn(actions, 'sitInChair').mockResolvedValue({ chairs: [], here: [] })
    const standSpy = vi.spyOn(actions, 'standUpFromChair').mockResolvedValue({ chairs: [], here: [] })
    const workSpy = vi.spyOn(actions, 'updateRoomWork').mockResolvedValue(makeRoom({ workingPaused: true }))

    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: false,
      scene: makeScene(),
      layerStatuses: [
        { name: 'room-base', missing: true },
        { name: 'helper-art', file: 'file-2', url: '/api/files/file-2', missing: false },
      ],
      chairs: [
        { chair: 'chair-2', userId: 'u-alice', name: 'Alice', state: 'reconnecting', satAt: '2026-12-28T00:00:00Z' },
      ],
      here: [
        { id: 'u-bob', name: 'Bob', kind: 'human' },
        { id: 'u-alice', name: 'Alice', kind: 'human', chair: 'chair-2', state: 'reconnecting' },
      ],
    }

    const wrapper = mount(SceneRoomView, {
      props: {
        room: makeRoom({
          workingPaused: true,
          stops: [{ userId: 'u-alice', name: 'Alice', stoppedAt: '2026-12-28T00:00:00Z' }],
        }),
      },
    })

    // Disconnected agent-1 must NOT appear in picture, nor its dedicated figure layer.
    expect(wrapper.find('[data-testid="scene-figure-agent-1"]').exists()).toBe(false)
    expect(wrapper.find('[data-layer-name="helper-art"]').exists()).toBe(false)

    // Member cannot edit scene.
    expect(wrapper.find('[data-testid="scene-edit-btn"]').exists()).toBe(false)

    // Standing stop is visible inside the picture, and STOP button is always in sight.
    expect(wrapper.find('[data-testid="scene-picture-stop"]').text()).toContain('Agents stopped by Alice')
    const stopBtn = wrapper.find('[data-testid="scene-stop-btn"]')
    expect(stopBtn.text()).toBe('Stop too')
    await stopBtn.trigger('click')
    expect(workSpy).toHaveBeenCalledWith('room-1', { workingPaused: true })

    // Chair 2 shows Alice reconnecting (faint); tapping it warns instead of calling sitInChair.
    const chair2 = wrapper.find('[data-testid="scene-place-chair-2"]')
    expect(chair2.classes()).toContain('reconnecting')
    await chair2.trigger('click')
    expect(sitSpy).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('Chair 2 is already taken by Alice')

    // Tapping empty Chair 1 calls sitInChair.
    await wrapper.find('[data-testid="scene-list-chair-1"]').trigger('click')
    expect(sitSpy).toHaveBeenCalledWith('room-1', 'chair-1')

    // When Bob is sitting in chair-1, tapping Stand up calls standUpFromChair.
    state.roomScenes['room-1'].chairs.push({
      chair: 'chair-1', userId: 'u-bob', name: 'Bob', state: 'sitting', satAt: '2026-12-28T00:01:00Z',
    })
    await wrapper.vm.$nextTick()
    await wrapper.find('[data-testid="scene-list-stand"]').trigger('click')
    expect(standSpy).toHaveBeenCalledWith('room-1')
  })

  it('opens essentials list first on phone width (<=820px) and toggles room picture on demand', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query.includes('max-width: 820px'),
      media: query,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: false,
      scene: makeScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom({ workingPaused: true, stops: [{ userId: 'u-alice', name: 'Alice', stoppedAt: '2026-12-28T00:00:00Z' }] }) } })
    await wrapper.vm.$nextTick()

    // Essentials list is shown first, room picture hidden, STOP always in sight.
    expect(wrapper.find('[data-testid="scene-list"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="scene-viewport"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="scene-stop-btn"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="scene-list-stop"]').text()).toContain('Agents stopped by Alice')

    // Tapping "Show room" reveals the picture; "Back to list" returns to essentials list.
    const toggleBtn = wrapper.find('[data-testid="scene-phone-toggle"]')
    expect(toggleBtn.text()).toBe('Show room')
    await toggleBtn.trigger('click')
    expect(wrapper.find('[data-testid="scene-viewport"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="scene-list"]').exists()).toBe(false)
    expect(toggleBtn.text()).toBe('Back to list')
    await toggleBtn.trigger('click')
    expect(wrapper.find('[data-testid="scene-viewport"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="scene-list"]').exists()).toBe(true)
  })

  it('hides paused agents and all agents in people-only rooms', () => {
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      media: '',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: false,
      scene: makeScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [
        { id: 'u-alice', name: 'Alice', kind: 'human' },
        { id: 'agent-1', name: 'Helper', kind: 'persona', paused: true },
        { id: 'agent-2', name: 'Scout', kind: 'persona', paused: false },
      ],
    }

    const wNormal = mount(SceneRoomView, { props: { room: makeRoom({ peopleOnly: false }) } })
    expect(wNormal.find('[data-testid="scene-figure-agent-1"]').exists()).toBe(false)
    expect(wNormal.find('[data-testid="scene-figure-agent-2"]').exists()).toBe(true)

    const wPeople = mount(SceneRoomView, { props: { room: makeRoom({ peopleOnly: true }) } })
    expect(wPeople.find('[data-testid="scene-figure-agent-1"]').exists()).toBe(false)
    expect(wPeople.find('[data-testid="scene-figure-agent-2"]').exists()).toBe(false)
    expect(wPeople.text()).toContain('People-only')
  })

  it('Stop button only ever stops; Resume lives in a separate place and double-tapping Stop never resumes', async () => {
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      media: '',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    const workSpy = vi.spyOn(actions, 'updateRoomWork').mockResolvedValue(makeRoom({ workingPaused: true }))
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: true,
      scene: makeScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom({ workingPaused: false, stops: [] }) } })
    const stopBtn = wrapper.find('[data-testid="scene-stop-btn"]')
    expect(stopBtn.text()).toBe('Stop agents')
    expect(wrapper.find('[data-testid="scene-resume-btn"]').exists()).toBe(false)

    // First tap stops agents
    await stopBtn.trigger('click')
    expect(workSpy).toHaveBeenCalledTimes(1)
    expect(workSpy).toHaveBeenLastCalledWith('room-1', { workingPaused: true })

    // Once stopped by Alice, Stop button stays stopped and disabled; clicking it again NEVER sends workingPaused: false
    await wrapper.setProps({
      room: makeRoom({
        workingPaused: true,
        stops: [{ userId: 'u-alice', name: 'Alice', stoppedAt: '2026-12-28T00:00:00Z' }],
      }),
    })
    expect(stopBtn.text()).toBe('Stopped')
    expect((stopBtn.element as HTMLButtonElement).disabled).toBe(true)
    await stopBtn.trigger('click')
    await stopBtn.trigger('click')
    expect(workSpy).toHaveBeenCalledTimes(1)

    // Separate Resume button inside the STOP banner resumes agents
    const resumeBtn = wrapper.find('[data-testid="scene-resume-btn"]')
    expect(resumeBtn.exists()).toBe(true)
    expect(resumeBtn.text()).toBe('Resume agents')
    await resumeBtn.trigger('click')
    expect(workSpy).toHaveBeenCalledTimes(2)
    expect(workSpy).toHaveBeenLastCalledWith('room-1', { workingPaused: false })
  })

  it('uses a single-row phone bar, floating zoom pill in room view, and Edit scene at the bottom of the phone list', async () => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query.includes('max-width: 820px'),
      media: query,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: true,
      scene: makeScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await wrapper.vm.$nextTick()

    // Single phone bar holds only 3 buttons (Show room, Stop agents, Chat) and no duplicate #room title
    const header = wrapper.find('.cm-scene-bar')
    expect(header.classes()).toContain('is-phone')
    expect(header.find('.cm-scene-title').exists()).toBe(false)
    expect(header.findAll('button').map((b) => b.text())).toEqual(['Show room', 'Stop agents', 'Chat'])

    // Edit scene sits quietly inside the list on phone, not in the top header
    expect(header.find('[data-testid="scene-edit-btn"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="scene-list"] [data-testid="scene-edit-btn"]').exists()).toBe(true)

    // Switching to room view shows the floating zoom pill inside the viewport
    await wrapper.find('[data-testid="scene-phone-toggle"]').trigger('click')
    expect(wrapper.find('[data-testid="scene-viewport"] [data-testid="scene-zoom-pill"]').exists()).toBe(true)
    expect(header.findAll('button').map((b) => b.text())).toEqual(['Back to list', 'Stop agents', 'Chat'])
  })

  it('shows exact failed Stop message and clears failure lines on next success or reconnect', async () => {
    vi.stubGlobal('matchMedia', () => ({
      matches: true,
      media: '(max-width: 820px)',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    state.connected = true
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: true,
      scene: makeScene(),
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }
    const workSpy = vi.spyOn(actions, 'updateRoomWork')
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(makeRoom({
        workingPaused: true,
        stops: [{ userId: 'u-alice', name: 'Alice', stoppedAt: '2026-12-29T14:00:00Z' }],
      }))
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
    const sitSpy = vi.spyOn(actions, 'sitInChair')
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom({ workingPaused: false, stops: [] }) } })
    await wrapper.vm.$nextTick()

    // 1. Failed Stop says "The agents are NOT stopped. Try again." (not "Failed to fetch")
    await wrapper.find('[data-testid="scene-stop-btn"]').trigger('click')
    await Promise.resolve()
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.cm-scene-alerts').text()).toContain('The agents are NOT stopped. Try again.')
    expect(wrapper.find('.cm-scene-alerts').text()).not.toContain('Failed to fetch')

    // 2. Next successful Stop clears the failure line
    await wrapper.find('[data-testid="scene-stop-btn"]').trigger('click')
    await Promise.resolve()
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.cm-scene-alerts').exists()).toBe(false)

    // 3. Failed chair sit + failed Stop while offline both clear when the line comes back
    state.connected = false
    await wrapper.find('[data-testid="scene-list-chair-1"]').trigger('click')
    await wrapper.find('[data-testid="scene-stop-btn"]').trigger('click')
    await Promise.resolve()
    await wrapper.vm.$nextTick()
    expect(sitSpy).toHaveBeenCalledTimes(1)
    expect(workSpy).toHaveBeenCalledTimes(3)
    expect(wrapper.find('.cm-scene-alerts').text()).toContain('The agents are NOT stopped. Try again.')
    expect(wrapper.find('.cm-scene-alerts').text()).toContain('Failed to fetch')

    state.connected = true
    await wrapper.vm.$nextTick()
    expect(wrapper.find('.cm-scene-alerts').exists()).toBe(false)
  })

  it('tapping a window says "... focused." instead of a placeholder message', async () => {
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      media: '',
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    const scene = makeScene()
    const win = scene.places.find((p) => p.kind === 'window')!
    win.label = 'Front window'
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: false,
      scene,
      layerStatuses: [{ name: 'room-base', missing: true }],
      chairs: [],
      here: [{ id: 'u-alice', name: 'Alice', kind: 'human' }],
    }

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    await wrapper.vm.$nextTick()

    await wrapper.find('[data-testid="scene-place-window"]').trigger('click')
    await wrapper.vm.$nextTick()

    const status = wrapper.find('.cm-scene-status').text()
    expect(status).toContain('Front window focused.')
    expect(status).not.toContain('stars of finished tasks')
  })
})
