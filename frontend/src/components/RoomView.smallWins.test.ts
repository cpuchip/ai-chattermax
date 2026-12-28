import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import RoomView from './RoomView.vue'
import { state, actions } from '../store'
import { renderMarkdown } from '../lib/markdown'
import { api } from '../api'
import * as photoPrep from '../lib/photoPrep'

function makePasteEvent(opts: {
  files?: File[]
  items?: { kind: string; type: string; getAsFile: () => File | null }[]
  plainText?: string
}) {
  const ev = new Event('paste', { bubbles: true, cancelable: true }) as ClipboardEvent
  Object.defineProperty(ev, 'clipboardData', {
    configurable: true,
    value: {
      files: opts.files ?? [],
      items: opts.items ?? [],
      getData: (type: string) => (type === 'text/plain' ? (opts.plainText ?? '') : ''),
    },
  })
  return ev
}

function draftStorageKeys(): string[] {
  const out: string[] = []
  for (let i = 0; i < localStorage.length; i++) {
    const k = localStorage.key(i)
    if (k && k.startsWith('cm.drafts.')) out.push(k)
  }
  return out.sort()
}

describe('RoomView small wins: paste anywhere, per-channel device drafts + waiting pictures, code copy button', () => {
  beforeEach(() => {
    localStorage.clear()
    state.me = { id: 'u1', displayName: 'Alice' }
    state.connected = true
    state.servers = [{ id: 's1', slug: 's1', name: 'Ship', ownerUserId: 'u1' }]
    state.currentServerId = 's1'
    state.rooms = [
      { id: 'r1', serverId: 's1', slug: 'general', name: 'general', visibility: 'public' },
      { id: 'r2', serverId: 's1', slug: 'random', name: 'random', visibility: 'public' },
    ]
    state.currentRoomId = 'r1'
    state.dms = [{ id: 'dm1', kind: 'dm', otherId: 'u2', otherName: 'Bob', otherKind: 'human' }]
    state.currentDMId = ''
    state.messages = { r1: [], r2: [], dm1: [] }
    state.drafts = {}
    ;(state as Record<string, unknown>).pendingAttachments = {}
    ;(state as Record<string, unknown>).expiredPictureNotice = {}
    state.filesEnabled = true
    state.filesAvailable = true
    state.giphy = { enabled: false, apiKey: '', rating: 'g' }
    state.ui = { drawer: false, rosterOpen: false, view: 'chat' }
  })

  afterEach(() => {
    vi.restoreAllMocks()
    localStorage.clear()
  })

  it('pastes a picture from anywhere on the page into waiting pictures and focuses the composer, ignores other inputs, and explains DM paste', async () => {
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockImplementation(async (f) => ({
      file: f,
      originalFile: f,
      shrunk: false,
      convertedFromHeic: false,
      originalSize: f.size,
      finalSize: f.size,
    }))
    const uploadSpy = vi.spyOn(actions, 'uploadFiles').mockResolvedValue({
      attachments: [{ id: 'att-1', kind: 'image', name: 'snip.png', mime: 'image/png', size: 1234, url: '/api/files/att-1' }],
      warnings: [],
    })

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()
    const ta = w.find('textarea.cm-input').element as HTMLTextAreaElement

    // 1. Focus is outside the composer (on message list): pasting an image uploads and focuses textarea.
    const msgsEl = w.find('.cm-msgs').element as HTMLElement
    msgsEl.tabIndex = -1
    msgsEl.focus()
    expect(document.activeElement).not.toBe(ta)

    const imgFile = new File(['pngdata'], 'snip.png', { type: 'image/png' })
    document.dispatchEvent(makePasteEvent({ files: [imgFile] }))
    await flushPromises()
    expect(uploadSpy).toHaveBeenCalledTimes(1)
    expect(w.find('.cm-att-chip-name').text()).toBe('snip.png')
    expect(document.activeElement).toBe(ta)

    // 2. clipboardData.items fallback (when files is empty, e.g. Snipping Tool).
    msgsEl.focus()
    const itemFile = new File(['png2'], 'clip.png', { type: 'image/png' })
    document.dispatchEvent(
      makePasteEvent({
        files: [],
        items: [{ kind: 'file', type: 'image/png', getAsFile: () => itemFile }],
      }),
    )
    await flushPromises()
    expect(uploadSpy).toHaveBeenCalledTimes(2)
    expect(document.activeElement).toBe(ta)

    // 3. Another editable input has focus -> paste MUST NOT be hijacked into channel upload.
    const otherInput = document.createElement('input')
    otherInput.type = 'text'
    document.body.appendChild(otherInput)
    otherInput.focus()
    otherInput.dispatchEvent(makePasteEvent({ files: [imgFile] }))
    await flushPromises()
    expect(uploadSpy).toHaveBeenCalledTimes(2)
    otherInput.remove()

    // 4. Not on chat view (e.g. settings) -> paste MUST NOT upload.
    state.ui.view = 'settings'
    await flushPromises()
    document.dispatchEvent(makePasteEvent({ files: [imgFile] }))
    await flushPromises()
    expect(uploadSpy).toHaveBeenCalledTimes(2)
    state.ui.view = 'chat'
    await flushPromises()

    // 5. Private chat (DM): pasting a picture does not upload and shows a clear sentence.
    state.currentDMId = 'dm1'
    await flushPromises()
    document.dispatchEvent(makePasteEvent({ files: [imgFile] }))
    await flushPromises()
    expect(uploadSpy).toHaveBeenCalledTimes(2)
    expect(w.find('.cm-att-banner.err').exists()).toBe(true)
    expect(w.find('.cm-att-banner.err').text()).toMatch(/pictures only work in channels/i)

    w.unmount()
  })

  it('keeps unfinished text and waiting pictures per channel/DM on this device only and clears all of them at sign-out', async () => {
    vi.spyOn(photoPrep, 'preparePhotoForUpload').mockImplementation(async (f) => ({
      file: f,
      originalFile: f,
      shrunk: false,
      convertedFromHeic: false,
      originalSize: f.size,
      finalSize: f.size,
    }))
    vi.spyOn(actions, 'uploadFiles').mockResolvedValue({
      attachments: [{ id: 'att-r1', kind: 'image', name: 'shot.jpg', mime: 'image/jpeg', size: 900, url: '/api/files/att-r1' }],
      warnings: [],
    })
    vi.spyOn(api, 'logout').mockResolvedValue(undefined as never)
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(new Uint8Array([1]), { status: 200 }))

    const w1 = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    await w1.find('textarea.cm-input').setValue('draft for general')
    const imgFile = new File(['jpg'], 'shot.jpg', { type: 'image/jpeg' })
    document.dispatchEvent(makePasteEvent({ files: [imgFile] }))
    await flushPromises()
    expect(w1.find('.cm-att-chip-name').text()).toBe('shot.jpg')

    state.currentRoomId = 'r2'
    await flushPromises()
    expect((w1.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('')
    expect(w1.findAll('.cm-att-chip-name').length).toBe(0)
    await w1.find('textarea.cm-input').setValue('draft for random')
    await flushPromises()

    state.currentDMId = 'dm1'
    await flushPromises()
    expect((w1.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('')
    await w1.find('textarea.cm-input').setValue('draft for bob dm')
    await flushPromises()
    w1.unmount()

    // Simulate reload: wipe in-memory state, hydrate from device storage, remount RoomView.
    state.drafts = {}
    ;(state as Record<string, unknown>).pendingAttachments = {}
    ;(actions as unknown as { hydrateDrafts: () => void }).hydrateDrafts()
    await flushPromises()
    state.currentDMId = ''
    state.currentRoomId = 'r1'
    const w2 = mount(RoomView, { attachTo: document.body })
    await flushPromises()
    expect((w2.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('draft for general')
    expect(w2.find('.cm-att-chip-name').text()).toBe('shot.jpg')

    state.currentRoomId = 'r2'
    await flushPromises()
    expect((w2.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('draft for random')

    state.currentDMId = 'dm1'
    await flushPromises()
    expect((w2.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('draft for bob dm')

    // Sign out: memory AND localStorage drafts/waiting pictures must be completely gone.
    await actions.logout()
    await flushPromises()
    expect(draftStorageKeys()).toEqual([])
    expect(state.drafts).toEqual({})
    w2.unmount()
  })

  it('preserves device drafts when /api/me fails with 502 or network error, and clears them only on real 401', async () => {
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()
    await w.find('textarea.cm-input').setValue('do not lose me during deploy')
    await flushPromises()
    w.unmount()

    expect(draftStorageKeys().length).toBeGreaterThan(0)

    // 1. Server returns 502 Bad Gateway on /api/me (e.g. during deploy) -> drafts MUST survive!
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof Request ? input.url : String(input)
      if (url.endsWith('/api/config')) return new Response(JSON.stringify({ authMode: 'dev', filesEnabled: true }), { status: 200 })
      if (url.endsWith('/api/version')) return new Response(JSON.stringify({ build: 'test' }), { status: 200 })
      if (url.endsWith('/api/me')) return new Response('bad gateway', { status: 502, statusText: 'Bad Gateway' })
      return new Response('{}', { status: 200 })
    })
    await actions.init()
    expect(state.me).toBeNull()
    expect(draftStorageKeys().length).toBeGreaterThan(0)

    // 2. Network abort / offline on /api/me -> drafts MUST survive!
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof Request ? input.url : String(input)
      if (url.endsWith('/api/me')) throw new TypeError('Failed to fetch')
      return new Response(JSON.stringify({ authMode: 'dev', filesEnabled: true }), { status: 200 })
    })
    await actions.init()
    expect(state.me).toBeNull()
    expect(draftStorageKeys().length).toBeGreaterThan(0)

    // 3. Real 401 Unauthorized on /api/me -> ALL drafts MUST be wiped!
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input instanceof Request ? input.url : String(input)
      if (url.endsWith('/api/config')) return new Response(JSON.stringify({ authMode: 'dev', filesEnabled: true }), { status: 200 })
      if (url.endsWith('/api/version')) return new Response(JSON.stringify({ build: 'test' }), { status: 200 })
      if (url.endsWith('/api/me')) return new Response(JSON.stringify({ error: 'unauthorized' }), { status: 401 })
      return new Response('{}', { status: 200 })
    })
    await actions.init()
    expect(state.me).toBeNull()
    expect(draftStorageKeys()).toEqual([])
  })

  it('uses per-channel storage keys so two tabs never overwrite each other and a sent draft never returns from another tab', async () => {
    vi.spyOn(actions, 'send').mockImplementation(() => {})
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    // Tab 1 writes in r1
    await w.find('textarea.cm-input').setValue('from tab one')
    await flushPromises()
    const keysAfterR1 = draftStorageKeys()
    expect(keysAfterR1).toEqual(['cm.drafts.v1.u1.r1'])

    // Simulate Tab 2 writing in r2 directly to localStorage (without touching r1's key)
    localStorage.setItem('cm.drafts.v1.u1.r2', JSON.stringify({ text: 'from tab two', pending: [] }))
    window.dispatchEvent(new StorageEvent('storage', {
      key: 'cm.drafts.v1.u1.r2',
      newValue: JSON.stringify({ text: 'from tab two', pending: [] }),
    }))
    await flushPromises()

    // Tab 1 edits r1 further -> r2's storage key MUST remain untouched!
    await w.find('textarea.cm-input').setValue('from tab one updated')
    await flushPromises()
    expect(JSON.parse(localStorage.getItem('cm.drafts.v1.u1.r2') || '{}').text).toBe('from tab two')

    // Simulate Tab 2 sending r1 (removing cm.drafts.v1.u1.r1) while Tab 1 is NOT focused in textarea
    ;(document.activeElement as HTMLElement | null)?.blur?.()
    localStorage.removeItem('cm.drafts.v1.u1.r1')
    window.dispatchEvent(new StorageEvent('storage', {
      key: 'cm.drafts.v1.u1.r1',
      newValue: null,
    }))
    await flushPromises()
    expect(state.drafts.r1).toBeUndefined()
    expect((w.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('')

    // Now Tab 1 switches to r2 and writes 'else' -> r1 MUST stay empty in storage (sent draft never comes back!)
    state.currentRoomId = 'r2'
    await flushPromises()
    expect((w.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('from tab two')
    await w.find('textarea.cm-input').setValue('else')
    await flushPromises()
    expect(localStorage.getItem('cm.drafts.v1.u1.r1')).toBeNull()

    // Active-typing guard: if the user IS focused in the composer for r2, an external storage update does NOT clobber their text
    const ta = w.find('textarea.cm-input').element as HTMLTextAreaElement
    ta.focus()
    window.dispatchEvent(new StorageEvent('storage', {
      key: 'cm.drafts.v1.u1.r2',
      newValue: JSON.stringify({ text: 'from other tab while typing', pending: [] }),
    }))
    await flushPromises()
    expect(ta.value).toBe('else')

    w.unmount()
  })

  it('removes an expired waiting picture on load with a clear notice while keeping the text, and keeps pictures on transient 502', async () => {
    // Seed a stored draft with text + waiting picture in r1
    localStorage.setItem('cm.drafts.v1.u1.r1', JSON.stringify({
      text: 'look at this',
      pending: [{
        id: 'att-expired',
        kind: 'image',
        name: 'dot.png',
        mime: 'image/png',
        size: 67,
        url: '/api/files/att-expired',
        thumbUrl: '/api/files/att-expired/thumb',
      }],
    }))

    // 1. Transient 502 while verifying -> keep picture intact and show NO expired notice!
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response('bad gateway', { status: 502 }))
    ;(actions as unknown as { hydrateDrafts: () => void }).hydrateDrafts()
    await flushPromises()
    expect(((state as Record<string, unknown>).pendingAttachments as Record<string, { id: string }[]>).r1?.map((a) => a.id)).toEqual(['att-expired'])
    expect(((state as Record<string, unknown>).expiredPictureNotice as Record<string, string>).r1).toBeUndefined()

    // 2. Real 410 Gone (or 404 Not Found) -> remove expired picture, persist updated draft, keep text, show notice!
    state.drafts = {}
    ;(state as Record<string, unknown>).pendingAttachments = {}
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(new Response(JSON.stringify({ error: 'file removed' }), { status: 410 }))
    ;(actions as unknown as { hydrateDrafts: () => void }).hydrateDrafts()
    await flushPromises()

    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    expect((w.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('look at this')
    expect(w.findAll('.cm-att-chip-name').length).toBe(0)
    expect(w.text()).toContain('The picture waited too long, please add it again')
    const storedAfter = JSON.parse(localStorage.getItem('cm.drafts.v1.u1.r1') || '{}')
    expect(storedAfter.text).toBe('look at this')
    expect(storedAfter.pending).toEqual([])
    w.unmount()
  })

  it('renders a thumb-friendly Copy button on code blocks that copies exact raw code and keeps HTML escaped', async () => {
    const rawCode = 'const ok = a < b && c > 0;\nconsole.log("<script>alert(1)</script>");\n'
    const html = renderMarkdown('Here is code:\n```ts\n' + rawCode + '```')
    const host = document.createElement('div')
    host.innerHTML = html
    expect(host.querySelector('script')).toBeNull()
    const copyBtn = host.querySelector('button.cm-code-copy') as HTMLButtonElement | null
    expect(copyBtn).not.toBeNull()
    expect(copyBtn?.getAttribute('aria-label')).toBe('Copy code')
    expect(host.querySelector('.cm-codeblock pre > code')?.textContent).toBe(rawCode)

    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })

    state.messages.r1 = [
      {
        id: 'm-code-1',
        senderId: 'u2',
        sender: 'Bob',
        senderKind: 'human',
        body: 'Run this:\n```bash\necho "hello & bye" > out.txt\n```',
        ts: new Date().toISOString(),
      },
    ]
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()

    const btn = w.find('button.cm-code-copy')
    expect(btn.exists()).toBe(true)
    expect(btn.text().trim()).toBe('Copy')
    await btn.trigger('click')
    await flushPromises()

    expect(writeText).toHaveBeenCalledTimes(1)
    expect(writeText).toHaveBeenCalledWith('echo "hello & bye" > out.txt\n')
    expect(btn.text().trim()).toBe('Copied')

    writeText.mockRejectedValueOnce(new Error('denied'))
    await btn.trigger('click')
    await flushPromises()
    expect(btn.text().trim()).toBe('Copy failed')

    // Indented code block also gets a Copy button; raw HTML buttons stay escaped text; unsafe lang tags stripped.
    const indentedHost = document.createElement('div')
    indentedHost.innerHTML = renderMarkdown('    echo indented\n')
    expect(indentedHost.querySelector('button.cm-code-copy')).not.toBeNull()
    expect(indentedHost.querySelector('.cm-codeblock pre > code')?.textContent).toBe('echo indented\n')

    const forgedBtnHost = document.createElement('div')
    forgedBtnHost.innerHTML = renderMarkdown('<button class="cm-code-copy">Fake</button>')
    expect(forgedBtnHost.querySelector('button.cm-code-copy')).toBeNull()

    const evilLangHost = document.createElement('div')
    evilLangHost.innerHTML = renderMarkdown('```:party:<img src=x>\nhello\n```')
    expect(evilLangHost.querySelector('img')).toBeNull()
    expect(evilLangHost.querySelector('.cm-codeblock-lang')?.textContent).not.toContain(':')

    w.unmount()
  })

  it('isolates drafts per user, tolerates corrupt storage, clears only the sent channel, and guards send while picture check is in flight', async () => {
    const sendSpy = vi.spyOn(actions, 'send').mockImplementation(() => {})
    localStorage.setItem('cm.drafts.v1.u1.r1', '{corrupted-json')
    actions.hydrateDrafts()
    expect(state.drafts).toEqual({})
    expect(state.pendingAttachments).toEqual({})

    // Save drafts for u1 in r1 and r2
    state.drafts = { r1: 'send me', r2: 'keep me' }
    state.pendingAttachments = {
      r1: [{ id: 'a1', kind: 'image', name: 'one.png', mime: 'image/png', size: 10, url: '/api/files/a1' }],
      r2: [{ id: 'a2', kind: 'image', name: 'two.png', mime: 'image/png', size: 10, url: '/api/files/a2' }],
    }
    actions.persistChannelDraft('r1')
    actions.persistChannelDraft('r2')

    // Another user u2 must NOT see u1's device drafts
    state.me = { id: 'u2', displayName: 'Bob' }
    actions.hydrateDrafts()
    expect(state.drafts).toEqual({})
    expect(state.pendingAttachments).toEqual({})

    // Switch back to u1, hydrate with both pictures OK, send in r1 -> only r1 cleared
    vi.spyOn(globalThis, 'fetch').mockResolvedValue(new Response(new Uint8Array([1]), { status: 200 }))
    state.me = { id: 'u1', displayName: 'Alice' }
    actions.hydrateDrafts()
    await flushPromises()
    state.currentRoomId = 'r1'
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()
    await w.find('form.cm-composer').trigger('submit')
    await flushPromises()
    expect(sendSpy).toHaveBeenCalledWith('send me', ['a1'])
    expect(state.drafts.r1).toBeUndefined()
    expect(state.pendingAttachments.r1).toBeUndefined()
    expect(localStorage.getItem('cm.drafts.v1.u1.r1')).toBeNull()
    expect(state.drafts.r2).toBe('keep me')
    expect(state.pendingAttachments.r2?.map((a) => a.id)).toEqual(['a2'])
    w.unmount()

    // In-flight verification guard: clicking Send before 404 returns waits, drops expired picture, keeps text, does NOT send!
    sendSpy.mockClear()
    let resolveFetch!: (res: Response) => void
    vi.spyOn(globalThis, 'fetch').mockImplementationOnce(() => new Promise((r) => { resolveFetch = r }))
    state.currentRoomId = 'r2'
    actions.hydrateDrafts()
    const w2 = mount(RoomView, { attachTo: document.body })
    await flushPromises()
    await w2.find('form.cm-composer').trigger('submit')
    expect(sendSpy).not.toHaveBeenCalled()
    resolveFetch(new Response(JSON.stringify({ error: 'not found' }), { status: 404 }))
    await flushPromises()
    expect(sendSpy).not.toHaveBeenCalled()
    expect((w2.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('keep me')
    expect(w2.text()).toContain('The picture waited too long, please add it again')
    w2.unmount()
  })

  it('pins Send to the tapped channel during slow picture check and refuses to send another channel if switched mid-check', async () => {
    const sendSpy = vi.spyOn(actions, 'send').mockImplementation(() => {})
    localStorage.setItem('cm.drafts.v1.u1.r1', JSON.stringify({
      text: 'for general',
      pending: [{
        id: 'att-slow',
        kind: 'image',
        name: 'a.png',
        mime: 'image/png',
        size: 67,
        url: '/api/files/att-slow',
        thumbUrl: '/api/files/att-slow/thumb',
      }],
    }))
    localStorage.setItem('cm.drafts.v1.u1.r2', JSON.stringify({
      text: 'NOT FINISHED, only for work',
      pending: [],
    }))

    let resolveCheck!: (res: Response) => void
    vi.spyOn(globalThis, 'fetch').mockImplementationOnce(() => new Promise((r) => { resolveCheck = r }))

    state.currentRoomId = 'r1'
    actions.hydrateDrafts()
    const w = mount(RoomView, { attachTo: document.body })
    await flushPromises()
    expect((w.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('for general')

    // Tap Send in r1 while r1's restored picture check is still in flight.
    await w.find('form.cm-composer').trigger('submit')
    await flushPromises()
    const sendBtn = w.find('button.cm-send')
    expect((sendBtn.element as HTMLButtonElement).disabled).toBe(true)
    expect(sendBtn.text().trim()).toMatch(/check|wait/i)

    // Switch to r2 before the picture check completes.
    state.currentRoomId = 'r2'
    await flushPromises()
    expect((w.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('NOT FINISHED, only for work')

    // Picture check finishes 200 OK -> MUST NOT send r2's draft (and must not silently send r1 either).
    resolveCheck(new Response(new Uint8Array([1]), { status: 200 }))
    await flushPromises()
    expect(sendSpy).not.toHaveBeenCalled()
    expect((w.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('NOT FINISHED, only for work')

    // Back in r1: draft and picture are still intact with a clear sentence telling the user to tap Send again.
    state.currentRoomId = 'r1'
    await flushPromises()
    expect((w.find('textarea.cm-input').element as HTMLTextAreaElement).value).toBe('for general')
    expect(w.find('.cm-att-chip-name').text()).toBe('a.png')
    expect(w.text()).toContain('Not sent yet, please tap Send again')
    expect((w.find('button.cm-send').element as HTMLButtonElement).disabled).toBe(false)
    w.unmount()
  })
})
