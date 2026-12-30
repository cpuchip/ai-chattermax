import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import SceneRoomView from './SceneRoomView.vue'
import { state, actions } from '../store'
import { api, type CardView, type OpenBoard, type Room, type SceneDefinition, type TaskView } from '../api'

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
      { name: 'window-art', file: '', z: 2 },
    ],
    places: [
      { name: 'chair-1', kind: 'chair', x: 295, y: 555, w: 270, h: 290, z: 20, label: 'North Chair' },
      { name: 'chair-2', kind: 'chair', x: 640, y: 555, w: 270, h: 290, z: 20, label: 'South Chair' },
      { name: 'table-ideas', kind: 'table', x: 230, y: 200, w: 165, h: 245, z: 10, label: 'Ideas', open: true },
    ],
  }
}

function makeCard(overrides: Partial<CardView> = {}): CardView {
  return {
    id: 'card-1',
    serverId: 'sv-1',
    roomId: 'room-1',
    rev: 1,
    kind: 'decision',
    title: 'Approve hull layout?',
    text: 'Two options ready.',
    choices: ['Approve', 'Revise'],
    state: 'open',
    level: 'needs_answer',
    owner: 'Helper',
    waitingOnIds: ['u-alice'],
    waitingOn: [{ id: 'u-alice', name: 'Alice' }],
    answers: [],
    disclaimer: '',
    createdAt: '2026-12-30T00:00:00Z',
    updatedAt: '2026-12-30T00:00:00Z',
    ...overrides,
  }
}

function makeTask(overrides: Partial<TaskView> = {}): TaskView {
  return {
    id: 'task-1',
    serverId: 'sv-1',
    roomId: 'room-1',
    rev: 1,
    kind: 'task',
    title: 'Verify mast joint',
    state: 'in_progress',
    waitingFor: 'person_check',
    waitingSummary: 'Waiting for a person to check: Visual check',
    goalVersion: 1,
    handinVersion: 1,
    goal: {
      version: 1,
      outcome: 'Joint passes check',
      criteria: [{ id: 'c1', position: 0, name: 'Visual check', text: 'Inspect joint', personDecides: true, passed: false }],
      writtenBy: { kind: 'user', id: 'u-bob', name: 'Bob' },
      createdAt: '2026-12-30T00:00:00Z',
    },
    handin: {
      version: 1,
      goalVersion: 1,
      by: { kind: 'user', id: 'u-bob', name: 'Bob' },
      summary: 'Glued and clamped',
      answers: [{ criterionId: 'c1', criterionName: 'Visual check', answer: 'Done', evidence: 'Cured 24h' }],
      createdAt: '2026-12-30T00:01:00Z',
    },
    checks: [],
    back: [],
    builders: [{ kind: 'user', id: 'u-bob', name: 'Bob' }],
    use: 'active',
    createdBy: { kind: 'user', id: 'u-bob', name: 'Bob' },
    createdAt: '2026-12-30T00:00:00Z',
    updatedAt: '2026-12-30T00:00:00Z',
    ...overrides,
  }
}

function makeChairBoard(overrides: Partial<OpenBoard> = {}): OpenBoard {
  return {
    waitingCount: 2,
    waitsForYou: [
      {
        id: 'card-1',
        kind: 'card',
        group: 'waits_for_you',
        serverId: 'sv-1',
        serverName: 'Hall',
        roomId: 'room-1',
        roomName: 'Bridge',
        roomVisibility: 'public',
        roomKind: 'working',
        roomStopped: false,
        title: 'Approve hull layout?',
        needed: 'Waiting for your answer',
        state: 'open',
        waiterCount: 0,
        countsOnBadge: true,
        createdAt: '2026-12-30T00:00:00Z',
        updatedAt: '2026-12-30T00:00:00Z',
        card: makeCard(),
      },
      {
        id: 'task-1',
        kind: 'task',
        group: 'waits_for_you',
        serverId: 'sv-1',
        serverName: 'Hall',
        roomId: 'room-1',
        roomName: 'Bridge',
        roomVisibility: 'public',
        roomKind: 'working',
        roomStopped: false,
        title: 'Verify mast joint',
        needed: 'Waiting for a person to check: Visual check',
        state: 'in_progress',
        waitingFor: 'person_check',
        waiterCount: 0,
        countsOnBadge: true,
        createdAt: '2026-12-30T00:00:00Z',
        updatedAt: '2026-12-30T00:01:00Z',
      },
    ],
    stuck: [
      {
        id: 'task-stuck',
        kind: 'task',
        group: 'stuck',
        serverId: 'sv-1',
        serverName: 'Hall',
        roomId: 'room-1',
        roomName: 'Bridge',
        roomVisibility: 'public',
        roomKind: 'working',
        roomStopped: false,
        title: 'Paint deck',
        needed: 'Stuck: Waiting on varnish',
        stuckReason: 'Waiting on varnish',
        state: 'stuck',
        waiterCount: 0,
        countsOnBadge: false,
        createdAt: '2026-12-30T00:00:00Z',
        updatedAt: '2026-12-30T00:02:00Z',
      },
    ],
    working: [
      {
        id: 'task-work',
        kind: 'task',
        group: 'working',
        serverId: 'sv-1',
        serverName: 'Hall',
        roomId: 'room-1',
        roomName: 'Bridge',
        roomVisibility: 'public',
        roomKind: 'working',
        roomStopped: false,
        title: 'Cut ribs',
        needed: 'Being worked on by Bob',
        promisedByName: 'Bob',
        state: 'in_progress',
        waiterCount: 0,
        countsOnBadge: false,
        createdAt: '2026-12-30T00:00:00Z',
        updatedAt: '2026-12-30T00:03:00Z',
      },
    ],
    finishedWeek: [],
    generatedAt: '2026-12-30T00:05:00Z',
    ...overrides,
  }
}

describe('SceneRoomView Slice 3 (chair waits, situation, phone order, single stand-up, layers in editor, bottom chat line)', () => {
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
    state.currentRoomId = 'room-1'
    state.currentDMId = ''
    state.connected = true
    state.sendError = ''
    state.drafts = {}
    state.registry = []
    state.sceneChairNotice = {}
    state.messages = {
      'room-1': [
        {
          id: 'm1',
          roomId: 'room-1',
          senderId: 'u-bob',
          sender: 'Bob',
          senderKind: 'human',
          body: 'First note',
          ts: '2026-12-30T00:01:00Z',
        },
        {
          id: 'm2',
          roomId: 'room-1',
          senderId: 'u-bob',
          sender: 'Bob',
          senderKind: 'human',
          body: 'Latest message in the bridge channel',
          ts: '2026-12-30T00:04:00Z',
        },
      ],
    }
    state.tasks = { 'room-1': [makeTask()] }
    state.roomScenes['room-1'] = {
      exists: true,
      canEdit: true,
      scene: makeScene(),
      layerStatuses: [
        { name: 'room-base', file: 'file-1', url: '/api/files/file-1', missing: false },
        { name: 'window-art', missing: true, missingReason: 'no picture set' },
      ],
      chairs: [
        { chair: 'chair-1', userId: 'u-alice', name: 'Alice', state: 'sitting', satAt: '2026-12-30T00:00:00Z' },
      ],
      here: [
        { id: 'u-alice', name: 'Alice', kind: 'human', chair: 'chair-1', state: 'sitting' },
        { id: 'u-bob', name: 'Bob', kind: 'human' },
      ],
    }
    ;(state as unknown as { sceneChairBoards: Record<string, OpenBoard> }).sceneChairBoards = {
      'room-1': makeChairBoard(),
    }
    vi.spyOn(actions, 'loadRoomScene').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadRoomSceneChair').mockResolvedValue(undefined)
    vi.spyOn(actions, 'loadMeOpen').mockResolvedValue(undefined)
  })

  it('shows What waits for you above chairs and people, shows Stuck and Being worked on, answers cards inline, and opens tasks inline', async () => {
    vi.stubGlobal('matchMedia', (q: string) => ({
      matches: q.includes('max-width: 820px'),
      media: q,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
    const answerSpy = vi.spyOn(actions, 'answerCard').mockResolvedValue(makeCard({ state: 'answered' }))
    vi.spyOn(api, 'getTask').mockResolvedValue(makeTask())

    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    const list = wrapper.find('[data-testid="scene-list"]')
    const sections = list.findAll('section.cm-scene-section')
    const headings = sections.map((s) => s.find('h3').text())

    // Phone order: What waits for you stands ABOVE Who is here and Chairs.
    const waitsIdx = headings.findIndex((h) => h.includes('What waits for you'))
    const sitIdx = headings.findIndex((h) => h.includes('Situation'))
    const hereIdx = headings.findIndex((h) => h.includes('Who is here'))
    const chairsIdx = headings.findIndex((h) => h.includes('Chairs'))
    expect(waitsIdx).toBe(0)
    expect(sitIdx).toBeGreaterThan(waitsIdx)
    expect(hereIdx).toBeGreaterThan(waitsIdx)
    expect(chairsIdx).toBeGreaterThan(waitsIdx)

    // Situation shows stuck + working immediately without a tap.
    const sitText = sections[sitIdx].text()
    expect(sitText).toContain('Paint deck')
    expect(sitText).toContain('Waiting on varnish')
    expect(sitText).toContain('Cut ribs')
    expect(sitText).toContain('Being worked on by Bob')

    // One-tap answer on the waiting QuestionCard right in the room.
    const approveBtn = wrapper.findAll('button').find((b) => b.text().trim() === 'Approve')
    expect(approveBtn).toBeTruthy()
    await approveBtn!.trigger('click')
    expect(answerSpy).toHaveBeenCalledWith('card-1', 1, 'Approve', '', '')

    // One-tap open inline TaskCard for the task waiting on check (shows Pass / Hand back actions right away).
    const openTaskBtn = wrapper.find('[data-testid="scene-wait-task-task-1"]')
    expect(openTaskBtn.exists()).toBe(true)
    await openTaskBtn.trigger('click')
    await nextTick()
    const inlineTaskText = wrapper.find('.cm-scene-inline-task').text()
    expect(inlineTaskText).toContain('Pass')
    expect(inlineTaskText).toContain('Hand back')
  })

  it('shows Stand up only once when seated, and moves Layers out of the main list into Edit scene modal only', async () => {
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })

    // Only ONE "Stand up" button exists in the Chairs section (never two stacked).
    const chairSec = wrapper.find('[data-testid="scene-sec-chairs"]')
    const standButtons = chairSec.findAll('button').filter((b) => b.text().toLowerCase().includes('stand up'))
    expect(standButtons.length).toBe(1)
    expect(standButtons[0].attributes('data-testid')).toBe('scene-list-stand')

    // Layers section is NOT in the main list.
    expect(wrapper.find('#scene-sec-layers').exists()).toBe(false)
    expect(wrapper.find('[data-testid="scene-list"]').text()).not.toContain('window-art')

    // Opening Edit scene reveals Layers inside the modal for owners only.
    await wrapper.find('[data-testid="scene-edit-btn"]').trigger('click')
    const editorLayers = wrapper.find('[data-testid="scene-editor-layers"]')
    expect(editorLayers.exists()).toBe(true)
    expect(editorLayers.text()).toContain('room-base')
    expect(editorLayers.text()).toContain('window-art')
    expect(editorLayers.text()).toContain('no picture set')
  })

  it('shows the channel last message at the bottom and lets you write and send without leaving the room', async () => {
    const sendSpy = vi.spyOn(actions, 'send').mockImplementation(() => {})
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })

    const lastMsg = wrapper.find('[data-testid="scene-last-msg"]')
    expect(lastMsg.exists()).toBe(true)
    expect(lastMsg.text()).toContain('Bob')
    expect(lastMsg.text()).toContain('Latest message in the bridge channel')

    const input = wrapper.find('[data-testid="scene-chat-input"]')
    await input.setValue('Ready to cast off')
    await wrapper.find('[data-testid="scene-chat-form"]').trigger('submit')
    expect(sendSpy).toHaveBeenCalledWith('Ready to cast off')
    expect((input.element as HTMLInputElement).value).toBe('')

    // Clicking the last message opens full Chat view.
    await lastMsg.trigger('click')
    expect(wrapper.emitted('switch-chat')).toBeTruthy()
  })

  it('keeps What waits for you reachable even with zero chairs, and shows private wait badge only on own chair', async () => {
    state.roomScenes['room-1'].chairs = [
      { chair: 'chair-1', userId: 'u-alice', name: 'Alice', state: 'sitting', satAt: '2026-12-30T00:00:00Z' },
      { chair: 'chair-2', userId: 'u-bob', name: 'Bob', state: 'sitting', satAt: '2026-12-30T00:00:00Z' },
    ]
    const wrapper = mount(SceneRoomView, { props: { room: makeRoom() } })
    expect(wrapper.find('[data-testid="scene-place-chair-1"]').text()).toContain('2 waiting')
    expect(wrapper.find('[data-testid="scene-place-chair-2"]').text()).not.toContain('waiting')

    // Now remove all chairs from the scene: What waits for you stays reachable.
    state.roomScenes['room-1'].scene!.places = [
      { name: 'table-ideas', kind: 'table', x: 230, y: 200, w: 165, h: 245, z: 10, label: 'Ideas', open: true },
    ]
    state.roomScenes['room-1'].chairs = []
    await nextTick()
    expect(wrapper.find('[data-testid="scene-sec-waits"]').text()).toContain('Approve hull layout?')
  })
})
