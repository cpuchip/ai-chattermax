import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import CallButton from './CallButton.vue'
import CallBar from './CallBar.vue'
import CallFaces from './CallFaces.vue'
import CallScreen from './CallScreen.vue'
import RoomView from '../RoomView.vue'
import { actions, state } from '../../store'
import { callState, hangUp } from '../../lib/callSession'

describe('Call UI components (4 movable parts + RoomView integration)', () => {
  const origWS = globalThis.WebSocket

  beforeEach(async () => {
    await hangUp()
    vi.restoreAllMocks()
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class {
      readyState = 1
      send() {}
      close() {}
    }
    state.callsEnabled = true
    state.voiceEnabled = true
    state.roomCalls = {}
    state.me = { id: 'u-alice', displayName: 'Alice' } as never
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u-alice' }] as never
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }] as never
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.messages = { r1: [] }
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' } as never
  })

  afterEach(async () => {
    await hangUp()
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = origWS
  })

  it('hides CallButton completely when callsEnabled is false, and shows active banner + full state when enabled', async () => {
    state.callsEnabled = false
    const wOff = mount(CallButton, { props: { roomId: 'r1', roomName: 'general', variant: 'header' } })
    expect(wOff.find('[data-testid="room-call-btn"]').exists()).toBe(false)
    wOff.unmount()

    state.callsEnabled = true
    state.roomCalls.r1 = {
      roomId: 'r1',
      active: true,
      participants: [{ userId: 'u-bob', displayName: 'Bob' }],
      maxParticipants: 4,
    }
    const wBanner = mount(CallButton, { props: { roomId: 'r1', roomName: 'general', variant: 'banner' } })
    expect(wBanner.text()).toContain('Bob is in a call.')
    expect(wBanner.find('[data-testid="call-banner-join"]').text()).toBe('Join')

    // Full call (4 participants) shows "The call is full (4)" instead of Join
    state.roomCalls.r1 = {
      roomId: 'r1',
      active: true,
      participants: [
        { userId: 'u-1', displayName: 'Alice' },
        { userId: 'u-2', displayName: 'Bob' },
        { userId: 'u-3', displayName: 'Cora' },
        { userId: 'u-4', displayName: 'Erin' },
      ],
      maxParticipants: 4,
    }
    await flushPromises()
    expect(wBanner.text()).toContain('The call is full (4)')
    expect(wBanner.find('[data-testid="call-banner-join"]').exists()).toBe(false)
    wBanner.unmount()
  })

  it('renders CallBar notices: privacy line, quiet warnings, sharing bar, 2h keep-going, Tap to hear, and hides Share when unsupported', async () => {
    callState.status = 'connected'
    callState.roomId = 'r1'
    callState.roomName = 'general'
    callState.canShareScreen = true
    callState.audioBlocked = true
    callState.warnEnding = true
    callState.sharing = false
    callState.quietSelfConfigured = true
    callState.quietSelfOk = true
    callState.quietWarnings = [{ userId: 'u-bob', displayName: 'Bob' }]
    callState.tiles = [
      { userId: 'u-alice', displayName: 'Alice', isLocal: true, micOn: false, camOn: false, speaking: false, videoTrack: null },
      { userId: 'u-bob', displayName: 'Bob', isLocal: false, micOn: true, camOn: false, speaking: true, videoTrack: null },
    ]

    const wBar = mount(CallBar)
    expect(wBar.text()).toContain('Nothing is recorded or written down.')
    expect(wBar.text()).toContain('Show a window or your screen')
    expect(wBar.text()).toContain('Tap to hear')
    expect(wBar.text()).toContain('Keep going')
    expect(wBar.text()).toContain('Listening device is quiet')
    expect(wBar.text()).toContain('Bob\u2019s listening device at home may be on')
    expect(wBar.find('[data-testid="call-hangup-btn"]').exists()).toBe(true)

    // Pre-share confirmation text
    callState.shareConfirmOpen = true
    await flushPromises()
    expect(wBar.text()).toContain('Everybody in the call sees what you pick, also messages that pop up there.')

    // Active sharing bar
    callState.shareConfirmOpen = false
    callState.sharing = true
    await flushPromises()
    expect(wBar.find('[data-testid="call-sharing-bar"]').text()).toContain('You\u2019re showing this.')
    expect(wBar.find('[data-testid="call-stop-share-btn"]').text()).toBe('Stop')

    // Android / unsupported display capture hides the share button
    callState.sharing = false
    callState.canShareScreen = false
    await flushPromises()
    expect(wBar.find('[data-testid="call-share-btn"]').exists()).toBe(false)
    wBar.unmount()
  })

  it('renders CallFaces and CallScreen independently, and disables RoomView Talk while in a call', async () => {
    const fakeTrack = {
      sid: 'scr-1',
      kind: 'video',
      attach: vi.fn((el?: HTMLMediaElement) => el ?? document.createElement('video')),
      detach: vi.fn(() => []),
    }
    callState.status = 'connected'
    callState.roomId = 'r1'
    callState.roomName = 'general'
    callState.tiles = [
      { userId: 'u-alice', displayName: 'Alice', isLocal: true, micOn: false, camOn: false, speaking: false, videoTrack: null },
      { userId: 'u-bob', displayName: 'Bob', isLocal: false, micOn: true, camOn: false, speaking: true, videoTrack: null },
    ]
    callState.activeScreen = {
      userId: 'u-bob',
      displayName: 'Bob',
      isLocal: false,
      track: fakeTrack,
    }

    const wFaces = mount(CallFaces)
    expect(wFaces.findAll('.cm-call-face').length).toBe(2)
    expect(wFaces.text()).toContain('Alice (you)')
    expect(wFaces.text()).toContain('Bob')
    wFaces.unmount()

    const wScreen = mount(CallScreen)
    expect(wScreen.find('[data-testid="call-screen"]').exists()).toBe(true)
    expect(wScreen.text()).toContain('Bob is showing')
    expect(fakeTrack.attach).toHaveBeenCalled()
    wScreen.unmount()

    // Local screen preview must NOT repeat "You're showing this. Stop" (#9) and MUST offer one-tap expand (#7)
    callState.activeScreen = {
      userId: 'u-alice',
      displayName: 'Alice',
      isLocal: true,
      track: fakeTrack,
    }
    const wLocalScreen = mount(CallScreen, { props: { expanded: false } })
    expect(wLocalScreen.text()).not.toContain("You're showing this")
    expect(wLocalScreen.text()).not.toContain('You\u2019re showing this')
    expect(wLocalScreen.find('[data-testid="call-screen-stop"]').exists()).toBe(false)
    const expBtn = wLocalScreen.find('[data-testid="call-screen-expand"]')
    expect(expBtn.exists()).toBe(true)
    await expBtn.trigger('click')
    expect(wLocalScreen.emitted('toggle-expand')?.length).toBe(1)
    wLocalScreen.unmount()

    // CallBar has mobile "More" toggle (#8), "Connecting again..." wording (#4),
    // and disables Mic/Cam/Share while status === 'connecting' (keeping Hang up enabled)
    callState.status = 'connecting'
    callState.reconnecting = false
    const wBarConn = mount(CallBar)
    expect((wBarConn.find('[data-testid="call-mic-btn"]').element as HTMLButtonElement).disabled).toBe(true)
    expect((wBarConn.find('[data-testid="call-cam-btn"]').element as HTMLButtonElement).disabled).toBe(true)
    expect((wBarConn.find('[data-testid="call-hangup-btn"]').element as HTMLButtonElement).disabled).toBe(false)
    wBarConn.unmount()

    // CallBar shows Asking... while pending and resets More drawer when call ends
    callState.status = 'connected'
    callState.reconnecting = true
    callState.micPending = true
    callState.camPending = true
    const wBarMore = mount(CallBar)
    expect(wBarMore.text()).toContain('Connecting again')
    expect(wBarMore.find('[data-testid="call-mic-btn"]').text()).toContain('Asking')
    expect(wBarMore.find('[data-testid="call-cam-btn"]').text()).toContain('Asking')
    callState.micPending = false
    callState.camPending = false
    expect(wBarMore.find('[data-testid="call-reconnecting-mobile"]').exists()).toBe(true)
    const moreBtn = wBarMore.find('[data-testid="call-more-btn"]')
    expect(moreBtn.exists()).toBe(true)
    expect(wBarMore.find('[data-testid="call-more-panel"]').exists()).toBe(false)
    await moreBtn.trigger('click')
    expect(wBarMore.find('[data-testid="call-more-panel"]').exists()).toBe(true)
    callState.status = 'idle'
    await flushPromises()
    callState.status = 'connected'
    await flushPromises()
    expect(wBarMore.find('[data-testid="call-more-panel"]').exists()).toBe(false)
    wBarMore.unmount()

    // RoomView Talk button is disabled and explains why while in a call
    const wRoom = mount(RoomView)
    await flushPromises()
    const talkBtn = wRoom.find('.cm-voice-btn')
    expect(talkBtn.exists()).toBe(true)
    expect((talkBtn.element as HTMLButtonElement).disabled).toBe(true)
    expect(talkBtn.text()).toContain('Talk off (in call)')
    wRoom.unmount()

    // openShip() and closeShip() must NOT wipe state.roomCalls
    state.shipEnabled = true
    state.roomCalls = {
      r1: {
        roomId: 'r1',
        active: true,
        participants: [{ userId: 'u-alice', displayName: 'Alice' }],
        maxParticipants: 4,
      },
    }
    actions.openShip()
    expect(state.roomCalls.r1?.active).toBe(true)
    actions.closeShip()
    expect(state.roomCalls.r1?.active).toBe(true)

    // While joining (status === 'quieting'): hidden until joinDialogVisible, then shows only "Joining #porch..." (no listening device mention)
    callState.status = 'quieting'
    callState.roomName = 'porch'
    ;(callState as unknown as { joinDialogVisible?: boolean }).joinDialogVisible = false
    const wJoinHidden = mount(CallBar)
    expect(wJoinHidden.find('[data-testid="call-quiet-dialog"]').exists()).toBe(false)
    wJoinHidden.unmount()

    ;(callState as unknown as { joinDialogVisible?: boolean }).joinDialogVisible = true
    const wJoinShown = mount(CallBar)
    const dlg = wJoinShown.find('[data-testid="call-quiet-dialog"]')
    expect(dlg.exists()).toBe(true)
    expect(dlg.text()).toContain('Joining #porch')
    expect(dlg.text()).toContain('Cancel')
    expect(dlg.text().toLowerCase()).not.toContain('listening device')
    wJoinShown.unmount()
  })
})
