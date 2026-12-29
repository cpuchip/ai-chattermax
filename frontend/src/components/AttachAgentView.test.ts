import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import AttachAgentView from './AttachAgentView.vue'
import { api } from '../api'
import { state } from '../store'
import { ATTACH_CLIENT_REF, captureAttachHashFromLocation, PENDING_ATTACH_CODE_KEY } from '../lib/attach'

describe('AttachAgentView', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    sessionStorage.clear()
    localStorage.clear()
    Object.defineProperty(window, 'innerWidth', { configurable: true, writable: true, value: 1200 })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('captures and strips #shortCode from /attach URL into sessionStorage', () => {
    const replaceSpy = vi.spyOn(history, 'replaceState').mockImplementation(() => {})
    Object.defineProperty(window, 'location', {
      configurable: true,
      value: { pathname: '/attach', hash: '#K7M2-P9QX', origin: 'https://chat.cpuchip.net', host: 'chat.cpuchip.net' },
    })
    const code = captureAttachHashFromLocation()
    expect(code).toBe('K7M2-P9QX')
    expect(sessionStorage.getItem(PENDING_ATTACH_CODE_KEY)).toBe('K7M2-P9QX')
    expect(replaceSpy).toHaveBeenCalledWith({}, '', '/attach')
  })

  it('hands out README one-command line with Windows/Mac/Linux toggle and --run --url, and folds card 1 on phone', async () => {
    const w = mount(AttachAgentView)
    await flushPromises()
    const cmdText = () => w.find('.cm-attach-cmd').text()
    expect(cmdText()).not.toContain('node clients/attach/attach.mjs')
    expect(cmdText()).toContain('bootstrap.mjs')
    expect(cmdText()).toContain('--run')
    expect(cmdText()).toContain('--url')

    await w.find('button[data-os="mac"]').trigger('click')
    expect(w.text()).toContain('Press Cmd and Space, type Terminal, press Enter.')
    expect(cmdText()).toContain('curl -fsSL')
    expect(cmdText()).toContain("trap 'rm -rf \"$d\"' EXIT INT TERM")
    expect(cmdText()).toContain('--run --url')

    await w.find('button[data-os="linux"]').trigger('click')
    expect(w.text()).toContain('Open a terminal.')
    expect(cmdText()).toContain('curl -fsSL')
    expect(cmdText()).toContain("trap 'rm -rf \"$d\"' EXIT INT TERM")

    await w.find('button[data-os="windows"]').trigger('click')
    expect(w.text()).toContain('Press the Windows key, type PowerShell, press Enter.')
    expect(w.text()).toContain('It will ask you to type y twice before showing your code.')
    expect(cmdText()).toContain('irm "https://raw.githubusercontent.com/cpuchip/ai-chattermax/')
    expect(cmdText()).toContain('finally { rm -EA 0 $f }')
    expect(cmdText()).toContain('--run --url')
    expect(cmdText()).not.toContain('--hear inbox')

    // Way 1 (channel) is FIRST and default; macOS untested note is shown.
    expect(w.text()).toContain('macOS is not tried by us')
    const hearBtns = w.findAll('button[data-hear]')
    expect(hearBtns.map((b) => b.attributes('data-hear'))).toEqual(['channel', 'inbox'])
    expect(hearBtns[0].attributes('aria-pressed')).toBe('true')

    // Choosing Way 2 (message inbox) adds --hear inbox and displays the honest disclosure.
    await w.find('button[data-hear="inbox"]').trigger('click')
    expect(cmdText()).toContain('--hear inbox')
    expect(w.text()).toContain(
      "Way 2 shows no warning. In return, Claude calls every chat message a message from another Claude session, because it doesn't know our chat. And it's newer: a Claude Code update can break it, then the start check tells you.",
    )
    expect(w.text()).not.toContain('both that window and the chat')
    await w.find('button[data-os="linux"]').trigger('click')
    expect(cmdText()).toContain('--hear inbox')
    w.unmount()

    // Phone (<760px): shows computer-first guidance and folds card 1 by default.
    Object.defineProperty(window, 'innerWidth', { configurable: true, writable: true, value: 390 })
    const wp = mount(AttachAgentView)
    await flushPromises()
    expect(wp.find('.cm-attach-phone-note').text()).toContain('This starts on your computer.')
    expect(wp.find('.cm-attach-cmdfold').attributes('open')).toBeUndefined()
    wp.unmount()
  })

  it('looks up code, suggests Agy for agy requests, shows plain-word connection, waiting 3 steps + open-code link, and connected @Name hint', async () => {
    vi.spyOn(api, 'attachLookup').mockResolvedValue({
      requestId: 'req-1',
      agentKind: 'agy',
      deviceName: 'Cora-Laptop',
      ageSeconds: 12,
      connectionMatch: 'same',
      connectionText: 'Same internet connection as this device',
      choices: [17, 42, 88],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
      servers: [{ id: 'sv-1', slug: 'ship', name: 'Bridge Server', ownerUserId: 'u-1' }],
      roomsByServer: {
        'sv-1': [
          { id: 'r-1', serverId: 'sv-1', slug: 'general', name: 'general', visibility: 'public', topic: '' },
          { id: 'r-2', serverId: 'sv-1', slug: 'bridge', name: 'bridge', visibility: 'private', topic: '' },
        ],
      },
    })
    const approveSpy = vi.spyOn(api, 'attachApprove').mockResolvedValue({
      requestId: 'req-1',
      status: 'approved',
      personaName: 'Navigator',
      personaSlug: 'navigator',
      roomIds: ['r-1'],
      approvedAt: new Date().toISOString(),
    })
    const statusSpy = vi.spyOn(api, 'attachStatus')
      .mockResolvedValueOnce({
        requestId: 'req-1',
        state: 'waiting',
        personaName: 'Navigator',
        personaSlug: 'navigator',
        roomIds: ['r-1'],
        expiresAt: new Date(Date.now() + 600_000).toISOString(),
      })
      .mockResolvedValueOnce({
        requestId: 'req-1',
        state: 'connected',
        personaName: 'Navigator',
        personaSlug: 'navigator',
        roomIds: ['r-1'],
        connectedSince: '2026-12-28T08:15:00Z',
        channels: ['r-1'],
        expiresAt: new Date(Date.now() + 600_000).toISOString(),
      })

    const w = mount(AttachAgentView, {
      props: { initialCode: 'K7M2-P9QX', pollIntervalMs: 1000, slowHintMs: 120_000 },
    })
    await flushPromises()

    expect(w.text()).toContain('Never tap a number somebody sent you')
    expect(w.text()).toContain('What this computer calls itself')
    expect(w.text()).toContain('Cora-Laptop')
    expect(w.text()).toContain('Same internet connection as this device')
    expect((w.find('#cm-attach-name').element as HTMLInputElement).value).toBe('')
    expect(w.find('#cm-attach-name').attributes('placeholder')).toBe('e.g. Pip')

    // Zero rooms pre-checked (even with only 1 room) and number buttons disabled until a room is tapped
    const roomCheckboxes = w.findAll('input[type="checkbox"]')
    expect(roomCheckboxes.length).toBeGreaterThanOrEqual(1)
    expect(roomCheckboxes.every((cb) => !(cb.element as HTMLInputElement).checked)).toBe(true)
    expect(w.text()).toContain('Pick at least one channel above before tapping a number.')
    const numBtns = w.findAll('.cm-attach-numbtn')
    expect(numBtns.map((b) => b.text().trim())).toEqual(['17', '42', '88'])
    expect((numBtns[0].element as HTMLButtonElement).disabled).toBe(true)

    await w.find('#cm-attach-name').setValue('Navigator')
    await roomCheckboxes[0].setValue(true)
    expect((numBtns[1].element as HTMLButtonElement).disabled).toBe(false)
    expect(w.text()).toContain('Navigator will read and answer only in: #general')
    await numBtns[1].trigger('click')
    await flushPromises()

    expect(approveSpy).toHaveBeenCalledWith({
      requestId: 'req-1',
      serverId: 'sv-1',
      personaName: 'Navigator',
      roomIds: ['r-1'],
      tappedNumber: 42,
      noneOfThese: false,
    })
    expect(w.text()).toContain('Now back to your computer')
    expect(w.text()).toContain('press the down arrow once, then Enter')
    expect(w.text()).toContain('Take that seriously: it means a program that isn’t on Claude’s own list of approved channels.')
    expect(w.text()).not.toContain('Way 2')
    expect(w.text()).toContain('To connect without this warning, go back and choose Message inbox before copying the command.')
    const openLink = w.find('a[href*="/clients/claude-channel"]')
    expect(openLink.exists()).toBe(true)
    expect(openLink.attributes('href')).toContain(ATTACH_CLIENT_REF)

    await vi.advanceTimersByTimeAsync(1100)
    await flushPromises()

    expect(statusSpy).toHaveBeenCalledTimes(2)
    expect(w.text()).toContain('Connected: Navigator, here since')
    expect(w.text()).toContain('Write @Navigator hello in #general.')
    w.unmount()
  })

  it('shows 2-minute plain help sentence when still waiting without connection', async () => {
    vi.spyOn(api, 'attachLookup').mockResolvedValue({
      requestId: 'req-slow',
      agentKind: 'claude',
      deviceName: 'SlowHost',
      ageSeconds: 5,
      choices: [11, 22, 33],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
      servers: [{ id: 'sv-1', slug: 'ship', name: 'Ship', ownerUserId: 'u-1' }],
      roomsByServer: {
        'sv-1': [{ id: 'r-1', serverId: 'sv-1', slug: 'general', name: 'general', visibility: 'public', topic: '' }],
      },
    })
    vi.spyOn(api, 'attachApprove').mockResolvedValue({
      requestId: 'req-slow',
      status: 'approved',
      personaName: 'Claude',
      personaSlug: 'claude',
      roomIds: ['r-1'],
      approvedAt: new Date().toISOString(),
    })
    vi.spyOn(api, 'attachStatus').mockResolvedValue({
      requestId: 'req-slow',
      state: 'waiting',
      personaName: 'Claude',
      personaSlug: 'claude',
      roomIds: ['r-1'],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
    })

    const w = mount(AttachAgentView, {
      props: { initialCode: 'ABCD-EFGH', pollIntervalMs: 60_000, slowHintMs: 120_000 },
    })
    await flushPromises()
    // When connectionText is absent (empty TRUSTED_PROXY_CIDRS), no Connection row is rendered.
    expect(w.text()).not.toContain('Connection')
    await w.find('#cm-attach-name').setValue('Claude')
    await w.find('input[type="checkbox"]').setValue(true)
    await w.findAll('.cm-attach-numbtn')[0].trigger('click')
    await flushPromises()

    expect(w.text()).not.toContain('Nothing yet.')
    await vi.advanceTimersByTimeAsync(120_000)
    await flushPromises()
    expect(w.text()).toContain('Nothing yet. Look at the window on your computer: is a question waiting there?')
    w.unmount()
  })

  it('shows distinct plain messages for wrong number vs None of these', async () => {
    vi.spyOn(api, 'attachLookup').mockResolvedValue({
      requestId: 'req-no',
      agentKind: 'claude',
      deviceName: 'Stranger',
      ageSeconds: 3,
      choices: [15, 25, 35],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
      servers: [{ id: 'sv-1', slug: 'ship', name: 'Ship', ownerUserId: 'u-1' }],
      roomsByServer: {
        'sv-1': [{ id: 'r-1', serverId: 'sv-1', slug: 'general', name: 'general', visibility: 'public', topic: '' }],
      },
    })

    // 1. Wrong number tap
    const wrongErr = Object.assign(
      new Error("That's not the number on your computer. To be safe we stopped this request, and nothing was created."),
      { status: 400 },
    )
    vi.spyOn(api, 'attachApprove').mockRejectedValueOnce(wrongErr)
    const wWrong = mount(AttachAgentView, { props: { initialCode: 'WXYZ-2345' } })
    await flushPromises()
    await wWrong.find('#cm-attach-name').setValue('Pip')
    await wWrong.find('input[type="checkbox"]').setValue(true)
    await wWrong.findAll('.cm-attach-numbtn')[0].trigger('click')
    await flushPromises()
    expect(wWrong.text()).toContain("That's not the number on your computer. To be safe we stopped this request, and nothing was created.")
    wWrong.unmount()

    // 2. None of these tap
    const noneErr = Object.assign(new Error('Stopped. Nothing was created.'), { status: 400 })
    const approveSpy = vi.spyOn(api, 'attachApprove').mockRejectedValueOnce(noneErr)
    const wNone = mount(AttachAgentView, { props: { initialCode: 'WXYZ-2345' } })
    await flushPromises()
    await wNone.find('.cm-attach-nonebtn').trigger('click')
    await flushPromises()
    expect(approveSpy).toHaveBeenCalledWith(expect.objectContaining({ noneOfThese: true }))
    expect(wNone.text()).toContain("Stopped. Nothing was created. If you didn't start this yourself, you don't need to do anything.")
    expect(sessionStorage.getItem(PENDING_ATTACH_CODE_KEY)).toBeNull()
    wNone.unmount()
  })

  it('keeps the pending attach code across a page reload while verifying and clears it after approval', async () => {
    sessionStorage.setItem(PENDING_ATTACH_CODE_KEY, 'K7M2-P9QX')
    const lookupSpy = vi.spyOn(api, 'attachLookup').mockResolvedValue({
      requestId: 'req-reload',
      agentKind: 'claude',
      deviceName: 'Cora-Laptop',
      ageSeconds: 9,
      connectionMatch: 'same',
      choices: [14, 52, 77],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
      servers: [{ id: 'sv-1', slug: 'ship', name: 'Bridge Server', ownerUserId: 'u-1' }],
      roomsByServer: {
        'sv-1': [{ id: 'r-1', serverId: 'sv-1', slug: 'general', name: 'general', visibility: 'public', topic: '' }],
      },
    })
    vi.spyOn(api, 'attachApprove').mockResolvedValue({
      requestId: 'req-reload',
      status: 'approved',
      personaName: 'Claude',
      personaSlug: 'claude',
      roomIds: ['r-1'],
      approvedAt: new Date().toISOString(),
    })
    vi.spyOn(api, 'attachStatus').mockResolvedValue({
      requestId: 'req-reload',
      state: 'waiting',
      personaName: 'Claude',
      personaSlug: 'claude',
      roomIds: ['r-1'],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
    })

    const w1 = mount(AttachAgentView)
    await flushPromises()
    expect(w1.text()).toContain('Cora-Laptop')
    // Code remains in sessionStorage while still on the verify screen.
    expect(sessionStorage.getItem(PENDING_ATTACH_CODE_KEY)).toBe('K7M2-P9QX')
    w1.unmount()

    // Simulate page reload on /attach (hash already stripped).
    const w2 = mount(AttachAgentView)
    await flushPromises()
    expect(lookupSpy).toHaveBeenCalledTimes(2)
    expect(w2.text()).toContain('Cora-Laptop')

    // Approving clears the pending code.
    await w2.find('#cm-attach-name').setValue('Claude')
    await w2.find('input[type="checkbox"]').setValue(true)
    await w2.findAll('.cm-attach-numbtn')[0].trigger('click')
    await flushPromises()
    expect(sessionStorage.getItem(PENDING_ATTACH_CODE_KEY)).toBeNull()
    w2.unmount()
  })

  it('shows server name prominently and labels personal server as your own server', async () => {
    state.me = { id: 'u-maya', displayName: 'Maya' }
    vi.spyOn(api, 'attachLookup').mockResolvedValue({
      requestId: 'req-sv',
      agentKind: 'claude',
      deviceName: 'Maya-Laptop',
      ageSeconds: 4,
      choices: [10, 20, 30],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
      servers: [
        { id: 'sv-personal', slug: 'maya', name: "Maya's Server", ownerUserId: 'u-maya' },
        { id: 'sv-shared', slug: 'crew', name: 'Crew Studio', ownerUserId: 'u-host' },
      ],
      roomsByServer: {
        'sv-personal': [{ id: 'r-p', serverId: 'sv-personal', slug: 'general', name: 'general', visibility: 'public', topic: '' }],
        'sv-shared': [{ id: 'r-s', serverId: 'sv-shared', slug: 'workshop', name: 'workshop', visibility: 'public', topic: '' }],
      },
    })
    const w = mount(AttachAgentView, { props: { initialCode: 'M2M2-P9QX' } })
    await flushPromises()
    expect(w.find('.cm-attach-server-big').text()).toBe("Maya's Server")
    expect(w.text()).toContain('your own server')
    await w.find('#cm-attach-server').setValue('sv-shared')
    await flushPromises()
    expect(w.find('.cm-attach-server-big').text()).toBe('Crew Studio')
    expect(w.find('.cm-attach-server-tag').exists()).toBe(false)
    w.unmount()
  })

  it('folds per-room grant options by default on checked rooms, sends only non-default roomGrants, and resets on uncheck/server switch', async () => {
    vi.spyOn(api, 'attachLookup').mockResolvedValue({
      requestId: 'req-grants',
      agentKind: 'claude',
      deviceName: 'Deck-Laptop',
      ageSeconds: 6,
      choices: [12, 34, 56],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
      servers: [
        { id: 'sv-1', slug: 'ship', name: 'Ship', ownerUserId: 'u-1' },
        { id: 'sv-2', slug: 'dock', name: 'Dock', ownerUserId: 'u-1' },
      ],
      roomsByServer: {
        'sv-1': [
          { id: 'r-1', serverId: 'sv-1', slug: 'general', name: 'general', visibility: 'public', topic: '' },
          { id: 'r-2', serverId: 'sv-1', slug: 'people', name: 'people', visibility: 'public', topic: '', peopleOnly: true },
          { id: 'r-3', serverId: 'sv-1', slug: 'quiet', name: 'quiet', visibility: 'private', topic: '' },
        ],
        'sv-2': [
          { id: 'r-4', serverId: 'sv-2', slug: 'bay', name: 'bay', visibility: 'public', topic: '' },
        ],
      },
    })
    const approveSpy = vi.spyOn(api, 'attachApprove').mockResolvedValue({
      requestId: 'req-grants',
      status: 'approved',
      personaName: 'Pip',
      personaSlug: 'pip',
      roomIds: ['r-1', 'r-2'],
      approvedAt: new Date().toISOString(),
    })
    vi.spyOn(api, 'attachStatus').mockResolvedValue({
      requestId: 'req-grants',
      state: 'connected',
      personaName: 'Pip',
      personaSlug: 'pip',
      roomIds: ['r-1', 'r-2'],
      connectedSince: '2026-12-29T16:30:00Z',
      channels: ['r-1', 'r-2'],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
    })

    const w = mount(AttachAgentView, {
      props: { initialCode: 'GRNT-2345', pollIntervalMs: 1000 },
    })
    await flushPromises()

    // Unchecked rooms show no RoomGrantOptions; people-only room carries a quiet badge.
    expect(w.findAll('.cm-grant-opts').length).toBe(0)
    expect(w.text()).toContain('people only')

    await w.find('#cm-attach-name').setValue('Pip')
    const cbs = w.findAll('input[type="checkbox"]')
    await cbs[0].setValue(true) // #general
    await cbs[1].setValue(true) // #people
    await cbs[2].setValue(true) // #quiet

    // Folded by default with defaults summary.
    const folds = w.findAll('details.cm-grant-opts')
    expect(folds.length).toBe(3)
    expect(folds.every((d) => d.attributes('open') === undefined)).toBe(true)
    expect(folds[0].find('summary').text()).toBe('Read and write · Same as agent')

    // Narrow #people (react + passive) and #quiet (read only, same as agent).
    const rows = w.findAll('.cm-attach-room-row')
    const peopleSels = rows[1].findAll('select.cm-grant-sel')
    await peopleSels[0].setValue('react')
    await peopleSels[1].setValue('passive')
    expect(rows[1].find('summary').text()).toBe('Read and react · Passive')

    const quietSels = rows[2].findAll('select.cm-grant-sel')
    await quietSels[0].setValue('read')
    expect(w.text()).toContain('Pip will only be in: #general, #people (read and react, passive), #quiet (read only)')

    // Unchecking #quiet removes its options and resets them if re-checked.
    await cbs[2].setValue(false)
    expect(w.findAll('details.cm-grant-opts').length).toBe(2)
    await cbs[2].setValue(true)
    expect(w.findAll('.cm-attach-room-row')[2].find('summary').text()).toBe('Read and write · Same as agent')
    await cbs[2].setValue(false)

    // Switch server and back: selections and options clear cleanly.
    await w.find('#cm-attach-server').setValue('sv-2')
    await flushPromises()
    expect(w.findAll('details.cm-grant-opts').length).toBe(0)
    await w.find('#cm-attach-server').setValue('sv-1')
    await flushPromises()

    // Re-select #general (defaults) and #people (react + passive) and approve.
    const cbsAfter = w.findAll('input[type="checkbox"]')
    await cbsAfter[0].setValue(true)
    await cbsAfter[1].setValue(true)
    const peopleSelsAfter = w.findAll('.cm-attach-room-row')[1].findAll('select.cm-grant-sel')
    await peopleSelsAfter[0].setValue('react')
    await peopleSelsAfter[1].setValue('passive')

    await w.findAll('.cm-attach-numbtn')[1].trigger('click')
    await flushPromises()

    expect(approveSpy).toHaveBeenCalledWith({
      requestId: 'req-grants',
      serverId: 'sv-1',
      personaName: 'Pip',
      roomIds: ['r-1', 'r-2'],
      roomGrants: {
        'r-2': { writeMode: 'react', respondPolicy: 'passive' },
      },
      tappedNumber: 34,
      noneOfThese: false,
    })

    // Connected picks the writable non-passive room (#general) for the @Pip hint.
    expect(w.text()).toContain('Write @Pip hello in #general.')
    w.unmount()
  })

  it('omits empty respondPolicy when only writeMode is narrowed and adjusts connected hint when no room can answer', async () => {
    vi.spyOn(api, 'attachLookup').mockResolvedValue({
      requestId: 'req-ro',
      agentKind: 'claude',
      deviceName: 'Deck-Laptop',
      ageSeconds: 4,
      choices: [21, 43, 65],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
      servers: [{ id: 'sv-1', slug: 'ship', name: 'Ship', ownerUserId: 'u-1' }],
      roomsByServer: {
        'sv-1': [
          { id: 'r-ro', serverId: 'sv-1', slug: 'news', name: 'news', visibility: 'public', topic: '' },
        ],
      },
    })
    const approveSpy = vi.spyOn(api, 'attachApprove').mockResolvedValue({
      requestId: 'req-ro',
      status: 'approved',
      personaName: 'Reader',
      personaSlug: 'reader',
      roomIds: ['r-ro'],
      approvedAt: new Date().toISOString(),
    })
    vi.spyOn(api, 'attachStatus').mockResolvedValue({
      requestId: 'req-ro',
      state: 'connected',
      personaName: 'Reader',
      personaSlug: 'reader',
      roomIds: ['r-ro'],
      connectedSince: '2026-12-29T16:31:00Z',
      channels: ['r-ro'],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
    })

    const w = mount(AttachAgentView, { props: { initialCode: 'READ-2345' } })
    await flushPromises()
    await w.find('#cm-attach-name').setValue('Reader')
    await w.find('input[type="checkbox"]').setValue(true)
    await w.findAll('select.cm-grant-sel')[0].setValue('read')
    await w.findAll('.cm-attach-numbtn')[0].trigger('click')
    await flushPromises()

    expect(approveSpy).toHaveBeenCalledWith({
      requestId: 'req-ro',
      serverId: 'sv-1',
      personaName: 'Reader',
      roomIds: ['r-ro'],
      roomGrants: {
        'r-ro': { writeMode: 'read' },
      },
      tappedNumber: 21,
      noneOfThese: false,
    })
    expect(w.text()).toContain('Reader is here in #news.')
    expect(w.text()).not.toContain('Write @Reader hello')
    w.unmount()
  })

  it('marks people-only rooms honestly in roomSummaryText even at default grant options', async () => {
    vi.spyOn(api, 'attachLookup').mockResolvedValue({
      requestId: 'req-po',
      agentKind: 'claude',
      deviceName: 'Deck-Laptop',
      ageSeconds: 4,
      choices: [11, 22, 33],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
      servers: [{ id: 'sv-1', slug: 'ship', name: 'Ship', ownerUserId: 'u-1' }],
      roomsByServer: {
        'sv-1': [
          { id: 'r-gen', serverId: 'sv-1', slug: 'general', name: 'general', visibility: 'public', topic: '' },
          { id: 'r-po', serverId: 'sv-1', slug: 'people', name: 'people', visibility: 'public', topic: '', peopleOnly: true },
        ],
      },
    })
    const approveSpy = vi.spyOn(api, 'attachApprove').mockResolvedValue({
      requestId: 'req-po',
      status: 'approved',
      personaName: 'Pip',
      personaSlug: 'pip',
      roomIds: ['r-po'],
      approvedAt: new Date().toISOString(),
    })
    vi.spyOn(api, 'attachStatus').mockResolvedValue({
      requestId: 'req-po',
      state: 'connected',
      personaName: 'Pip',
      personaSlug: 'pip',
      roomIds: ['r-po'],
      connectedSince: '2026-12-29T16:40:00Z',
      channels: ['r-po'],
      expiresAt: new Date(Date.now() + 600_000).toISOString(),
    })

    const w = mount(AttachAgentView, { props: { initialCode: 'PEOP-2345' } })
    await flushPromises()
    await w.find('#cm-attach-name').setValue('Pip')
    const cbs = w.findAll('input[type="checkbox"]')

    // Only people-only room checked at defaults: never says "read and answer"
    await cbs[1].setValue(true)
    expect(w.text()).toContain('Pip will only be in: #people (people only)')
    expect(w.text()).not.toContain('will read and answer only in')

    // Alongside a normal room at defaults: still honest about #people
    await cbs[0].setValue(true)
    expect(w.text()).toContain('Pip will only be in: #general, #people (people only)')

    // Uncheck #general and approve #people at defaults: roomGrants omitted, connected hint honest
    await cbs[0].setValue(false)
    await w.findAll('.cm-attach-numbtn')[0].trigger('click')
    await flushPromises()

    expect(approveSpy).toHaveBeenCalledWith({
      requestId: 'req-po',
      serverId: 'sv-1',
      personaName: 'Pip',
      roomIds: ['r-po'],
      tappedNumber: 11,
      noneOfThese: false,
    })
    expect(w.text()).toContain('Pip is here in #people.')
    expect(w.text()).not.toContain('Write @Pip hello')
    w.unmount()
  })
})
