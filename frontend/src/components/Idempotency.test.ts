import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import MakeTaskModal from './MakeTaskModal.vue'
import PicturePanel from './PicturePanel.vue'
import CustomEmojiSettings from './CustomEmojiSettings.vue'
import RoomView from './RoomView.vue'
import { api } from '../api'
import { actions, state } from '../store'
import * as customEmojiLib from '../lib/customEmoji'

describe('F1 frontend Idempotency-Key per opened form', () => {
  const origFetch = globalThis.fetch
  const origXHR = globalThis.XMLHttpRequest

  beforeEach(() => {
    localStorage.clear()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.filesEnabled = true
    state.filesAvailable = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [{ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' }]
    state.currentRoomId = 'r1'
    state.currentDMId = ''
    state.personas = []
    state.registry = []
    state.messages = { r1: [] }
    state.pictureNotes = {}
    state.activePicture = null
    state.pendingAttachments = { r1: [] }
    state.tasks = {}
    state.cards = {}
    state.roster = { r1: [] }
  })

  afterEach(() => {
    globalThis.fetch = origFetch
    globalThis.XMLHttpRequest = origXHR
    vi.restoreAllMocks()
    localStorage.clear()
  })

  it('MakeTaskModal reuses the same Idempotency-Key across retry and generates a new key on a new modal', async () => {
    const keys: string[] = []
    let failFirst = true
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (url === '/api/rooms/r1/tasks' && init?.method === 'POST') {
        const hdrs = new Headers(init?.headers)
        keys.push(hdrs.get('Idempotency-Key') ?? '')
        if (failFirst) {
          failFirst = false
          throw new TypeError('Failed to fetch')
        }
        return new Response(
          JSON.stringify({
            id: `t-${keys.length}`,
            serverId: 's1',
            roomId: 'r1',
            rev: 1,
            kind: 'task',
            title: 'Fix hatch',
            state: 'waiting',
            waitingSummary: '',
            goalVersion: 0,
            handinVersion: 0,
            checks: [],
            back: [],
            builders: [],
            use: 'used_today',
            createdBy: { kind: 'user', id: 'u1', name: 'Alice' },
            disclaimer: '',
            createdAt: '2026-12-29T00:00:00Z',
            updatedAt: '2026-12-29T00:00:00Z',
          }),
          { status: 201, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response(JSON.stringify({ waitingCount: 0, waitsForYou: [], stuck: [], working: [], finishedWeek: [], generatedAt: '' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }) as typeof fetch

    const srcMsg = {
      id: 'm1',
      roomId: 'r1',
      senderId: 'u2',
      sender: 'Bob',
      senderKind: 'human' as const,
      body: 'Fix hatch',
      ts: '2026-12-29T00:00:00Z',
    }
    const w1 = mount(MakeTaskModal, { props: { roomId: 'r1', sourceMessage: srcMsg }, attachTo: document.body })
    await flushPromises()
    await w1.find('form#make-task-form').trigger('submit')
    await flushPromises()
    // Retry on the same open modal -> MUST carry the exact same non-empty key
    await w1.find('form#make-task-form').trigger('submit')
    await flushPromises()
    w1.unmount()

    // Open a brand new modal -> MUST generate a different key
    const w2 = mount(MakeTaskModal, { props: { roomId: 'r1', sourceMessage: srcMsg }, attachTo: document.body })
    await flushPromises()
    await w2.find('form#make-task-form').trigger('submit')
    await flushPromises()
    w2.unmount()

    expect(keys.length).toBe(3)
    expect(keys[0].length).toBeGreaterThanOrEqual(8)
    expect(keys[1]).toBe(keys[0])
    expect(keys[2].length).toBeGreaterThanOrEqual(8)
    expect(keys[2]).not.toBe(keys[0])
  })

  it('PicturePanel reuses the same Idempotency-Key across retry for the same spot and rotates after success', async () => {
    const keys: string[] = []
    let failFirst = true
    vi.spyOn(api, 'listPictureNotes').mockResolvedValue({
      picture: { id: 'att-1', name: 'hull.png', sender: 'Bob', url: '/api/files/att-1' },
      notes: [],
    })
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input.toString()
      if (url.endsWith('/notes') && init?.method === 'POST') {
        const hdrs = new Headers(init?.headers)
        keys.push(hdrs.get('Idempotency-Key') ?? '')
        if (failFirst) {
          failFirst = false
          throw new TypeError('Failed to fetch')
        }
        return new Response(
          JSON.stringify({
            note: {
              id: `n-${keys.length}`,
              roomId: 'r1',
              attachmentId: 'att-1',
              messageId: `m-${keys.length}`,
              authorId: 'u1',
              authorName: 'Alice',
              spotNum: keys.length,
              xPct: 50,
              yPct: 50,
              body: 'Check seam',
              createdAt: '2026-12-29T00:00:00Z',
            },
            message: {
              id: `m-${keys.length}`,
              roomId: 'r1',
              senderId: 'u1',
              sender: 'Alice',
              senderKind: 'human',
              body: 'Check seam',
              ts: '2026-12-29T00:00:00Z',
            },
          }),
          { status: 201, headers: { 'Content-Type': 'application/json' } },
        )
      }
      return new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } })
    }) as typeof fetch

    state.activePicture = {
      roomId: 'r1',
      messageId: 'm-pic-1',
      attachment: { id: 'att-1', kind: 'image', name: 'hull.png', url: '/api/files/att-1' },
      sender: 'Bob',
    }
    const w = mount(PicturePanel, { attachTo: document.body })
    await flushPromises()

    // Click image to place a spot
    const img = w.find('img.cm-pic-img')
    img.element.getBoundingClientRect = () => ({ left: 0, top: 0, width: 200, height: 200, right: 200, bottom: 200, x: 0, y: 0, toJSON: () => ({}) })
    await img.trigger('click', { clientX: 100, clientY: 100 })
    await flushPromises()

    await w.find('textarea.cm-pic-note-input').setValue('Check seam')
    await w.find('form.cm-pic-note-form').trigger('submit')
    await flushPromises()
    // Retry on the same spot
    await w.find('form.cm-pic-note-form').trigger('submit')
    await flushPromises()

    // Place a second spot -> must use a fresh key
    await img.trigger('click', { clientX: 60, clientY: 60 })
    await flushPromises()
    await w.find('textarea.cm-pic-note-input').setValue('Second spot')
    await w.find('form.cm-pic-note-form').trigger('submit')
    await flushPromises()

    expect(keys.length).toBe(3)
    expect(keys[0].length).toBeGreaterThanOrEqual(8)
    expect(keys[1]).toBe(keys[0])
    expect(keys[2].length).toBeGreaterThanOrEqual(8)
    expect(keys[2]).not.toBe(keys[0])
    w.unmount()
  })

  it('CustomEmojiSettings sends the same Idempotency-Key across retry and rotates after success', async () => {
    const keys: string[] = []
    vi.spyOn(api, 'listCustomEmoji').mockResolvedValue({
      policy: 'members',
      canAdd: true,
      canManage: true,
      emojis: [],
    })
    const file = new File([new Uint8Array([0x47, 0x49, 0x46, 0x38, 0x39, 0x61])], 'fox.gif', { type: 'image/gif' })
    vi.spyOn(customEmojiLib, 'prepareCustomEmojiFile').mockResolvedValue({ file })
    let failFirst = true
    class MockUploadXHR {
      headers: Record<string, string> = {}
      status = 0
      statusText = ''
      responseText = ''
      withCredentials = false
      listeners: Record<string, (() => void)[]> = {}
      upload = { addEventListener: () => {} }
      open() {}
      setRequestHeader(k: string, v: string) { this.headers[k] = v }
      addEventListener(type: string, fn: () => void) { (this.listeners[type] ||= []).push(fn) }
      abort() {}
      send() {
        keys.push(this.headers['Idempotency-Key'] ?? '')
        if (failFirst) {
          failFirst = false
          for (const fn of this.listeners.error ?? []) fn()
          return
        }
        this.status = 201
        this.responseText = JSON.stringify({
          id: `e-${keys.length}`,
          serverId: 's1',
          name: 'fox',
          mime: 'image/gif',
          sizeBytes: 6,
          width: 32,
          height: 32,
          animated: false,
          createdAt: '2026-12-29T00:00:00Z',
          url: '/api/servers/s1/emoji/e-1/file',
        })
        for (const fn of this.listeners.load ?? []) fn()
      }
    }
    ;(globalThis as unknown as { XMLHttpRequest: typeof MockUploadXHR }).XMLHttpRequest = MockUploadXHR

    const w = mount(CustomEmojiSettings, { props: { serverId: 's1' } })
    await flushPromises()

    const input = w.find('input[type="file"]')
    Object.defineProperty(input.element, 'files', { value: [file], configurable: true })
    await input.trigger('change')
    await w.find('input[type="text"]').setValue('fox')

    await w.find('form.cm-ce-form').trigger('submit')
    await flushPromises()
    await w.find('form.cm-ce-form').trigger('submit')
    await flushPromises()

    // Second new upload after success -> must get a fresh key
    Object.defineProperty(input.element, 'files', { value: [file], configurable: true })
    await input.trigger('change')
    await w.find('input[type="text"]').setValue('owl')
    await w.find('form.cm-ce-form').trigger('submit')
    await flushPromises()

    expect(keys.length).toBe(3)
    expect(keys[0].length).toBeGreaterThanOrEqual(8)
    expect(keys[1]).toBe(keys[0])
    expect(keys[2].length).toBeGreaterThanOrEqual(8)
    expect(keys[2]).not.toBe(keys[0])
    w.unmount()
  })

  it('RoomView failed upload retry reuses the same Idempotency-Key', async () => {
    const keys: string[] = []
    let failFirst = true
    class MockRoomUploadXHR {
      headers: Record<string, string> = {}
      status = 0
      statusText = ''
      responseText = ''
      withCredentials = false
      listeners: Record<string, (() => void)[]> = {}
      upload = { addEventListener: () => {} }
      open() {}
      setRequestHeader(k: string, v: string) { this.headers[k] = v }
      addEventListener(type: string, fn: () => void) { (this.listeners[type] ||= []).push(fn) }
      abort() {}
      send() {
        keys.push(this.headers['Idempotency-Key'] ?? '')
        if (failFirst) {
          failFirst = false
          for (const fn of this.listeners.error ?? []) fn()
          return
        }
        this.status = 201
        this.responseText = JSON.stringify({
          attachments: [{ id: 'att-99', kind: 'file', name: 'notes.txt', size: 12, url: '/api/files/att-99' }],
        })
        for (const fn of this.listeners.load ?? []) fn()
      }
    }
    ;(globalThis as unknown as { XMLHttpRequest: typeof MockRoomUploadXHR }).XMLHttpRequest = MockRoomUploadXHR
    globalThis.fetch = vi.fn(async () => new Response('[]', { status: 200, headers: { 'Content-Type': 'application/json' } })) as typeof fetch

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const file = new File(['hello world!'], 'notes.txt', { type: 'text/plain' })
    const fileInput = w.find('input[type="file"]')
    Object.defineProperty(fileInput.element, 'files', { value: [file], configurable: true })
    await fileInput.trigger('change')
    await flushPromises()

    // First attempt failed -> Try again button should appear and reuse the same key
    const retryBtn = w.findAll('button.cm-att-act').find((b) => b.text().trim() === 'Try again')
    expect(retryBtn).toBeTruthy()
    await retryBtn!.trigger('click')
    await flushPromises()

    expect(keys.length).toBe(2)
    expect(keys[0].length).toBeGreaterThanOrEqual(8)
    expect(keys[1]).toBe(keys[0])
    w.unmount()
  })

  it('store.createServer and store.createRoom dedupe by id on idempotent replay', async () => {
    vi.spyOn(api, 'createServer').mockResolvedValue({ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' })
    vi.spyOn(api, 'createRoom').mockResolvedValue({ id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' })
    vi.spyOn(actions, 'selectServer').mockResolvedValue(undefined)
    vi.spyOn(actions, 'selectRoom').mockImplementation(() => {})

    await actions.createServer('Ship', 'srv-replay-key')
    await actions.createRoom('general', 'public', 'rm-replay-key')

    expect(state.servers.filter((s) => s.id === 's1')).toHaveLength(1)
    expect(state.rooms.filter((r) => r.id === 'r1')).toHaveLength(1)
  })
})
