<script setup lang="ts">
import { ref, reactive, computed, watch, nextTick, onMounted, onUnmounted, provide } from 'vue'
import { state, actions } from '../store'
import type { Attachment } from '../api'
import { renderMarkdown } from '../lib/markdown'
import { useScripturePanel } from '../composables/useScripturePanel'
import { getTapToLoadGifs, lookupGiphyByIds, type GifSelection, type ResolvedGif } from '../lib/giphy'
import AnimatedEmoji from './AnimatedEmoji.vue'
import AttachmentList from './AttachmentList.vue'
import EmojiPicker from './EmojiPicker.vue'
import GifPicker from './GifPicker.vue'
import { insertAtCursor } from '../lib/emoji'
import { parseEmojiOnlyMessage, useStillEmoji } from '../lib/animatedEmoji'
import {
  applyCustomEmojiToHTML,
  customEmojiMapForServer,
  customEmojiUrl,
  customEmojiVersion,
  loadCustomEmoji,
  parseStandaloneMixedEmoji,
  type StandaloneEmojiToken,
} from '../lib/customEmoji'
import { formatShortBytes, preparePhotoForUpload, uploadErrorMessage, type PreparedPhoto } from '../lib/photoPrep'

const { openDirect } = useScripturePanel()
const copyTimers = new WeakMap<HTMLButtonElement, number>()

async function copyTextToClipboard(val: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(val)
      return true
    } catch {
      return false
    }
  }
  if (typeof document === 'undefined') return false
  try {
    const tmp = document.createElement('textarea')
    tmp.value = val
    tmp.setAttribute('readonly', '')
    tmp.style.position = 'fixed'
    tmp.style.opacity = '0'
    document.body.appendChild(tmp)
    tmp.select()
    const ok = document.execCommand?.('copy') ?? false
    tmp.remove()
    return ok
  } catch {
    return false
  }
}

// Intercept clicks on code-block Copy buttons and churchofjesuschrist.org links.
function onBodyClick(e: MouseEvent) {
  const target = e.target as HTMLElement | null
  const copyBtn = target?.closest('button.cm-code-copy') as HTMLButtonElement | null
  if (copyBtn) {
    e.preventDefault()
    const codeText = copyBtn.closest('.cm-codeblock')?.querySelector('pre > code')?.textContent ?? ''
    void copyTextToClipboard(codeText).then((ok) => {
      const prev = copyTimers.get(copyBtn)
      if (prev !== undefined) window.clearTimeout(prev)
      if (ok) {
        copyBtn.textContent = 'Copied'
        copyBtn.setAttribute('aria-label', 'Copied')
        copyBtn.dataset.copied = 'true'
      } else {
        copyBtn.textContent = 'Copy failed'
        copyBtn.setAttribute('aria-label', 'Copy failed')
        delete copyBtn.dataset.copied
      }
      const tid = window.setTimeout(() => {
        copyBtn.textContent = 'Copy'
        copyBtn.setAttribute('aria-label', 'Copy code')
        delete copyBtn.dataset.copied
        copyTimers.delete(copyBtn)
      }, ok ? 2000 : 2500)
      copyTimers.set(copyBtn, tid)
    })
    return
  }
  const a = target?.closest('a.cjc-link') as HTMLAnchorElement | null
  if (!a) return
  e.preventDefault()
  openDirect({ reference: a.textContent?.trim() || 'Scripture', url: a.href })
}

const mainRef = ref<HTMLElement | null>(null)
const activeChannelId = computed(() => state.currentDMId || state.currentRoomId)
const text = ref(activeChannelId.value ? (state.drafts[activeChannelId.value] ?? '') : '')
watch(activeChannelId, (id) => {
  text.value = id ? (state.drafts[id] ?? '') : ''
})
watch(text, (val) => {
  const id = activeChannelId.value
  if (!id) return
  if ((state.drafts[id] ?? '') === val) return
  if (val) state.drafts[id] = val
  else delete state.drafts[id]
  actions.persistChannelDraft(id)
})
watch(
  () => (activeChannelId.value ? (state.drafts[activeChannelId.value] ?? '') : ''),
  (storeVal) => {
    if (storeVal === text.value) return
    const el = taRef.value
    const activelyTyping = Boolean(
      el &&
      document.activeElement === el &&
      (typeof document.hasFocus !== 'function' || document.hasFocus()),
    )
    if (activelyTyping) return
    text.value = storeVal
    nextTick(resizeComposer)
  },
)
function focusComposerAtEnd() {
  nextTick(() => {
    const el = taRef.value
    if (!el) return
    const end = text.value.length
    el.focus()
    el.setSelectionRange?.(end, end)
  })
}
function consumePendingFocus() {
  if (!state.pendingComposerFocus) return
  state.pendingComposerFocus = false
  const id = activeChannelId.value
  if (id) text.value = state.drafts[id] ?? ''
  focusComposerAtEnd()
}
watch(() => state.pendingComposerFocus, consumePendingFocus)
onMounted(consumePendingFocus)
const scroller = ref<HTMLDivElement | null>(null)
const gifPickerRef = ref<{ openPicker: () => void; close: () => void } | null>(null)
const emojiPickerRef = ref<{ openPicker: () => void; close: () => void } | null>(null)
const plusMenuRef = ref<HTMLElement | null>(null)
const plusBtnRef = ref<HTMLButtonElement | null>(null)
const plusOpen = ref(false)
const narrowCol = ref(false)
let savedSelStart: number | null = null
let savedSelEnd: number | null = null
let mainRO: ResizeObserver | null = null
let lastMsgRO: ResizeObserver | null = null
let observedLastEl: Element | null = null
function attachLastRowObserver() {
  if (typeof ResizeObserver === 'undefined') return
  const el = scroller.value
  if (!el) return
  const rows = el.querySelectorAll('.cm-msg')
  const last = rows.length ? rows[rows.length - 1] : null
  if (last === observedLastEl) return
  if (!lastMsgRO) {
    lastMsgRO = new ResizeObserver(() => {
      const s = scroller.value
      if (s && nearBottom.value) s.scrollTop = s.scrollHeight
    })
  }
  if (observedLastEl) lastMsgRO.unobserve(observedLastEl)
  observedLastEl = last
  if (last) lastMsgRO.observe(last)
}
provide('emojiScrollRoot', scroller)
const customEmojiMap = computed(() => customEmojiMapForServer(state.currentServerId))
watch(
  () => [state.currentServerId, state.filesEnabled] as const,
  ([svId, enabled]) => {
    if (svId && enabled) void loadCustomEmoji(svId)
  },
  { immediate: true },
)
// Memoize parsed jumbo tokens and rendered message HTML across keystrokes so
// typing in the composer does not re-parse every visible message.
const MAX_RENDER_CACHE = 500
let renderedHtmlCache = new Map<string, string>()
let jumboCache = new Map<string, StandaloneEmojiToken[] | null>()
let renderCacheEpoch = ''

function syncRenderCaches() {
  const epoch = `${state.currentServerId}|${dm.value ? 1 : 0}|${customEmojiVersion.value}|${useStillEmoji.value ? 1 : 0}`
  if (epoch !== renderCacheEpoch) {
    renderCacheEpoch = epoch
    renderedHtmlCache = new Map()
    jumboCache = new Map()
  }
}

function jumboEmojis(body: string | undefined) {
  if (!body) return null
  syncRenderCaches()
  if (jumboCache.has(body)) return jumboCache.get(body) ?? null
  let parsed: StandaloneEmojiToken[] | null
  if (!dm.value && customEmojiMap.value.size > 0) {
    parsed = parseStandaloneMixedEmoji(body, customEmojiMap.value)
  } else {
    const uni = parseEmojiOnlyMessage(body)
    parsed = uni ? uni.map((g) => ({ kind: 'unicode' as const, value: g, custom: undefined })) : null
  }
  if (jumboCache.size >= MAX_RENDER_CACHE) jumboCache.clear()
  jumboCache.set(body, parsed)
  return parsed
}

function renderMessageBody(body: string): string {
  syncRenderCaches()
  const cached = renderedHtmlCache.get(body)
  if (cached !== undefined) return cached
  const html = renderMarkdown(body)
  const out = dm.value || customEmojiMap.value.size === 0
    ? html
    : applyCustomEmojiToHTML(html, customEmojiMap.value, useStillEmoji.value)
  if (renderedHtmlCache.size >= MAX_RENDER_CACHE) renderedHtmlCache.clear()
  renderedHtmlCache.set(body, out)
  return out
}

const failedJumboUrls = ref<Record<string, boolean>>({})
watch(customEmojiVersion, () => { failedJumboUrls.value = {} })

// Fall back cleanly to plain :name: text if a custom emoji image fails to load
// (e.g. removed between list fetch and render).
function onEmojiImgError(ev: Event) {
  const target = ev.target
  if (!(target instanceof HTMLImageElement)) return
  if (target.classList.contains('cm-custom-emoji-jumbo')) {
    const src = target.getAttribute('src') || ''
    if (src) failedJumboUrls.value = { ...failedJumboUrls.value, [src]: true }
    return
  }
  if (!target.classList.contains('cm-custom-emoji-inline')) return
  const label = target.alt || ''
  if (label && target.parentNode) {
    target.parentNode.replaceChild(document.createTextNode(label), target)
  }
}
const dm = computed(() => actions.currentDM())
const room = computed(() => actions.currentRoom())
const activeCh = computed(() => state.currentDMId || state.currentRoomId)
const messages = computed(() => state.messages[activeCh.value] ?? [])
const replyTarget = computed(() => state.replyTarget && state.replyTarget.channel === activeCh.value ? state.replyTarget : null)
const placeholder = computed(() => dm.value ? `Message ${dm.value.otherName}` : `Message #${room.value?.name ?? ''}`)

function startReply(m: typeof messages.value[number]) {
  actions.setReplyTarget(m)
  nextTick(() => taRef.value?.focus())
}
function scrollToMsg(id: string) {
  const el = scroller.value?.querySelector(`[data-msg-id="${CSS.escape(id)}"]`) as HTMLElement | null
  if (!el) return
  el.scrollIntoView({ behavior: 'smooth', block: 'center' })
  el.classList.add('cm-flash')
  setTimeout(() => el.classList.remove('cm-flash'), 1200)
}

// Initiative strip (DH-1/D8): visible while a round runs in this room.
const initiative = computed(() => state.initiative[state.currentRoomId])
const currentTurnId = computed(() => initiative.value?.currentEntryId ?? '')
// The round's starter and server owner/admins get clickable controls — the
// buttons just send the same /init commands the server already gates.
const canRunInit = computed(() => {
  const r = initiative.value
  if (!r || !state.me) return false
  if (r.starterId === state.me.id) return true
  const me = state.registry.find((m) => m.userId === state.me!.id)
  return me?.role === 'owner' || me?.role === 'admin'
})
function initNext() { actions.send('/init next') }
function initEnd() { if (confirm('End this initiative round?')) actions.send('/init end') }

const isMine = (id: string) => state.me && id === state.me.id
const isServerOwner = computed(() => {
  const sv = actions.currentServer()
  return !!(sv && state.me && sv.ownerUserId === state.me.id)
})
const canRemoveAtt = (senderId: string) => isMine(senderId) || isServerOwner.value
const tapToLoadGifs = ref(getTapToLoadGifs())
const resolvedGifs = ref<Record<string, ResolvedGif>>({})
const visibleGifIds = computed(() => {
  const seen = new Set<string>()
  for (const m of messages.value) {
    for (const a of m.attachments ?? []) {
      if (!a.removedAt && a.kind === 'gif' && a.externalId) seen.add(a.externalId)
    }
  }
  return [...seen]
})
watch(
  () => [visibleGifIds.value.join(','), state.giphy.apiKey || '', state.giphy.rating, tapToLoadGifs.value] as const,
  async () => {
    const key = (state.giphy.apiKey || '').trim()
    const ids = visibleGifIds.value
    if (!key || !ids.length || tapToLoadGifs.value) return
    const missing = ids.filter((id) => !resolvedGifs.value[id])
    if (!missing.length) return
    try {
      const map = await lookupGiphyByIds({ ids: missing, apiKey: key, maxRating: state.giphy.rating })
      resolvedGifs.value = { ...resolvedGifs.value, ...map }
    } catch {
      const fallback: Record<string, ResolvedGif> = {}
      for (const id of missing) fallback[id] = { status: 'blocked', externalId: id }
      resolvedGifs.value = { ...resolvedGifs.value, ...fallback }
    }
  },
  { immediate: true },
)
watch(() => [state.giphy.apiKey, state.giphy.rating], () => { resolvedGifs.value = {} })
watch(() => state.ui.view, (v) => { if (v === 'chat') tapToLoadGifs.value = getTapToLoadGifs() })
function onGifSelect(gif: GifSelection) {
  nearBottom.value = true
  actions.send('', undefined, [gif])
  nextTick(() => {
    if (scroller.value) scroller.value.scrollTop = scroller.value.scrollHeight
  })
}
function onEmojiSelect(emoji: string) {
  const el = taRef.value
  const { text: next, cursor } = insertAtCursor(text.value, emoji, el?.selectionStart, el?.selectionEnd)
  text.value = next
  nextTick(() => {
    el?.setSelectionRange(cursor, cursor)
    el?.focus()
  })
}
const timeOf = (ts: string) => new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
const initial = (s: string) => s[0]?.toUpperCase() ?? '?'

// Reactions: hover a message → ☺+ → fixed palette; chips group by emoji.
// Optimistic own messages (id 'local-…') have no server id yet, so no reactions.
const PALETTE = ['👍', '❤️', '😂', '🎉', '👀', '🤔']
const pickerFor = ref('')
function togglePicker(messageId: string) { pickerFor.value = pickerFor.value === messageId ? '' : messageId }
function pick(messageId: string, emoji: string) {
  actions.toggleReaction(messageId, emoji)
  pickerFor.value = ''
}
function chips(m: { reactions?: { emoji: string; reactorId: string; reactor: string }[] }) {
  const by = new Map<string, { emoji: string; count: number; mine: boolean; names: string[] }>()
  for (const r of m.reactions ?? []) {
    const c = by.get(r.emoji) ?? { emoji: r.emoji, count: 0, mine: false, names: [] }
    c.count++
    c.names.push(r.reactor)
    if (state.me && r.reactorId === state.me.id) c.mine = true
    by.set(r.emoji, c)
  }
  return [...by.values()]
}
const canAttach = computed(() => !dm.value && state.filesEnabled)
const canGif = computed(() => !dm.value && state.giphy.enabled && !!state.giphy.apiKey?.trim())

function updateNarrowCol() {
  const w = mainRef.value?.clientWidth ?? 0
  narrowCol.value = w > 0 && w <= 560
  if (!narrowCol.value) plusOpen.value = false
}

function maxComposerHeight(): number {
  const vh = window.visualViewport?.height || window.innerHeight || 640
  return Math.max(96, Math.floor(vh * 0.4))
}

function resizeComposer() {
  const el = taRef.value
  if (!el) return
  const wasAtBottom = nearBottom.value
  el.style.height = 'auto'
  const cap = maxComposerHeight()
  const natural = el.scrollHeight
  if (natural > cap) {
    el.style.height = `${cap}px`
    el.style.overflowY = 'auto'
  } else {
    el.style.height = `${natural}px`
    el.style.overflowY = 'hidden'
  }
  if (wasAtBottom && scroller.value) {
    scroller.value.scrollTop = scroller.value.scrollHeight
  }
}

function saveSelection() {
  const el = taRef.value
  if (!el) return
  savedSelStart = el.selectionStart
  savedSelEnd = el.selectionEnd
}

function restoreSelection(focusInput = false) {
  const el = taRef.value
  if (!el) return
  if (focusInput) el.focus({ preventScroll: true })
  if (savedSelStart !== null && savedSelEnd !== null) {
    const max = el.value.length
    el.setSelectionRange(Math.min(savedSelStart, max), Math.min(savedSelEnd, max))
  }
}

function togglePlusMenu() {
  if (plusOpen.value) {
    plusOpen.value = false
    nextTick(() => restoreSelection(true))
    return
  }
  saveSelection()
  gifPickerRef.value?.close()
  emojiPickerRef.value?.close()
  plusOpen.value = true
}

function closePlusMenu(restoreFocus = false) {
  if (!plusOpen.value) return
  plusOpen.value = false
  if (restoreFocus) nextTick(() => restoreSelection(true))
}

function pickMenuFile() {
  plusOpen.value = false
  openFilePicker()
}

function pickMenuGif() {
  plusOpen.value = false
  nextTick(() => gifPickerRef.value?.openPicker())
}

function pickMenuEmoji() {
  plusOpen.value = false
  nextTick(() => emojiPickerRef.value?.openPicker())
}

function onDocClick(e: MouseEvent) {
  const target = e.target as HTMLElement | null
  if (!target?.closest('.cm-reactwrap')) pickerFor.value = ''
}
function onDocMousedown(e: MouseEvent) {
  if (!plusOpen.value) return
  const target = e.target as Node | null
  if (!target) return
  if (plusMenuRef.value?.contains(target) || plusBtnRef.value?.contains(target)) return
  closePlusMenu(false)
}
function onDocKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && plusOpen.value) {
    e.preventDefault()
    e.stopPropagation()
    closePlusMenu(true)
  }
}
function onViewportResize() {
  updateNarrowCol()
  resizeComposer()
}
function extractClipboardFiles(dt: DataTransfer | null): File[] {
  if (!dt) return []
  if (dt.files && dt.files.length > 0) return Array.from(dt.files)
  const out: File[] = []
  if (dt.items && dt.items.length > 0) {
    for (const item of Array.from(dt.items)) {
      if (item.kind === 'file') {
        const f = item.getAsFile()
        if (f) out.push(f)
      }
    }
  }
  return out
}

function isOtherEditableElement(node: EventTarget | null, composerEl: HTMLElement | null): boolean {
  if (!node || !(node instanceof HTMLElement)) return false
  if (composerEl && (node === composerEl || composerEl.contains(node))) return false
  const tag = node.tagName
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true
  if (node.isContentEditable) return true
  return Boolean(node.closest('input, textarea, select, [contenteditable="true"], [contenteditable=""]'))
}

function onDocPaste(e: ClipboardEvent) {
  if (state.ui.view !== 'chat' || !activeCh.value) return
  const files = extractClipboardFiles(e.clipboardData)
  if (!files.length) return
  const composerEl = taRef.value
  if (
    isOtherEditableElement(e.target, composerEl) ||
    isOtherEditableElement(document.activeElement, composerEl)
  ) {
    return
  }
  const inComposer = Boolean(composerEl && (e.target === composerEl || document.activeElement === composerEl))
  const hasPlainText = Boolean(e.clipboardData?.getData?.('text/plain'))
  if (!(inComposer && hasPlainText)) {
    e.preventDefault()
  }
  if (dm.value) {
    uploadError.value = 'Pictures only work in channels so far.'
    return
  }
  if (!state.filesEnabled) {
    uploadError.value = 'File uploads are turned off on this server.'
    return
  }
  if (!state.filesAvailable) {
    uploadError.value = "Files aren't available right now."
    return
  }
  void handleSelectedFiles(files)
  if (composerEl && document.activeElement !== composerEl) {
    composerEl.focus({ preventScroll: true })
  }
}

function onVisibilityChange() {
  if (document.hidden) stopTypingNow()
}
onMounted(() => {
  document.addEventListener('click', onDocClick)
  document.addEventListener('mousedown', onDocMousedown)
  document.addEventListener('keydown', onDocKeydown)
  document.addEventListener('paste', onDocPaste)
  document.addEventListener('visibilitychange', onVisibilityChange)
  window.addEventListener('resize', onViewportResize)
  window.visualViewport?.addEventListener('resize', onViewportResize)
  if (typeof ResizeObserver !== 'undefined' && mainRef.value) {
    mainRO = new ResizeObserver(() => {
      updateNarrowCol()
      resizeComposer()
    })
    mainRO.observe(mainRef.value)
  }
  nextTick(attachLastRowObserver)
  updateNarrowCol()
  nextTick(resizeComposer)
})
watch(
  () => [messages.value.length, messages.value[messages.value.length - 1]?.id ?? ''] as const,
  () => nextTick(attachLastRowObserver),
)
onUnmounted(() => {
  stopTypingNow()
  lastMsgRO?.disconnect()
  lastMsgRO = null
  observedLastEl = null
  document.removeEventListener('click', onDocClick)
  document.removeEventListener('mousedown', onDocMousedown)
  document.removeEventListener('keydown', onDocKeydown)
  document.removeEventListener('paste', onDocPaste)
  document.removeEventListener('visibilitychange', onVisibilityChange)
  window.removeEventListener('resize', onViewportResize)
  window.visualViewport?.removeEventListener('resize', onViewportResize)
  mainRO?.disconnect()
  mainRO = null
})

// Human typing indicator: at most one frame every 3s while typing; clears
// immediately on send, empty box, channel change, hidden tab, or 4s silence.
const TYPING_INTERVAL_MS = 3000
const TYPING_SILENCE_MS = 4000
let lastTypingSentMs = 0
let typingActiveCh = ''
let typingSilenceTimer: ReturnType<typeof setTimeout> | undefined

function stopTypingNow(channel?: string) {
  if (typingSilenceTimer) {
    clearTimeout(typingSilenceTimer)
    typingSilenceTimer = undefined
  }
  const target = channel ?? typingActiveCh
  if (!target || typingActiveCh !== target) {
    if (!channel) {
      typingActiveCh = ''
      lastTypingSentMs = 0
    }
    return
  }
  typingActiveCh = ''
  lastTypingSentMs = 0
  actions.sendTyping(true, target)
}

function notifyTyping() {
  const ch = activeCh.value
  if (!ch || !state.me) return
  const trimmed = text.value.trim()
  if (!trimmed || trimmed.startsWith('/')) {
    stopTypingNow()
    return
  }
  if (typingSilenceTimer) clearTimeout(typingSilenceTimer)
  typingSilenceTimer = setTimeout(() => stopTypingNow(), TYPING_SILENCE_MS)
  const now = Date.now()
  if (typingActiveCh !== ch || now - lastTypingSentMs >= TYPING_INTERVAL_MS) {
    if (typingActiveCh && typingActiveCh !== ch) {
      actions.sendTyping(true, typingActiveCh)
    }
    typingActiveCh = ch
    lastTypingSentMs = now
    actions.sendTyping(false, ch)
  }
}

// "X is typing…" — a 1s tick makes expiry reactive; entries past their expiry
// drop out (the persona-host refreshes every 3s while a turn runs).
const nowTick = ref(Date.now())
let tickTimer: number | undefined
onMounted(() => { tickTimer = window.setInterval(() => { nowTick.value = Date.now() }, 1000) })
onUnmounted(() => { if (tickTimer) clearInterval(tickTimer) })
const typingNames = computed(() => {
  const ch = state.currentDMId || state.currentRoomId
  const m = state.typing[ch]
  if (!m) return [] as string[]
  return Object.entries(m).filter(([, exp]) => exp > nowTick.value).map(([who]) => who)
})
const typingLabel = computed(() => {
  const n = typingNames.value
  if (n.length === 0) return ''
  if (n.length === 1) return `${n[0]} is typing…`
  if (n.length === 2) return `${n[0]} and ${n[1]} are typing…`
  return `${n.length} people are typing…`
})

// Composer file attachments (pick, paste, drop, camera roll, multiple at once).
// State is scoped per roomId so switching channels mid-upload never moves a
// photo into another channel or mixes pending/failed attachments across rooms.
interface PendingMeta {
  roomId: string
  originalFile?: File
  shrunk: boolean
  convertedFromHeic: boolean
  originalSize: number
  finalSize: number
}
interface FailedUpload {
  id: string
  roomId: string
  prepared: PreparedPhoto
  message: string
}

const fileInput = ref<HTMLInputElement | null>(null)
const metaByRoom = ref<Record<string, Record<string, PendingMeta>>>({})
const failedByRoom = ref<Record<string, FailedUpload[]>>({})
const warningsByRoom = ref<Record<string, string[]>>({})
const uploadingCountByRoom = ref<Record<string, number>>({})
const verifyingSendByRoom = ref<Record<string, boolean>>({})
const uploadErrorByRoom = ref<Record<string, string>>({})
const dragging = ref(false)
let failSeq = 0

const activeRoomKey = computed(() => (dm.value ? '' : state.currentRoomId))
const pendingAtts = computed(() => (activeRoomKey.value ? (state.pendingAttachments[activeRoomKey.value] ?? []) : []))
const expiredNotice = computed(() => (activeRoomKey.value ? (state.expiredPictureNotice[activeRoomKey.value] ?? '') : ''))
function dismissExpiredNotice() {
  const key = activeRoomKey.value
  if (key) delete state.expiredPictureNotice[key]
}
const pendingMeta = computed(() => metaByRoom.value[activeRoomKey.value] ?? {})
const failedUploads = computed(() => failedByRoom.value[activeRoomKey.value] ?? [])
const uploadWarnings = computed(() => warningsByRoom.value[activeRoomKey.value] ?? [])
const uploading = computed(() => (uploadingCountByRoom.value[activeRoomKey.value] ?? 0) > 0)
const verifyingSend = computed(() => Boolean(activeRoomKey.value && verifyingSendByRoom.value[activeRoomKey.value]))
const uploadError = computed({
  get: () => uploadErrorByRoom.value[activeCh.value] ?? '',
  set: (val: string) => {
    const key = activeCh.value
    if (!key) return
    uploadErrorByRoom.value = { ...uploadErrorByRoom.value, [key]: val }
  },
})

function ensureRoomBuckets(roomId: string) {
  if (!state.pendingAttachments[roomId]) state.pendingAttachments[roomId] = []
  if (!metaByRoom.value[roomId]) metaByRoom.value[roomId] = {}
  if (!failedByRoom.value[roomId]) failedByRoom.value[roomId] = []
  if (!warningsByRoom.value[roomId]) warningsByRoom.value[roomId] = []
}

function addRoomUploading(roomId: string, delta: number) {
  const next = Math.max(0, (uploadingCountByRoom.value[roomId] ?? 0) + delta)
  uploadingCountByRoom.value = { ...uploadingCountByRoom.value, [roomId]: next }
}

function openFilePicker() {
  if (dm.value || !state.filesEnabled || !state.filesAvailable || uploading.value) return
  fileInput.value?.click()
}

const MAX_429_RETRIES = 3
const RETRY_429_DELAY_MS = 2000

async function uploadWithRetry(file: File, roomId: string) {
  let attempt = 0
  while (true) {
    try {
      return await actions.uploadFiles([file], roomId)
    } catch (e: unknown) {
      const status = (e as { status?: number } | null)?.status
      const message = e instanceof Error ? e.message : ''
      // Only retry the concurrent running-upload 429, never the hourly quota 429.
      if (status === 429 && message.startsWith('You already have') && attempt < MAX_429_RETRIES) {
        attempt++
        await new Promise((r) => window.setTimeout(r, RETRY_429_DELAY_MS))
        continue
      }
      throw e
    }
  }
}

async function uploadSinglePrepared(item: PreparedPhoto, roomId: string) {
  ensureRoomBuckets(roomId)
  const res = await uploadWithRetry(item.file, roomId)
  for (const att of res.attachments) {
    state.pendingAttachments[roomId].push(att)
    metaByRoom.value[roomId][att.id] = {
      roomId,
      originalFile: item.shrunk ? item.originalFile : undefined,
      shrunk: item.shrunk,
      convertedFromHeic: item.convertedFromHeic,
      originalSize: item.originalSize,
      finalSize: item.finalSize,
    }
  }
  actions.persistChannelDraft(roomId)
  if (res.warnings?.length) warningsByRoom.value[roomId].push(...res.warnings)
}

async function handleSelectedFiles(fileList: FileList | File[]) {
  const files = Array.from(fileList)
  if (!files.length || dm.value || !state.filesEnabled) return
  const roomId = state.currentRoomId
  if (!roomId) return
  ensureRoomBuckets(roomId)
  uploadErrorByRoom.value = { ...uploadErrorByRoom.value, [roomId]: '' }
  delete state.expiredPictureNotice[roomId]
  addRoomUploading(roomId, 1)
  try {
    // Upload each file in its own request pinned to the channel chosen when picking.
    for (const rawFile of files) {
      const item = await preparePhotoForUpload(rawFile)
      try {
        await uploadSinglePrepared(item, roomId)
      } catch (e: unknown) {
        failedByRoom.value[roomId].push({
          id: `fail-${++failSeq}`,
          roomId,
          prepared: item,
          message: uploadErrorMessage(e),
        })
      }
    }
  } finally {
    addRoomUploading(roomId, -1)
    if (fileInput.value) fileInput.value.value = ''
  }
}

async function retryFailedUpload(failId: string) {
  const roomId = activeRoomKey.value
  const list = failedByRoom.value[roomId] ?? []
  const idx = list.findIndex((f) => f.id === failId)
  if (idx < 0 || uploading.value) return
  const entry = list[idx]
  const targetRoomId = entry.roomId
  addRoomUploading(targetRoomId, 1)
  try {
    await uploadSinglePrepared(entry.prepared, targetRoomId)
    failedByRoom.value[targetRoomId] = (failedByRoom.value[targetRoomId] ?? []).filter((f) => f.id !== failId)
  } catch (e: unknown) {
    const cur = failedByRoom.value[targetRoomId] ?? []
    const curIdx = cur.findIndex((f) => f.id === failId)
    if (curIdx >= 0) cur[curIdx] = { ...entry, message: uploadErrorMessage(e) }
  } finally {
    addRoomUploading(targetRoomId, -1)
  }
}

function dismissFailedUpload(failId: string) {
  const roomId = activeRoomKey.value
  failedByRoom.value[roomId] = (failedByRoom.value[roomId] ?? []).filter((f) => f.id !== failId)
}

function dismissWarning(idx: number) {
  const roomId = activeRoomKey.value
  warningsByRoom.value[roomId]?.splice(idx, 1)
}

async function sendOriginalPending(attId: string) {
  const roomId = activeRoomKey.value
  const meta = metaByRoom.value[roomId]?.[attId]
  if (!meta?.originalFile || uploading.value) return
  const targetRoomId = meta.roomId
  const orig = meta.originalFile
  addRoomUploading(targetRoomId, 1)
  uploadErrorByRoom.value = { ...uploadErrorByRoom.value, [targetRoomId]: '' }
  try {
    const res = await actions.uploadFiles([orig], targetRoomId)
    if (res.attachments.length) {
      ensureRoomBuckets(targetRoomId)
      state.pendingAttachments[targetRoomId] = state.pendingAttachments[targetRoomId].filter((a) => a.id !== attId)
      delete metaByRoom.value[targetRoomId][attId]
      for (const att of res.attachments) {
        state.pendingAttachments[targetRoomId].push(att)
      }
      actions.persistChannelDraft(targetRoomId)
      actions.removeFile(attId).catch(() => { /* best effort */ })
    }
    if (res.warnings?.length) warningsByRoom.value[targetRoomId].push(...res.warnings)
  } catch (e: unknown) {
    uploadErrorByRoom.value = { ...uploadErrorByRoom.value, [targetRoomId]: uploadErrorMessage(e) }
  } finally {
    addRoomUploading(targetRoomId, -1)
  }
}

function onFileChange(e: Event) {
  const input = e.target as HTMLInputElement
  if (input.files?.length) handleSelectedFiles(input.files)
}

function onDrop(e: DragEvent) {
  dragging.value = false
  if (dm.value || !e.dataTransfer?.files?.length) return
  e.preventDefault()
  handleSelectedFiles(e.dataTransfer.files)
}

function removePending(id: string) {
  const roomId = activeRoomKey.value
  if (!roomId) return
  const next = (state.pendingAttachments[roomId] ?? []).filter((a) => a.id !== id)
  if (next.length) state.pendingAttachments[roomId] = next
  else delete state.pendingAttachments[roomId]
  if (metaByRoom.value[roomId]) delete metaByRoom.value[roomId][id]
  actions.persistChannelDraft(roomId)
  actions.removeFile(id).catch(() => { /* best effort */ })
}

async function removeSentAttachment(id: string) {
  if (!confirm('Remove this file for everyone in the channel?')) return
  try {
    await actions.removeFile(id)
  } catch (e: unknown) {
    uploadError.value = e instanceof Error ? e.message : 'Could not remove file.'
  }
}

function performSubmit(expectedCh?: string) {
  if (uploading.value) {
    uploadError.value = 'Wait for uploads to finish before sending.'
    return
  }
  const ch = activeChannelId.value
  if (expectedCh && ch !== expectedCh) return
  const roomId = activeRoomKey.value
  const ids = pendingAtts.value.map((a) => a.id)
  if (!text.value.trim() && !ids.length) return
  nearBottom.value = true
  if (activeCh.value && state.channelNotice[activeCh.value]) {
    delete state.channelNotice[activeCh.value]
  }
  actions.send(text.value, ids.length ? ids : undefined)
  stopTypingNow()
  text.value = ''
  if (ch) delete state.drafts[ch]
  if (roomId) {
    delete state.pendingAttachments[roomId]
    metaByRoom.value[roomId] = {}
    warningsByRoom.value[roomId] = []
    // Intentionally keep failedByRoom[roomId] so the user can retry failed photos.
  }
  if (ch) actions.persistChannelDraft(ch)
  uploadError.value = ''
  acToken.value = null
  plusOpen.value = false
  nextTick(() => {
    resizeComposer()
    if (scroller.value) scroller.value.scrollTop = scroller.value.scrollHeight
  })
}

function submit() {
  const ch = activeChannelId.value
  const roomId = activeRoomKey.value
  if (roomId && verifyingSendByRoom.value[roomId]) return
  if (roomId && actions.hasInFlightVerification(roomId)) {
    verifyingSendByRoom.value = { ...verifyingSendByRoom.value, [roomId]: true }
    void actions.waitForPendingVerification(roomId).finally(() => {
      verifyingSendByRoom.value = { ...verifyingSendByRoom.value, [roomId]: false }
    }).then(() => {
      if (state.expiredPictureNotice[roomId]) return
      if (activeChannelId.value !== ch) {
        uploadErrorByRoom.value = {
          ...uploadErrorByRoom.value,
          [ch]: 'Not sent yet, please tap Send again',
        }
        return
      }
      performSubmit(ch)
    })
    return
  }
  performSubmit(ch)
}

// Autocomplete (DH-1/D3): one popup, two triggers — "/" at the start of the
// message for commands (registry-driven), "@" anywhere for mentions (room
// roster + server members). ↑↓ select, Enter/Tab complete, Esc dismiss.
const taRef = ref<HTMLTextAreaElement | null>(null)
const acIndex = ref(0)
const acToken = ref<{ mode: 'cmd' | 'cmd-inline' | 'mention'; start: number; text: string } | null>(null)

function updateToken() {
  const el = taRef.value
  if (!el) { acToken.value = null; return }
  const pos = el.selectionStart ?? text.value.length
  const upto = text.value.slice(0, pos)
  if (/^\/[a-z0-9]*$/i.test(upto)) {
    acToken.value = { mode: 'cmd', start: 0, text: upto.slice(1) }
    acIndex.value = 0
    return
  }
  // Mid-message: only the inline-executable commands (/roll, /init) complete.
  const ws = Math.max(upto.lastIndexOf(' '), upto.lastIndexOf('\n'))
  const word = upto.slice(ws + 1)
  if (ws >= 0 && /^\/[a-z0-9]*$/i.test(word)) {
    acToken.value = { mode: 'cmd-inline', start: ws + 1, text: word.slice(1) }
    acIndex.value = 0
    return
  }
  const at = upto.lastIndexOf('@')
  if (at >= 0 && (at === 0 || /\s/.test(upto[at - 1])) && /^[\w-]*$/.test(upto.slice(at + 1))) {
    acToken.value = { mode: 'mention', start: at, text: upto.slice(at + 1) }
    acIndex.value = 0
    return
  }
  acToken.value = null
}

const acItems = computed(() => {
  const tk = acToken.value
  if (!tk) return []
  const q = tk.text.toLowerCase()
  if (tk.mode === 'cmd' || tk.mode === 'cmd-inline') {
    // DH-4 room gating: sheet commands (group 'dnd') only appear in rooms
    // with a bound campaign; /dnd + /campaign (the switch) always show.
    const dndOn = !!state.dndCampaign[state.currentRoomId]
    return state.commands
      .filter((c) => c.name.startsWith(q) && (tk.mode === 'cmd' || c.name === 'roll' || c.name === 'init'))
      .filter((c) => c.group !== 'dnd' || dndOn)
      .map((c) => ({ key: c.name, label: '/' + c.name, hint: c.args ?? '', help: c.help ?? '', insert: '/' + c.name + ' ' }))
  }
  const ch = state.currentDMId || state.currentRoomId
  const meId = state.me?.id ?? ''
  const seen = new Set<string>()
  const people: { name: string; kind: string; hint: string }[] = []
  for (const p of state.roster[ch] ?? []) {
    if (meId && p.id === meId) continue
    if (!seen.has(p.name)) { seen.add(p.name); people.push({ name: p.name, kind: p.kind, hint: p.kind === 'persona' ? 'agent' : '' }) }
  }
  // Granted offline agents stay selectable in @ autocomplete (marked offline).
  if (!state.currentDMId && state.currentRoomId) {
    for (const p of state.personas) {
      if (p.roomIds?.includes(state.currentRoomId) && !seen.has(p.displayName)) {
        seen.add(p.displayName)
        people.push({ name: p.displayName, kind: 'persona', hint: 'agent · not connected' })
      }
    }
  }
  // Cast members (DH-2): @Grimble routes to the persona who voices him.
  for (const sp of state.cast[ch] ?? []) {
    if (!seen.has(sp.displayName)) { seen.add(sp.displayName); people.push({ name: sp.displayName, kind: 'cast', hint: '▹ ' + (sp.personaName ?? 'cast') }) }
  }
  for (const m of state.registry) {
    if (meId && m.userId === meId) continue
    if (!seen.has(m.displayName)) { seen.add(m.displayName); people.push({ name: m.displayName, kind: 'human', hint: '' }) }
  }
  return people
    .filter((p) => p.name.toLowerCase().replace(/\s/g, '').startsWith(q))
    .slice(0, 8)
    .map((p) => ({ key: p.name, label: '@' + p.name, hint: p.hint, help: '', insert: '@' + p.name.replace(/\s/g, '') + ' ' }))
})

function acComplete(i = acIndex.value) {
  const tk = acToken.value
  const item = acItems.value[i]
  if (!tk || !item) return
  const el = taRef.value
  const pos = el?.selectionStart ?? text.value.length
  text.value = text.value.slice(0, tk.start) + item.insert + text.value.slice(pos)
  acToken.value = null
  const np = tk.start + item.insert.length
  nextTick(() => { el?.setSelectionRange(np, np); el?.focus() })
}

// Enter sends; Shift+Enter inserts a newline. While the autocomplete popup is
// open, Enter/Tab complete instead of sending.
function onKeydown(e: KeyboardEvent) {
  if (acToken.value && acItems.value.length) {
    if (e.key === 'ArrowDown') { e.preventDefault(); acIndex.value = (acIndex.value + 1) % acItems.value.length; return }
    if (e.key === 'ArrowUp') { e.preventDefault(); acIndex.value = (acIndex.value - 1 + acItems.value.length) % acItems.value.length; return }
    if (e.key === 'Enter' || e.key === 'Tab') { e.preventDefault(); acComplete(); return }
    if (e.key === 'Escape') { acToken.value = null; return }
  }
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault()
    submit()
  }
}
// Long message folding: keep long agent/human posts readable on 390 px screens.
const expanded = reactive<Record<string, boolean>>({})
function isLongMessage(body: string): boolean {
  if (!body) return false
  return body.length > 700 || body.split('\n').length > 10
}
function lineCount(body: string): number {
  return body ? body.split('\n').length : 0
}
function toggleFold(id: string) {
  if (!expanded[id]) nearBottom.value = false
  expanded[id] = !expanded[id]
}

// Smart scroll, unread divider, and "Jump to newest" pill.
const nearBottom = ref(true)
const unreadBelow = ref(0)
const firstUnreadId = ref('')

function readKey(ch: string) { return `cm.lastRead.${ch}` }
function saveLastRead(ch: string) {
  const list = state.messages[ch]
  if (!ch || !list?.length) return
  const last = list[list.length - 1]
  if (!last || last.id.startsWith('local-')) return
  try { localStorage.setItem(readKey(ch), last.id) } catch { /* private mode */ }
}
function onScroll() {
  const el = scroller.value
  if (!el) return
  const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 80
  nearBottom.value = atBottom
  if (atBottom) {
    unreadBelow.value = 0
    saveLastRead(activeCh.value)
  }
}
function jumpToNewest() {
  if (scroller.value) scroller.value.scrollTop = scroller.value.scrollHeight
  nearBottom.value = true
  unreadBelow.value = 0
  firstUnreadId.value = ''
  saveLastRead(activeCh.value)
}

watch(activeCh, async (ch, prevCh) => {
  if (prevCh && prevCh !== ch) {
    stopTypingNow(prevCh)
  }
  if (prevCh && state.channelNotice[prevCh]) {
    delete state.channelNotice[prevCh]
  }
  unreadBelow.value = 0
  firstUnreadId.value = ''
  nearBottom.value = true
  plusOpen.value = false
  if (ch) {
    try {
      const saved = localStorage.getItem(readKey(ch))
      const list = state.messages[ch] ?? []
      if (saved && list.length) {
        const idx = list.findIndex((m) => m.id === saved)
        if (idx >= 0 && idx < list.length - 1) {
          firstUnreadId.value = list[idx + 1].id
        }
      }
    } catch { /* ignore */ }
  }
  await nextTick()
  resizeComposer()
  if (scroller.value) scroller.value.scrollTop = scroller.value.scrollHeight
  if (ch) saveLastRead(ch)
}, { immediate: true })

watch(
  () => [state.channelNotice[activeCh.value] ?? '', state.sendError, state.restarting && !state.connected],
  async () => {
    if (!nearBottom.value) return
    await nextTick()
    if (scroller.value) {
      scroller.value.scrollTop = scroller.value.scrollHeight
      nearBottom.value = true
      unreadBelow.value = 0
    }
  },
)

function onMediaLoad() {
  if (nearBottom.value && scroller.value) {
    scroller.value.scrollTop = scroller.value.scrollHeight
  }
}

async function deleteDM() {
  if (!dm.value) return
  if (!confirm(`Delete this conversation with ${dm.value.otherName}? Messages are removed for both of you.`)) return
  await actions.deleteDM(dm.value.id)
}
watch(text, () => {
  nextTick(resizeComposer)
})

watch(resolvedGifs, async () => {
  if (!nearBottom.value) return
  await nextTick()
  if (scroller.value) scroller.value.scrollTop = scroller.value.scrollHeight
})

watch(() => messages.value.length, async (newLen, oldLen) => {
  const list = messages.value
  const newest = newLen > 0 ? list[newLen - 1] : null
  const isOwnNew = Boolean(newest && state.me && newest.senderId === state.me.id)
  if (!oldLen || nearBottom.value || isOwnNew) {
    nearBottom.value = true
    await nextTick()
    if (scroller.value) scroller.value.scrollTop = scroller.value.scrollHeight
    if (isOwnNew) {
      unreadBelow.value = 0
      firstUnreadId.value = ''
    }
    saveLastRead(activeCh.value)
  } else if (newLen > oldLen && newest) {
    if (!firstUnreadId.value) firstUnreadId.value = newest.id
    unreadBelow.value += newLen - oldLen
  }
})
</script>

<template>
  <section ref="mainRef" class="cm-main" :class="{ dragging }"
           @dragover.prevent="!dm && state.filesEnabled && (dragging = true)"
           @dragleave="dragging = false"
           @drop="onDrop">
    <header class="cm-roomhead" :class="{ 'cm-mobile-hide': !dm && !state.dndCampaign[state.currentRoomId] }">
      <template v-if="dm">
        <span class="h">{{ dm.otherKind === 'persona' ? '◆' : '@' }} {{ dm.otherName }}</span>
        <span class="topic">direct message</span>
        <button class="cm-btn xs danger" style="margin-left:auto" @click="deleteDM">Delete</button>
      </template>
      <template v-else>
        <span class="h">{{ room?.visibility === 'private' ? '🔒' : '#' }} {{ room?.name }}</span>
        <span v-if="state.dndCampaign[state.currentRoomId]" class="cm-campchip" title="This room plays a D&D campaign (/campaign)">🎲 {{ state.dndCampaign[state.currentRoomId] }}</span>
        <span v-if="room?.topic" class="topic">{{ room.topic }}</span>
      </template>
    </header>

    <div v-if="state.restarting && !state.connected" class="cm-notice-bar" role="status" aria-live="polite">
      {{ state.restartNote || 'Back in a minute' }} — reconnecting automatically and catching up.
    </div>

    <div v-if="state.sendError" class="cm-notice-bar error" role="alert">
      <span>{{ state.sendError }}</span>
      <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="state.sendError = ''">✕</button>
    </div>

    <div v-if="state.channelNotice[activeCh]" class="cm-notice-bar" role="status" aria-live="polite">
      <span>{{ state.channelNotice[activeCh] }}</span>
      <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="delete state.channelNotice[activeCh]">✕</button>
    </div>

    <div v-if="initiative?.entries?.length" class="cm-initiative">
      <span class="cm-init-round">⚔️ ROUND {{ initiative.round }}</span>
      <span v-for="e in initiative.entries" :key="e.id" class="cm-init-entry" :class="{ now: e.id === currentTurnId }">
        {{ e.name }} <b>{{ e.total }}</b>
      </span>
      <span v-if="canRunInit" class="cm-init-ctl">
        <button class="cm-init-btn" title="Next turn (/init next)" @click="initNext">Next ▸</button>
        <button class="cm-init-btn danger" title="End initiative (/init end)" @click="initEnd">✕</button>
      </span>
    </div>

    <div ref="scroller" class="cm-msgs" @scroll="onScroll" @error.capture="onEmojiImgError">
      <p v-if="!messages.length" class="cm-empty">No transmissions yet. Say hello.</p>
      <template v-for="m in messages" :key="m.id">
        <div v-if="firstUnreadId === m.id" class="cm-unread-line" role="separator"><span>New messages</span></div>
        <div :data-msg-id="m.id" class="cm-msg" :class="{ mine: isMine(m.senderId) }">
          <div class="cm-ava" :class="{ persona: m.senderKind === 'persona' }">
            {{ m.senderKind === 'persona' ? '◆' : initial(m.sender) }}
          </div>
          <div class="cm-body">
            <div class="cm-meta">
              <span class="cm-who" :class="{ persona: m.senderKind === 'persona' }">{{ m.sender }}</span>
              <span v-if="m.senderKind === 'persona'" class="cm-badge">agent</span>
              <span class="cm-time">{{ timeOf(m.ts) }}</span>
              <span v-if="m.num" class="cm-msg-num">#{{ m.num }}</span>
            </div>
            <button v-if="m.replyTo" type="button" class="cm-quote" @click="scrollToMsg(m.replyTo.id)">
              <span class="cm-quote-who">↩ {{ m.replyTo.sender }}<template v-if="m.replyTo.num"> #{{ m.replyTo.num }}</template></span>
              <span class="cm-quote-txt">{{ m.replyTo.quote }}</span>
            </button>
            <button
              v-if="m.pictureSpot && !dm"
              type="button"
              class="cm-spot-tag"
              :title="`Open picture at spot ${m.pictureSpot.spotNum} (${m.pictureSpot.region})`"
              @click="actions.openPictureByAttachmentId(activeCh, m.pictureSpot.attachmentId, m.pictureSpot.noteId, m.pictureSpot.removed)"
            >
              on the picture, spot {{ m.pictureSpot.spotNum }}
            </button>
            <div v-if="m.body && jumboEmojis(m.body)" class="cm-emoji-jumbo" :class="{ mine: isMine(m.senderId) }">
              <template v-for="(tok, gi) in jumboEmojis(m.body)" :key="gi">
                <span v-if="tok.kind === 'custom' && tok.custom && failedJumboUrls[customEmojiUrl(tok.custom, useStillEmoji)]">:{{ tok.custom.name }}:</span>
                <img
                  v-else-if="tok.kind === 'custom' && tok.custom"
                  :src="customEmojiUrl(tok.custom, useStillEmoji)"
                  :alt="`:${tok.custom.name}:`"
                  :title="`:${tok.custom.name}:`"
                  :width="jumboEmojis(m.body)!.length <= 2 ? 48 : 40"
                  :height="jumboEmojis(m.body)!.length <= 2 ? 48 : 40"
                  class="cm-custom-emoji-jumbo"
                  loading="lazy"
                  decoding="async"
                  referrerpolicy="no-referrer"
                />
                <AnimatedEmoji
                  v-else
                  :emoji="tok.value"
                  :size="jumboEmojis(m.body)!.length <= 2 ? 48 : 40"
                  :lazy-animate="true"
                />
              </template>
            </div>
            <div v-else-if="m.body" class="cm-bubble cm-md" :class="{ persona: m.senderKind === 'persona' && !isMine(m.senderId), folded: isLongMessage(m.body) && !expanded[m.id] }" @click="onBodyClick" v-html="renderMessageBody(m.body)" />
            <button v-if="m.body && !jumboEmojis(m.body) && isLongMessage(m.body)" type="button" class="cm-fold-btn" @click="toggleFold(m.id)">
              {{ expanded[m.id] ? 'Show less' : `Show more (${lineCount(m.body)} lines)` }}
            </button>
            <AttachmentList
              v-if="m.attachments?.length"
              :attachments="m.attachments"
              :can-remove="canRemoveAtt(m.senderId)"
              :giphy-key="state.giphy.enabled ? (state.giphy.apiKey || '') : ''"
              :giphy-rating="state.giphy.rating"
              :tap-to-load="tapToLoadGifs"
              :interactive-open="!dm"
              :resolved-gifs="resolvedGifs"
              @remove="removeSentAttachment"
              @media-load="onMediaLoad"
              @open-picture="(att) => actions.openPicture(state.currentRoomId, m.id, m.sender, att)"
            />
            <div v-if="chips(m).length || pickerFor === m.id" class="cm-reactions">
              <button v-for="c in chips(m)" :key="c.emoji" class="cm-chip" :class="{ mine: c.mine }"
                      :title="c.names.join(', ')" @click="actions.toggleReaction(m.id, c.emoji)">
                {{ c.emoji }} <span class="n">{{ c.count }}</span>
              </button>
            </div>
          </div>
          <div v-if="!m.id.startsWith('local-')" class="cm-reactwrap">
            <button type="button" class="cm-react-btn" title="Reply" aria-label="Reply" @click.stop="startReply(m)">↩</button>
            <button type="button" class="cm-react-btn" title="Add reaction" aria-label="Add reaction" @click.stop="togglePicker(m.id)">☺+</button>
            <div v-if="pickerFor === m.id" class="cm-react-pop">
              <button v-for="e in PALETTE" :key="e" class="cm-react-opt" @click.stop="pick(m.id, e)">{{ e }}</button>
            </div>
          </div>
        </div>
      </template>
    </div>

    <div v-if="!nearBottom || unreadBelow > 0" class="cm-jump-wrap">
      <button type="button" class="cm-jump-btn" @click="jumpToNewest">
        ↓ {{ unreadBelow > 0 ? `${unreadBelow} new · Jump to newest` : 'Jump to newest' }}
      </button>
    </div>

    <div class="cm-typing" :class="{ on: !!typingLabel }">
      <span v-if="typingLabel"><span class="cm-typing-dots"><i></i><i></i><i></i></span>{{ typingLabel }}</span>
    </div>

    <div v-if="!dm && state.filesEnabled && !state.filesAvailable" class="cm-att-banner warn">
      Files aren&rsquo;t available right now. Messages still work.
    </div>
    <div v-if="expiredNotice" class="cm-att-banner err" role="alert">
      <span>{{ expiredNotice }}</span>
      <button type="button" class="cm-att-x" aria-label="Dismiss" @click="dismissExpiredNotice">✕</button>
    </div>
    <div v-if="uploadError" class="cm-att-banner err" role="alert">
      <span>{{ uploadError }}</span>
      <button type="button" class="cm-att-x" aria-label="Dismiss" @click="uploadError = ''">✕</button>
    </div>
    <div v-for="(w, idx) in uploadWarnings" :key="idx" class="cm-att-banner warn">
      <span>{{ w }}</span>
      <button type="button" class="cm-att-x" aria-label="Dismiss" @click="dismissWarning(idx)">✕</button>
    </div>
    <div v-for="f in failedUploads" :key="f.id" class="cm-att-banner err" role="alert">
      <span class="cm-att-fail-text"><strong>{{ f.prepared.file.name }}:</strong> {{ f.message }}</span>
      <span class="cm-att-fail-acts">
        <button type="button" class="cm-att-act" :disabled="uploading" @click="retryFailedUpload(f.id)">Try again</button>
        <button type="button" class="cm-att-x" :aria-label="`Dismiss ${f.prepared.file.name}`" @click="dismissFailedUpload(f.id)">✕</button>
      </span>
    </div>
    <div v-if="pendingAtts.length || uploading" class="cm-att-pending">
      <span v-if="uploading" class="cm-att-chip">Uploading…</span>
      <span v-for="a in pendingAtts" :key="a.id" class="cm-att-chip">
        <img v-if="a.kind === 'image' && (a.thumbUrl || a.url)" :src="a.thumbUrl || a.url" class="cm-att-mini" alt="" />
        <span class="cm-att-chip-name">{{ a.name }}</span>
        <span v-if="pendingMeta[a.id]?.shrunk" class="cm-att-tag" :title="`${formatShortBytes(pendingMeta[a.id].originalSize)} to ${formatShortBytes(pendingMeta[a.id].finalSize)}`">
          sent smaller
        </span>
        <button
          v-if="pendingMeta[a.id]?.shrunk && pendingMeta[a.id]?.originalFile"
          type="button"
          class="cm-att-orig"
          :disabled="uploading"
          @click="sendOriginalPending(a.id)"
        >
          Send original
        </button>
        <span v-else-if="pendingMeta[a.id]?.convertedFromHeic" class="cm-att-tag">JPEG</span>
        <button type="button" class="cm-att-x" :aria-label="`Remove ${a.name}`" @click="removePending(a.id)">✕</button>
      </span>
    </div>
    <div v-if="replyTarget" class="cm-reply-bar" role="status">
      <div class="cm-reply-bar-txt">
        <span class="cm-reply-bar-who">Replying to {{ replyTarget.sender }}<template v-if="replyTarget.num"> #{{ replyTarget.num }}</template></span>
        <span class="cm-reply-bar-quote">{{ replyTarget.quote }}</span>
      </div>
      <button type="button" class="cm-notice-dismiss" aria-label="Cancel reply" @click="actions.clearReplyTarget()">✕</button>
    </div>

    <form class="cm-composer" @submit.prevent="submit">
      <div v-if="acItems.length" class="cm-ac">
        <button v-for="(it, i) in acItems" :key="it.key" type="button" class="cm-ac-item" :class="{ sel: i === acIndex }"
                @mousedown.prevent="acComplete(i)">
          <span class="l">{{ it.label }}</span>
          <span v-if="it.hint" class="hint">{{ it.hint }}</span>
          <span v-if="it.help" class="help">{{ it.help }}</span>
        </button>
      </div>
      <input v-if="!dm && state.filesEnabled" ref="fileInput" type="file" multiple class="cm-sr-only"
             accept="image/jpeg,image/png,image/gif,.pdf,.txt,.md,.csv,.json,.zip,.docx,.xlsx,.pptx"
             @change="onFileChange" />
      <button v-if="narrowCol" ref="plusBtnRef" type="button" class="cm-plus-btn"
              aria-haspopup="menu" :aria-expanded="plusOpen"
              title="Add photo, GIF, or emoji" aria-label="Add photo, GIF, or emoji"
              @mousedown.prevent @click="togglePlusMenu">+</button>
      <div v-if="plusOpen" ref="plusMenuRef" class="cm-plus-menu" role="menu" aria-label="Add to message">
        <button v-if="canAttach && state.filesAvailable" type="button" class="cm-plus-item" role="menuitem"
                :disabled="uploading" @click="pickMenuFile">
          Photo or file
        </button>
        <button v-if="canGif" type="button" class="cm-plus-item" role="menuitem" @click="pickMenuGif">
          GIF
        </button>
        <button type="button" class="cm-plus-item" role="menuitem" @click="pickMenuEmoji">
          Emoji
        </button>
      </div>
      <button v-if="canAttach" type="button" class="cm-attach-btn" :disabled="!state.filesAvailable || uploading"
              title="Add pictures or files" aria-label="Add pictures or files" @click="openFilePicker">+</button>
      <GifPicker
        v-if="canGif"
        ref="gifPickerRef"
        :api-key="state.giphy.apiKey || ''"
        :rating="state.giphy.rating"
        :tap-to-load="tapToLoadGifs"
        @select="onGifSelect"
      />
      <EmojiPicker
        ref="emojiPickerRef"
        placement="up"
        :server-id="dm ? '' : state.currentServerId"
        button-label="Insert emoji"
        button-title="Emoji"
        dialog-label="Insert emoji"
        @select="onEmojiSelect"
        @closed="restoreSelection(true)"
      />
      <textarea ref="taRef" v-model="text" class="cm-input" rows="1" :placeholder="placeholder"
                @keydown="onKeydown" @input="updateToken(); resizeComposer(); notifyTyping()" @click="updateToken" @keyup.left="updateToken" @keyup.right="updateToken" />
      <button type="submit" class="cm-send" :disabled="uploading || verifyingSend">{{ verifyingSend ? 'Checking…' : 'Send' }}</button>
    </form>
  </section>
</template>
