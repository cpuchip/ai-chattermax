<script setup lang="ts">
import { ref, reactive, computed, watch, nextTick, onMounted, onUnmounted, provide } from 'vue'
import { state, actions, upsertCard, LIVE_MESSAGE_LIMIT, OFFLINE_SEND_NOTICE, isDMVisibleToUser } from '../store'
import { api, makeIdempotencyKey, type Attachment, type CardView, type Message, type Notification, type PictureSpotRef, type RoomUsage, type TaskView } from '../api'
import { messageCallsMe, renderMarkdown } from '../lib/markdown'
import { dayLabelForMessage } from '../lib/dayDivider'
import { LruCache } from '../lib/lruCache'
import { isElementUncovered, isUserAttending, subscribeAttention } from '../lib/attention'
import { useScripturePanel } from '../composables/useScripturePanel'
import { useCharacterPanel } from '../composables/useCharacterPanel'
import { getTapToLoadGifs, lookupGiphyByIds, type GifSelection, type ResolvedGif } from '../lib/giphy'
import EmojiPicker from './EmojiPicker.vue'
import GifPicker from './GifPicker.vue'
import MakeTaskModal from './MakeTaskModal.vue'
import RoomMessageFeed, { type RoomFeedItem } from './RoomMessageFeed.vue'
import SceneRoomView from './SceneRoomView.vue'
import CallButton from './call/CallButton.vue'
import VoiceBanner from './VoiceBanner.vue'
import { isInCall } from '../lib/callSession'
import {
  voiceState,
  beginVoiceHold,
  endVoiceHold,
  cancelVoiceHold,
  clearSuggestions,
  stopCountdown,
  isVoiceHolding,
  registerVoiceComposer,
} from '../lib/voiceSession'
import { defaultRoomScene } from '../lib/sceneDefaults'
import { insertAtCursor } from '../lib/emoji'
import { applyAnimatedEmojiToHTML, parseEmojiOnlyMessage, useStillEmoji } from '../lib/animatedEmoji'
import {
  applyCustomEmojiToHTML,
  customEmojiIdMapForServer,
  customEmojiMapForServer,
  customEmojiVersion,
  loadCustomEmoji,
  parseCustomEmojiReactionId,
  parseStandaloneMixedEmoji,
  type StandaloneEmojiToken,
} from '../lib/customEmoji'
import { formatShortBytes, preparePhotoForUpload, uploadErrorMessage, type PreparedPhoto } from '../lib/photoPrep'
import { safeAvatarUrl } from '../lib/avatar'

const { openDirect, state: scripturePanelState } = useScripturePanel()
const { state: characterPanelState } = useCharacterPanel()
const copyTimers = new WeakMap<HTMLButtonElement, number>()
const brokenAvatars = reactive<Record<string, boolean>>({})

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
watch(
  () => state.composerSyncSeq,
  () => {
    const id = activeChannelId.value
    if (!id || isComposing.value) return
    const storeVal = state.drafts[id] ?? ''
    if (text.value !== storeVal) text.value = storeVal
    if (taRef.value && taRef.value.value !== storeVal) {
      taRef.value.value = storeVal
    }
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
  if (id) {
    text.value = state.drafts[id] ?? ''
    if (taRef.value && taRef.value.value !== text.value) {
      taRef.value.value = text.value
    }
  }
  nextTick(resizeComposer)
  focusComposerAtEnd()
}
watch(() => [state.pendingComposerFocus, state.composerSyncSeq], consumePendingFocus)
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
const customEmojiIdMap = computed(() => customEmojiIdMapForServer(state.currentServerId))
watch(
  () => [state.currentServerId, state.filesEnabled] as const,
  ([svId, enabled]) => {
    if (svId && enabled) void loadCustomEmoji(svId)
  },
  { immediate: true },
)
// Memoize parsed jumbo tokens and rendered message HTML across renders.
// Evicts only the oldest entry at capacity instead of clearing all entries.
const MAX_RENDER_CACHE = 500
let renderedHtmlCache = new LruCache<string, string>(MAX_RENDER_CACHE)
let jumboCache = new LruCache<string, StandaloneEmojiToken[] | null>(MAX_RENDER_CACHE)
let renderCacheEpoch = ''

function syncRenderCaches() {
  const epoch = `${state.currentServerId}|${dm.value ? 1 : 0}|${customEmojiVersion.value}|${useStillEmoji.value ? 1 : 0}|${state.me?.displayName ?? ''}`
  if (epoch !== renderCacheEpoch) {
    renderCacheEpoch = epoch
    renderedHtmlCache = new LruCache(MAX_RENDER_CACHE)
    jumboCache = new LruCache(MAX_RENDER_CACHE)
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
  jumboCache.set(body, parsed)
  return parsed
}

const mentionNotifMsgIds = computed(() => {
  const set = new Set<string>()
  for (const n of state.notifications) {
    if (n.kind === 'mention' && n.messageId) set.add(n.messageId)
  }
  return set
})

const roomNotifMode = computed<'called' | 'silent'>(() => (state.currentRoomId ? actions.roomNotifMode(state.currentRoomId) : 'called'))
const roomNotifSummary = computed(() => (state.currentRoomId ? actions.roomNotifSummary(state.currentRoomId) : ''))
const notifBusy = ref(false)
const notifError = ref('')
watch(() => [state.currentRoomId, state.roomNotifOpen] as const, () => { notifError.value = '' })

async function chooseRoomNotif(mode: 'called' | 'silent') {
  if (!state.currentRoomId || notifBusy.value) return
  notifBusy.value = true
  notifError.value = ''
  try {
    await actions.setRoomNotifPref(state.currentRoomId, mode)
  } catch (e) {
    notifError.value = (e as Error).message || 'Could not save notification setting.'
  } finally {
    notifBusy.value = false
  }
}

function isCallsMe(m: Message): boolean {
  if (dm.value) return false
  return messageCallsMe(m, state.me?.id ?? '', mentionNotifMsgIds.value)
}

function renderMessageBodyForRow(m: Message, callsMe: boolean): string {
  syncRenderCaches()
  const key = `${callsMe ? '1' : '0'}\0${m.body}`
  const cached = renderedHtmlCache.get(key)
  if (cached !== undefined) return cached
  const html = renderMarkdown(m.body, { callsMe, meName: state.me?.displayName })
  const withCustom = dm.value || customEmojiMap.value.size === 0
    ? html
    : applyCustomEmojiToHTML(html, customEmojiMap.value, useStillEmoji.value)
  const out = applyAnimatedEmojiToHTML(withCustom, useStillEmoji.value)
  renderedHtmlCache.set(key, out)
  return out
}

const failedJumboUrls = ref<Record<string, boolean>>({})
watch(customEmojiVersion, () => { failedJumboUrls.value = {} })

function markFailedCustomUrl(url: string) {
  if (url) failedJumboUrls.value = { ...failedJumboUrls.value, [url]: true }
}

// Fall back cleanly to plain :name: text if a custom emoji image fails to load
// (e.g. removed between list fetch and render).
function onEmojiImgError(ev: Event) {
  const target = ev.target
  if (!(target instanceof HTMLImageElement)) return
  if (target.classList.contains('cm-custom-emoji-jumbo')) {
    markFailedCustomUrl(target.getAttribute('src') || '')
    return
  }
  if (
    !target.classList.contains('cm-custom-emoji-inline') &&
    !target.classList.contains('cm-anim-emoji-inline')
  ) return
  const label = target.alt || ''
  if (label && target.parentNode) {
    target.parentNode.replaceChild(document.createTextNode(label), target)
  }
}
const STOP_FAILED_MSG = 'The agents are NOT stopped. Try again.'
const isPhoneViewport = ref(false)
let phoneViewportMql: MediaQueryList | null = null
function updatePhoneViewport() {
  if (typeof window === 'undefined') {
    isPhoneViewport.value = false
    return
  }
  isPhoneViewport.value = typeof window.matchMedia === 'function'
    ? window.matchMedia('(max-width: 820px)').matches
    : window.innerWidth <= 820
}
onMounted(() => {
  updatePhoneViewport()
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    phoneViewportMql = window.matchMedia('(max-width: 820px)')
    phoneViewportMql.addEventListener?.('change', updatePhoneViewport)
  }
})
onUnmounted(() => {
  phoneViewportMql?.removeEventListener?.('change', updatePhoneViewport)
  phoneViewportMql = null
})

const dm = computed(() => actions.currentDM())
const room = computed(() => actions.currentRoom())
const showSceneRoom = computed(() =>
  Boolean(!dm.value && room.value?.hasScene && state.roomViewMode[room.value.id] !== 'chat'),
)
const sceneSetupBusy = ref(false)
const setupSceneConfirmOpen = computed(() =>
  Boolean(!dm.value && room.value && !room.value.hasScene && isRoomAdmin.value && state.ui.setupSceneConfirmRoomId === room.value.id),
)
const hideSetupBtnInHeader = computed(() =>
  isPhoneViewport.value && (workBusy.value || isWorkingStopped.value || isWorkingRoom.value),
)
function requestSetupRoomScene() {
  if (!room.value || room.value.hasScene || sceneSetupBusy.value) return
  state.ui.setupSceneConfirmRoomId = room.value.id
}
function cancelSetupRoomScene() {
  state.ui.setupSceneConfirmRoomId = ''
}
async function confirmSetupRoomScene() {
  if (!room.value || sceneSetupBusy.value) return
  const rid = room.value.id
  sceneSetupBusy.value = true
  try {
    await actions.saveRoomScene(rid, defaultRoomScene())
    state.ui.setupSceneConfirmRoomId = ''
    state.sendError = ''
  } catch (err) {
    state.ui.setupSceneConfirmRoomId = ''
    state.sendError = (err as Error).message || 'Could not set up room scene'
  } finally {
    sceneSetupBusy.value = false
  }
}
watch(() => room.value?.hasScene, (hasScene) => {
  if (hasScene && room.value && state.ui.setupSceneConfirmRoomId === room.value.id) {
    state.ui.setupSceneConfirmRoomId = ''
  }
})
const activeCh = computed(() => state.currentDMId || state.currentRoomId)
const messages = computed(() => state.messages[activeCh.value] ?? [])
const roomTasks = computed<TaskView[]>(() => (dm.value || !state.currentRoomId ? [] : (state.tasks[state.currentRoomId] ?? [])))
const roomCards = computed<CardView[]>(() => (dm.value || !state.currentRoomId ? [] : (state.cards[state.currentRoomId] ?? [])))
function openAboutCard(card: { id: string; title: string }) {
  if (!card?.id) return
  const escaped = typeof CSS !== 'undefined' && typeof CSS.escape === 'function' ? CSS.escape(card.id) : card.id
  const el = scroller.value?.querySelector<HTMLElement>(`.cm-card-slot[data-card-id="${escaped}"]`)
  if (el) {
    if (typeof el.scrollIntoView === 'function') el.scrollIntoView({ behavior: 'smooth', block: 'center' })
    el.classList.add('cm-card-flash')
    setTimeout(() => el.classList.remove('cm-card-flash'), 1600)
    return
  }
  actions.openCardById(card.id)
}

function onRoomCardUpdated(card?: CardView) {
  if (!card) return
  const rid = card.roomId || state.currentRoomId
  if (rid) upsertCard(rid, card)
}
watch(
  [() => state.openFocusCardId, roomCards],
  ([cid]) => {
    if (!cid || dm.value || state.ui.view !== 'chat') return
    if (!roomCards.value.some((c) => c.id === cid)) return
    state.openFocusCardId = ''
    nextTick(() => {
      const el = scroller.value?.querySelector(`[data-card-id="${CSS.escape(cid)}"]`) as HTMLElement | null
      const reduced = typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
      el?.scrollIntoView?.({ behavior: reduced ? 'auto' : 'smooth', block: 'center' })
    })
  },
  { immediate: true },
)
const knownMessageNums = new LruCache<string, number>(2000)
const messageNumById = computed(() => {
  const map = new Map<string, number>()
  for (const m of messages.value) {
    if (m.num) {
      map.set(m.id, m.num)
      knownMessageNums.set(m.id, m.num)
    }
  }
  for (const t of roomTasks.value) {
    if (t.sourceMessageId && !map.has(t.sourceMessageId)) {
      const seen = knownMessageNums.get(t.sourceMessageId)
      if (seen !== undefined) map.set(t.sourceMessageId, seen)
    }
  }
  return map
})

const EMPTY_TASKS: TaskView[] = []
const isDm = computed(() => Boolean(dm.value))
const hasAnyFeedItems = computed(() => Boolean(messages.value.length || roomTasks.value.length || roomCards.value.length))
const giphyKey = computed(() => (state.giphy.enabled ? (state.giphy.apiKey || '') : ''))

const attachedTasksByMsgId = computed(() => {
  const map = new Map<string, TaskView[]>()
  for (const t of roomTasks.value) {
    if (!t.sourceMessageId) continue
    const arr = map.get(t.sourceMessageId)
    if (arr) arr.push(t)
    else map.set(t.sourceMessageId, [t])
  }
  for (const arr of map.values()) {
    arr.sort((a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt))
  }
  return map
})

const feedItems = computed<RoomFeedItem[]>(() => {
  const msgs = messages.value
  const now = new Date()
  if (dm.value || (!roomTasks.value.length && !roomCards.value.length)) {
    return msgs.map((m, idx) => {
      const callsMe = isCallsMe(m)
      return {
        kind: 'message',
        key: m.id,
        message: m,
        grouped: isGroupedWithPrev(idx),
        callsMe,
        dayLabel: dayLabelForMessage(m.ts, idx > 0 ? msgs[idx - 1].ts : undefined, now),
        attachedTasks: EMPTY_TASKS,
      }
    })
  }
  const msgIdSet = new Set(msgs.map((m) => m.id))
  const attached = attachedTasksByMsgId.value
  const unanchored: Array<{ at: number; item: RoomFeedItem }> = []
  for (const t of roomTasks.value) {
    if (!t.sourceMessageId || !msgIdSet.has(t.sourceMessageId)) {
      unanchored.push({ at: Date.parse(t.createdAt) || 0, item: { kind: 'task', key: `task-${t.id}`, task: t } })
    }
  }
  for (const c of roomCards.value) {
    unanchored.push({ at: Date.parse(c.createdAt) || 0, item: { kind: 'card', key: `card-${c.id}`, card: c } })
  }
  unanchored.sort((a, b) => a.at - b.at)

  const out: RoomFeedItem[] = []
  let ui = 0
  let prevWasCardOrTask = false
  for (let idx = 0; idx < msgs.length; idx++) {
    const m = msgs[idx]
    const mTime = Date.parse(m.ts)
    while (ui < unanchored.length && unanchored[ui].at <= mTime) {
      out.push(unanchored[ui++].item)
      prevWasCardOrTask = true
    }
    const att = attached.get(m.id) ?? EMPTY_TASKS
    out.push({
      kind: 'message',
      key: m.id,
      message: m,
      grouped: !prevWasCardOrTask && isGroupedWithPrev(idx),
      callsMe: isCallsMe(m),
      dayLabel: dayLabelForMessage(m.ts, idx > 0 ? msgs[idx - 1].ts : undefined, now),
      attachedTasks: att,
    })
    prevWasCardOrTask = att.length > 0
  }
  while (ui < unanchored.length) {
    out.push(unanchored[ui++].item)
  }
  return out
})

function onFeedOpenPictureSpot(spot: PictureSpotRef) {
  actions.openPictureByAttachmentId(activeCh.value, spot.attachmentId, spot.noteId, spot.removed)
}
function onFeedOpenPicture(m: Message, att: Attachment) {
  actions.openPicture(state.currentRoomId, m.id, m.sender, att)
}
function onFeedUpdateEditDraft(value: string) {
  editDraft.value = value
}
function onFeedPutBackUnsent(id: string) {
  actions.putBackUnsent(id)
}
function onFeedToggleReaction(msgId: string, emoji: string, customName?: string) {
  actions.toggleReaction(msgId, emoji, customName)
}
function onFeedOpenThread(m: Message) {
  actions.openThread(activeCh.value, m)
}
function onFeedAvatarError(url: string) {
  brokenAvatars[url] = true
}

const replyTarget = computed(() => state.replyTarget && state.replyTarget.channel === activeCh.value ? state.replyTarget : null)
const placeholder = computed(() => dm.value ? `Message ${dm.value.otherName}` : `Message #${room.value?.name ?? ''}`)

function startReply(m: typeof messages.value[number]) {
  actions.setReplyTarget(m)
  nextTick(() => taRef.value?.focus())
}
function scrollToMsg(id: string) {
  const el = scroller.value?.querySelector(`[data-msg-id="${CSS.escape(id)}"]`) as HTMLElement | null
  if (el) {
    el.scrollIntoView({ behavior: 'smooth', block: 'center' })
    el.classList.add('cm-flash')
    setTimeout(() => el.classList.remove('cm-flash'), 1600)
    return
  }
  if (activeCh.value) {
    void actions.jumpToMessage(activeCh.value, !!dm.value, id)
  }
}

// Message actions: edit, delete, pins, and message permalinks.
const menuFor = ref('')
const sheetMsg = ref<Message | null>(null)
const makeTaskSource = ref<Message | null>(null)
const highlightTaskId = ref('')
let highlightTaskTimer: ReturnType<typeof setTimeout> | undefined
const editingMsgId = ref('')
const editDraft = ref('')
const editSaving = ref(false)
const editError = ref('')
const copiedLinkMsgId = ref('')
let copiedLinkTimer: ReturnType<typeof setTimeout> | undefined

const roomPins = computed(() => (dm.value ? [] : (state.pins[state.currentRoomId] ?? [])))
const pinnedIdSet = computed(() => new Set(roomPins.value.map((p) => p.messageId)))
const viewingOlder = computed(() => Boolean(activeCh.value && state.viewingAround[activeCh.value]))

function canEditMessage(m: typeof messages.value[number]): boolean {
  return Boolean(
    state.me &&
    !m.id.startsWith('local-') &&
    !m.deletedAt &&
    m.senderKind !== 'system' &&
    m.senderId === state.me.id,
  )
}

function canDeleteMessage(m: typeof messages.value[number]): boolean {
  if (!state.me || m.id.startsWith('local-') || m.deletedAt) return false
  if (m.senderId === state.me.id && m.senderKind !== 'system') return true
  return !dm.value && isServerOwner.value
}

function toggleMoreMenu(messageId: string) {
  pickerFor.value = ''
  menuFor.value = menuFor.value === messageId ? '' : messageId
}

function isGroupedWithPrev(idx: number): boolean {
  if (idx <= 0) return false
  const list = messages.value
  const cur = list[idx]
  const prev = list[idx - 1]
  if (!cur || !prev) return false
  if (cur.systemNotice || prev.systemNotice || cur.senderKind === 'system' || prev.senderKind === 'system') return false
  if (cur.replyTo) return false
  if (firstUnreadId.value === cur.id) return false
  if (isCallsMe(cur)) return false
  if (cur.senderId !== prev.senderId || cur.senderKind !== prev.senderKind) return false
  const tCur = Date.parse(cur.ts)
  const tPrev = Date.parse(prev.ts)
  if (!Number.isFinite(tCur) || !Number.isFinite(tPrev)) return false
  if (Math.abs(tCur - tPrev) > 5 * 60 * 1000) return false
  const dCur = new Date(tCur)
  const dPrev = new Date(tPrev)
  return (
    dCur.getFullYear() === dPrev.getFullYear() &&
    dCur.getMonth() === dPrev.getMonth() &&
    dCur.getDate() === dPrev.getDate()
  )
}

function isLongAgentText(m: Message): boolean {
  return m.senderKind === 'persona' && (m.body?.length ?? 0) > 120
}

function openMsgSheet(m: Message) {
  if (m.id.startsWith('local-') || m.deletedAt) return
  pickerFor.value = ''
  menuFor.value = ''
  sheetMsg.value = m
}

function closeMsgSheet() {
  sheetMsg.value = null
}

function onMessageTap(e: MouseEvent, m: Message) {
  if (typeof window === 'undefined' || window.innerWidth >= 760) return
  if (m.id.startsWith('local-') || m.deletedAt || editingMsgId.value === m.id) return
  const sel = window.getSelection?.()?.toString()?.trim()
  if (sel) return
  const target = e.target as HTMLElement | null
  if (target?.closest('a, button, input, textarea, select, video, audio, .cm-quote, .cm-spot-tag, .cm-thread-line, .cm-reactions, .cm-attachments, .cm-edit-box')) {
    return
  }
  const closestImg = target?.closest('img')
  if (
    closestImg &&
    !closestImg.classList.contains('cm-custom-emoji-inline') &&
    !closestImg.classList.contains('cm-custom-emoji-jumbo') &&
    !closestImg.classList.contains('cm-anim-emoji') &&
    !closestImg.classList.contains('cm-anim-emoji-inline')
  ) {
    return
  }
  openMsgSheet(m)
}

function sheetAction(fn: (m: Message) => void) {
  const target = sheetMsg.value
  if (!target) return
  fn(target)
  closeMsgSheet()
}

function openMakeTask(m: Message | null) {
  if (!m || dm.value || !state.me || m.id.startsWith('local-') || m.deletedAt) return
  menuFor.value = ''
  pickerFor.value = ''
  sheetMsg.value = null
  makeTaskSource.value = m
}

function onTaskCreated(task: TaskView) {
  highlightTaskId.value = task.id
  if (highlightTaskTimer) clearTimeout(highlightTaskTimer)
  highlightTaskTimer = setTimeout(() => {
    if (highlightTaskId.value === task.id) highlightTaskId.value = ''
  }, 2200)
  nextTick(() => {
    const el = scroller.value?.querySelector(`[data-task-id="${CSS.escape(task.id)}"]`) as HTMLElement | null
    const reduced = typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
    el?.scrollIntoView?.({ behavior: reduced ? 'auto' : 'smooth', block: 'center' })
  })
}

const lastAttemptedEdit = ref<{ id: string; body: string } | null>(null)
const editExpectedEditedAt = ref('')
const editConflict = ref<{ latestBody: string; latestEditedAt: string } | null>(null)

function startEdit(m: typeof messages.value[number]) {
  if (!canEditMessage(m)) return
  menuFor.value = ''
  pickerFor.value = ''
  editingMsgId.value = m.id
  editDraft.value = m.body
  editError.value = ''
  editExpectedEditedAt.value = m.editedAt ?? ''
  editConflict.value = null
  lastAttemptedEdit.value = null
  nextTick(() => {
    const el = scroller.value?.querySelector(`[data-msg-id="${CSS.escape(m.id)}"] textarea.cm-edit-input`) as HTMLTextAreaElement | null
    if (el) {
      el.focus()
      const end = el.value.length
      el.setSelectionRange?.(end, end)
    }
  })
}

function cancelEdit() {
  editingMsgId.value = ''
  editDraft.value = ''
  editError.value = ''
  editSaving.value = false
  showEditChecking.value = false
  editExpectedEditedAt.value = ''
  editConflict.value = null
  lastAttemptedEdit.value = null
}

watch(
  () => {
    if (!editingMsgId.value) return null
    const live = messages.value.find((x) => x.id === editingMsgId.value)
    return live ? { id: live.id, body: live.body, editedAt: live.editedAt, deletedAt: live.deletedAt } : null
  },
  (live) => {
    if (!editingMsgId.value || !live) return
    if (live.deletedAt) {
      cancelEdit()
      return
    }
    const attempted = lastAttemptedEdit.value
    if (attempted && attempted.id === live.id && live.body.trim() === attempted.body) {
      if (editDraft.value.trim() === attempted.body) {
        cancelEdit()
      } else {
        editExpectedEditedAt.value = live.editedAt ?? ''
        editConflict.value = null
        editError.value = ''
        lastAttemptedEdit.value = null
      }
    }
  },
)

const showEditChecking = ref(false)

async function saveEdit(m: typeof messages.value[number]) {
  const ch = activeCh.value
  if (!ch || editSaving.value) return
  const next = editDraft.value.trim()
  if (!next) {
    editError.value = 'Message text cannot be empty.'
    return
  }
  if (!state.connected) {
    editError.value = OFFLINE_SEND_NOTICE
    return
  }
  editSaving.value = true
  editError.value = ''
  lastAttemptedEdit.value = { id: m.id, body: next }
  if (actions.isCheckingLiveness()) {
    const expectedMsgId = editingMsgId.value
    const labelTimer = setTimeout(() => {
      if (editSaving.value) showEditChecking.value = true
    }, 300)
    const ok = await actions.waitForLiveness()
    clearTimeout(labelTimer)
    showEditChecking.value = false
    if (editingMsgId.value !== expectedMsgId || activeCh.value !== ch) {
      editSaving.value = false
      return
    }
    if (!ok) {
      editSaving.value = false
      editError.value = OFFLINE_SEND_NOTICE
      return
    }
  }
  try {
    await actions.editMessage(ch, !!dm.value, m.id, editDraft.value, editExpectedEditedAt.value)
    cancelEdit()
  } catch (e: unknown) {
    const apiErr = e as { status?: number; data?: { code?: string; message?: Message } }
    if (apiErr?.status === 409 && apiErr.data?.code === 'edit_conflict' && apiErr.data.message) {
      const latest = apiErr.data.message
      editConflict.value = {
        latestBody: latest.body,
        latestEditedAt: latest.editedAt ?? '',
      }
      editError.value = ''
      editSaving.value = false
      lastAttemptedEdit.value = null
      return
    }
    const live = messages.value.find((x) => x.id === m.id)
    if (live && live.deletedAt) {
      cancelEdit()
      return
    }
    if (live && live.body.trim() === next) {
      if (editDraft.value.trim() === next) {
        cancelEdit()
      } else {
        editExpectedEditedAt.value = live.editedAt ?? ''
        editConflict.value = null
        editError.value = ''
        editSaving.value = false
        lastAttemptedEdit.value = null
      }
      return
    }
    editError.value = e instanceof Error ? e.message : 'Could not save edit.'
    editSaving.value = false
  }
}

async function saveEditAnyway(m: typeof messages.value[number]) {
  if (!editConflict.value || editSaving.value || !editDraft.value.trim()) return
  editExpectedEditedAt.value = editConflict.value.latestEditedAt
  editConflict.value = null
  await saveEdit(m)
}

function keepNewerEdit() {
  cancelEdit()
}

function onEditKeydown(e: KeyboardEvent, m: typeof messages.value[number]) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    cancelEdit()
    return
  }
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault()
    if (editConflict.value) return
    void saveEdit(m)
  }
}

const deletingIds = new Set<string>()

async function deleteMessageAction(m: typeof messages.value[number]) {
  const ch = activeCh.value
  menuFor.value = ''
  if (!ch || !canDeleteMessage(m) || deletingIds.has(m.id)) return
  if (!state.connected) {
    state.sendError = OFFLINE_SEND_NOTICE
    return
  }
  if (!confirm('Delete this message? Its text, pictures, and notes will be emptied everywhere.')) return
  deletingIds.add(m.id)
  try {
    await actions.deleteMessage(ch, !!dm.value, m.id)
    if (editingMsgId.value === m.id) cancelEdit()
  } catch (e: unknown) {
    const live = messages.value.find((x) => x.id === m.id)
    if (!live || live.deletedAt) {
      if (editingMsgId.value === m.id) cancelEdit()
      return
    }
    state.sendError = e instanceof Error ? e.message : 'Could not delete message.'
  } finally {
    deletingIds.delete(m.id)
  }
}

async function togglePinAction(m: typeof messages.value[number]) {
  menuFor.value = ''
  if (dm.value || !state.currentRoomId || m.deletedAt) return
  try {
    if (pinnedIdSet.value.has(m.id)) {
      await actions.unpinMessage(state.currentRoomId, m.id)
    } else {
      await actions.pinMessage(state.currentRoomId, m.id)
    }
  } catch (e: unknown) {
    state.sendError = e instanceof Error ? e.message : 'Could not update pin.'
  }
}

async function copyMessageLink(m: typeof messages.value[number]) {
  menuFor.value = ''
  const ch = activeCh.value
  if (!ch || m.id.startsWith('local-')) return
  const origin = typeof location !== 'undefined' ? location.origin : ''
  const param = dm.value ? `dm=${encodeURIComponent(ch)}` : `room=${encodeURIComponent(ch)}`
  const url = `${origin}/?${param}&msg=${encodeURIComponent(m.id)}`
  const ok = await copyTextToClipboard(url)
  if (ok) {
    copiedLinkMsgId.value = m.id
    if (copiedLinkTimer) clearTimeout(copiedLinkTimer)
    copiedLinkTimer = setTimeout(() => { copiedLinkMsgId.value = '' }, 2000)
  } else {
    state.sendError = 'Could not copy message link.'
  }
}

async function jumpToPin(messageId: string) {
  if (!state.currentRoomId) return
  if (narrowCol.value) actions.closePinsPanel()
  await actions.jumpToMessage(state.currentRoomId, false, messageId)
}

async function unpinFromDrawer(messageId: string) {
  if (!state.currentRoomId) return
  try {
    await actions.unpinMessage(state.currentRoomId, messageId)
  } catch (e: unknown) {
    state.sendError = e instanceof Error ? e.message : 'Could not unpin message.'
  }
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
const isRoomAdmin = computed(() => {
  if (isServerOwner.value) return true
  if (!state.me) return false
  const m = state.registry.find((x) => x.userId === state.me!.id)
  return m?.role === 'owner' || m?.role === 'admin'
})
const isWorkingRoom = computed(() => !dm.value && room.value?.roomKind === 'working')
const isWorkingStopped = computed(() => !dm.value && !!room.value?.workingPaused)
const isPeopleOnlyRoom = computed(() => !dm.value && !!room.value?.peopleOnly)
const peopleOnlyOpen = ref(false)
const peopleOnlyAgents = computed(() => {
  if (dm.value || !state.currentRoomId) return []
  const rid = state.currentRoomId
  const byId = new Map<string, { id: string; slug: string; displayName: string }>()
  for (const p of state.personas) {
    if (p.roomIds?.includes(rid)) {
      byId.set(p.id, { id: p.id, slug: p.slug, displayName: p.displayName })
    }
  }
  for (const p of state.roster[rid] ?? []) {
    if (p.kind === 'persona' && p.id && !byId.has(p.id)) {
      byId.set(p.id, { id: p.id, slug: '', displayName: p.name })
    }
  }
  return [...byId.values()]
})
const peopleOnlyLabel = computed(() => {
  const n = peopleOnlyAgents.value.length
  if (n === 0) return 'Only people here.'
  if (n === 1) return 'Only people write here. 1 agent can read along.'
  return `Only people write here. ${n} agents can read along.`
})
const composerAgentHints = computed(() => {
  if (dm.value || !text.value.includes('@')) return []
  const rid = state.currentRoomId
  const agents = peopleOnlyAgents.value
  const cast = state.cast[rid] ?? []
  if (!agents.length && !cast.length) return []
  const tokens = [...text.value.matchAll(/@([A-Za-z0-9._-]+)/g)].map((m) => m[1].toLowerCase())
  if (!tokens.length) return []
  const matched = new Map<string, { id: string; displayName: string }>()
  for (const a of agents) {
    const slug = a.slug.toLowerCase()
    const norm = a.displayName.toLowerCase().replace(/\s+/g, '')
    const first = a.displayName.trim().split(/\s+/)[0]?.toLowerCase() ?? ''
    if (tokens.some((t) => (slug && t === slug) || (norm && t === norm) || (first && t === first))) {
      matched.set(a.id, a)
    }
  }
  for (const sp of cast) {
    const norm = sp.displayName.toLowerCase().replace(/\s+/g, '')
    if (norm && tokens.includes(norm)) {
      const a = agents.find((x) => x.id === sp.personaId)
      if (a) matched.set(a.id, a)
    }
  }
  const hints: string[] = []
  for (const a of matched.values()) {
    const p = state.personas.find((x) => x.id === a.id)
    const grant = p?.roomGrants?.[rid]
    const rawMode = grant?.writeMode ?? 'write'
    const effMode = isPeopleOnlyRoom.value && rawMode === 'write' ? 'react' : rawMode
    const effPolicy = grant?.effectiveRespondPolicy ?? p?.respondPolicy ?? 'mentioned'
    if (effPolicy === 'passive') {
      hints.push(`${a.displayName} only looks in here when asked elsewhere.`)
    } else if (effMode === 'read') {
      hints.push(`${a.displayName} can read here but not answer.`)
    } else if (effMode === 'react') {
      hints.push(`${a.displayName} can read here and react, but not answer.`)
    }
  }
  return hints
})
watch(() => state.currentRoomId, () => { peopleOnlyOpen.value = false })
const roomStops = computed(() => room.value?.stops ?? [])
const myStop = computed(() => !!(state.me && roomStops.value.some((s) => s.userId === state.me!.id)))
const canLiftOrphanStop = computed(() => isWorkingStopped.value && !myStop.value && roomStops.value.length === 0 && isRoomAdmin.value)
const stopsOpen = ref(false)
const stopChipLabel = computed(() => {
  const list = roomStops.value
  if (!list.length) return 'Stopped'
  const first = list[0].name || 'someone'
  if (list.length === 1) return `Stopped by ${first}`
  if (list.length === 2) return `Stopped by ${first} and 1 other`
  return `Stopped by ${first} and ${list.length - 1} others`
})
const stopChipTitle = computed(() => {
  const list = roomStops.value
  if (!list.length) return 'Agents are stopped in this room.'
  if (list.length === 1) {
    const first = list[0].name || 'someone'
    return `Stopped by ${first}. Only ${first} can lift it.`
  }
  return `Stopped by ${list.map((s) => s.name || 'someone').join(', ')}. Tap to see times.`
})
const stopActionLabel = computed(() => {
  if (myStop.value) return 'Lift my stop'
  if (canLiftOrphanStop.value) return 'Resume agents'
  if (isWorkingStopped.value) return 'Stop too'
  return 'Stop agents'
})
const stopActionNextPaused = computed(() => !(myStop.value || canLiftOrphanStop.value))
const workPanelOpen = computed({
  get: () => Boolean(state.ui.workPanelOpen),
  set: (v: boolean) => { state.ui.workPanelOpen = v },
})
const workBusy = ref(false)
const workErr = ref('')
const workDuration = ref<2 | 4 | 8>(8)
const roomUsage = ref<RoomUsage | null>(null)
const usageLoading = ref(false)

function fmtUntil(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
}

async function loadUsage() {
  if (dm.value || !state.currentRoomId) { roomUsage.value = null; return }
  usageLoading.value = true
  workErr.value = ''
  try {
    roomUsage.value = await api.roomUsage(state.currentRoomId)
  } catch (e) {
    workErr.value = e instanceof Error ? e.message : String(e)
  } finally {
    usageLoading.value = false
  }
}

function toggleWorkPanel() {
  actions.toggleWorkPanel()
}

watch(workPanelOpen, (open) => {
  if (open) void loadUsage()
})

async function setRoomWork(patch: { roomKind?: 'people' | 'working'; durationHours?: number; extendHours?: number; workingPaused?: boolean; peopleOnly?: boolean }) {
  if (dm.value || !state.currentRoomId || workBusy.value) return
  workBusy.value = true
  workErr.value = ''
  try {
    await actions.updateRoomWork(state.currentRoomId, patch)
    workErr.value = ''
    if (workPanelOpen.value) void loadUsage()
  } catch (e) {
    workErr.value = patch.workingPaused === true
      ? STOP_FAILED_MSG
      : (e instanceof Error ? e.message : String(e))
  } finally {
    workBusy.value = false
  }
}

watch(myStop, (hasStop) => {
  if (hasStop && workErr.value === STOP_FAILED_MSG) {
    workErr.value = ''
  }
})

// Locked-room membership panel: view who is in a locked room, and (for server
// owners/admins who are in the room) let server members or personas in/out.
const isPrivateRoom = computed(() => !dm.value && room.value?.visibility === 'private')
const roomMemberData = computed(() => (isPrivateRoom.value && state.currentRoomId ? state.roomMembers[state.currentRoomId] : undefined))
const privateMembers = computed(() => roomMemberData.value?.members ?? [])
const privatePersonas = computed(() => roomMemberData.value?.personas ?? [])
const canManagePrivateMembers = computed(() => Boolean(isPrivateRoom.value && (roomMemberData.value?.canManage ?? isRoomAdmin.value)))
const privateMemberTotal = computed(() => privateMembers.value.length + privatePersonas.value.length)
const availablePeopleToAdd = computed(() => {
  const inRoom = new Set(privateMembers.value.map((m) => m.userId))
  return state.registry.filter((m) => !inRoom.has(m.userId))
})
const availablePersonasToAdd = computed(() => {
  const inRoom = new Set(privatePersonas.value.map((p) => p.id))
  return state.personas.filter((p) => p.status === 'active' && !inRoom.has(p.id))
})
const addMemberUserId = ref('')
const addPersonaId = ref('')
const membersBusy = ref(false)
const membersErr = ref('')
const membersMsg = ref('')
const pendingRemove = ref<{
  kind: 'member' | 'persona'
  id: string
  name: string
  isSelf: boolean
  prompt: string
  confirmLabel: string
} | null>(null)

watch(() => [state.currentRoomId, state.ui.membersPanelOpen], () => {
  pendingRemove.value = null
  membersErr.value = ''
  membersMsg.value = ''
})

watch(availablePeopleToAdd, (list) => {
  if (addMemberUserId.value && !list.some((m) => m.userId === addMemberUserId.value)) {
    addMemberUserId.value = ''
  }
})
watch(availablePersonasToAdd, (list) => {
  if (addPersonaId.value && !list.some((p) => p.id === addPersonaId.value)) {
    addPersonaId.value = ''
  }
})

function canRemovePrivateMember(m: { userId: string; role: string }): boolean {
  if (!canManagePrivateMembers.value) return false
  if (m.role === 'owner' && m.userId !== state.me?.id) return false
  if (m.role === 'owner' || m.role === 'admin') {
    const otherManagers = privateMembers.value.filter(
      (x) => x.userId !== m.userId && (x.role === 'owner' || x.role === 'admin'),
    )
    if (otherManagers.length === 0) return false
  }
  return true
}

function askRemoveRoomMember(m: { userId: string; displayName: string }) {
  if (membersBusy.value) return
  membersErr.value = ''
  membersMsg.value = ''
  const isSelf = m.userId === state.me?.id
  const ownedCount = privatePersonas.value.filter((p) => p.ownerUserId === m.userId).length
  let prompt: string
  if (isSelf) {
    if (ownedCount === 1) prompt = 'Leave this room? Your 1 agent here will also leave.'
    else if (ownedCount > 1) prompt = `Leave this room? Your ${ownedCount} agents here will also leave.`
    else prompt = 'Leave this room?'
  } else if (ownedCount === 1) {
    prompt = `Take ${m.displayName} and their 1 agent out? They can't read here any more.`
  } else if (ownedCount > 1) {
    prompt = `Take ${m.displayName} and their ${ownedCount} agents out? They can't read here any more.`
  } else {
    prompt = `Take ${m.displayName} out? They can't read here any more.`
  }
  pendingRemove.value = {
    kind: 'member',
    id: m.userId,
    name: m.displayName,
    isSelf,
    prompt,
    confirmLabel: isSelf ? 'Leave' : 'Take out',
  }
}

function askRemoveRoomPersona(p: { id: string; displayName: string }) {
  if (membersBusy.value) return
  membersErr.value = ''
  membersMsg.value = ''
  pendingRemove.value = {
    kind: 'persona',
    id: p.id,
    name: p.displayName,
    isSelf: false,
    prompt: `Take ${p.displayName} out of this room?`,
    confirmLabel: 'Take out',
  }
}

function cancelPendingRemove() {
  pendingRemove.value = null
}

async function confirmPendingRemove() {
  const req = pendingRemove.value
  if (!req || !state.currentRoomId || membersBusy.value) return
  membersBusy.value = true
  membersErr.value = ''
  membersMsg.value = ''
  try {
    if (req.kind === 'member') {
      await actions.removeRoomMember(state.currentRoomId, req.id)
      membersMsg.value = req.isSelf ? 'You left this room.' : `${req.name} removed from this room.`
    } else {
      await actions.removeRoomPersona(state.currentRoomId, req.id)
      membersMsg.value = `${req.name} removed from this room.`
    }
    pendingRemove.value = null
  } catch (e) {
    membersErr.value = e instanceof Error ? e.message : String(e)
  } finally {
    membersBusy.value = false
  }
}

async function addSelectedRoomMember() {
  if (!state.currentRoomId || !addMemberUserId.value || membersBusy.value) return
  membersBusy.value = true
  membersErr.value = ''
  membersMsg.value = ''
  try {
    const name = availablePeopleToAdd.value.find((m) => m.userId === addMemberUserId.value)?.displayName || 'Member'
    await actions.addRoomMember(state.currentRoomId, addMemberUserId.value)
    addMemberUserId.value = ''
    membersMsg.value = `${name} added to this room.`
  } catch (e) {
    membersErr.value = e instanceof Error ? e.message : String(e)
  } finally {
    membersBusy.value = false
  }
}

async function addSelectedRoomPersona() {
  if (!state.currentRoomId || !addPersonaId.value || membersBusy.value) return
  membersBusy.value = true
  membersErr.value = ''
  membersMsg.value = ''
  try {
    const name = availablePersonasToAdd.value.find((p) => p.id === addPersonaId.value)?.displayName || 'Agent'
    await actions.addRoomPersona(state.currentRoomId, addPersonaId.value)
    addPersonaId.value = ''
    membersMsg.value = `${name} added to this room.`
  } catch (e) {
    membersErr.value = e instanceof Error ? e.message : String(e)
  } finally {
    membersBusy.value = false
  }
}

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
async function onGifSelect(gif: GifSelection) {
  if (!state.connected) {
    state.sendError = OFFLINE_SEND_NOTICE
    return
  }
  const ch = activeChannelId.value
  if (actions.isCheckingLiveness() || actions.hasGateway()) {
    const ok = actions.isCheckingLiveness()
      ? await actions.waitForLiveness()
      : await actions.probeLiveness(ch)
    if (activeChannelId.value !== ch) return
    if (!ok) {
      state.sendError = OFFLINE_SEND_NOTICE
      return
    }
  }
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
function formatSystemNoticeBody(body: string, ts?: string): string {
  if (!body || !body.includes(' UTC')) return body
  const anchor = ts ? new Date(ts) : new Date()
  if (Number.isNaN(anchor.getTime())) return body
  return body.replace(/\b(\d{2}):(\d{2}) UTC\b/g, (_m, hh, mm) => {
    const h = Number(hh), min = Number(mm)
    if (h > 23 || min > 59) return _m
    const d = new Date(Date.UTC(anchor.getUTCFullYear(), anchor.getUTCMonth(), anchor.getUTCDate(), h, min, 0))
    if (d.getTime() < anchor.getTime() - 60_000) {
      d.setUTCDate(d.getUTCDate() + 1)
    }
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  })
}
const initial = (s: string) => s[0]?.toUpperCase() ?? '?'

// Reactions: hover a message → ☺+ → fixed palette; chips group by emoji.
// Optimistic own messages (id 'local-…') have no server id yet, so no reactions.
const PALETTE = ['👍', '❤️', '😂', '🎉', '👀', '🤔']
const pickerFor = ref('')
const reactPickerRef = ref<{ openPicker: () => void; close: (restoreFocus?: boolean) => void; isOpen: () => boolean } | null>(null)
const reactPickerMsgId = ref('')
function togglePicker(messageId: string) {
  menuFor.value = ''
  pickerFor.value = pickerFor.value === messageId ? '' : messageId
}
function openFullReactionPicker(messageId: string) {
  if (!messageId) return
  reactPickerMsgId.value = messageId
  pickerFor.value = ''
  menuFor.value = ''
  nextTick(() => reactPickerRef.value?.openPicker())
}
function closeFullReactionPicker() {
  reactPickerMsgId.value = ''
  if (typeof reactPickerRef.value?.close === 'function') {
    reactPickerRef.value.close(false)
  }
}
function onFullReactionSelect(emoji: string) {
  const msgId = reactPickerMsgId.value
  if (msgId) pick(msgId, emoji)
  reactPickerMsgId.value = ''
  if (sheetMsg.value) closeMsgSheet()
}
function pick(messageId: string, emoji: string) {
  const cid = parseCustomEmojiReactionId(emoji)
  const name = cid ? customEmojiIdMap.value.get(cid)?.name : undefined
  if (name) actions.toggleReaction(messageId, emoji, name)
  else actions.toggleReaction(messageId, emoji)
  pickerFor.value = ''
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
  if (vh <= 460) {
    return Math.max(64, Math.min(88, Math.floor(vh * 0.24)))
  }
  return Math.max(96, Math.floor(vh * 0.4))
}

function resizeComposer() {
  const el = taRef.value
  if (!el) return
  const wasAtBottom = nearBottom.value
  el.style.height = 'auto'
  const cap = maxComposerHeight()
  const borderH = Math.max(0, el.offsetHeight - el.clientHeight)
  const natural = el.scrollHeight + borderH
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
  if (!target?.closest('.cm-reactwrap')) {
    pickerFor.value = ''
    menuFor.value = ''
  }
}
function onDocMousedown(e: MouseEvent) {
  if (!plusOpen.value) return
  const target = e.target as Node | null
  if (!target) return
  if (plusMenuRef.value?.contains(target) || plusBtnRef.value?.contains(target)) return
  closePlusMenu(false)
}
function onDocKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && (reactPickerMsgId.value || reactPickerRef.value?.isOpen?.())) {
    e.preventDefault()
    e.stopPropagation()
    closeFullReactionPicker()
    return
  }
  if (e.key === 'Escape' && sheetMsg.value) {
    e.preventDefault()
    closeMsgSheet()
    return
  }
  if (e.key === 'Escape' && state.roomNotifOpen) {
    e.preventDefault()
    actions.closeRoomNotifOpen()
    return
  }
  if (e.key === 'Escape' && state.ui.membersPanelOpen) {
    e.preventDefault()
    actions.closeMembersPanel()
    return
  }
  if (e.key === 'Escape' && state.pinsOpen) {
    e.preventDefault()
    actions.closePinsPanel()
    return
  }
  if (e.key === 'Escape' && menuFor.value) {
    e.preventDefault()
    e.stopPropagation()
    menuFor.value = ''
    return
  }
  if (e.key === 'Escape' && plusOpen.value) {
    e.preventDefault()
    e.stopPropagation()
    closePlusMenu(true)
  }
}
function onViewportResize() {
  updateNarrowCol()
  resizeComposer()
  scheduleCallIndicatorCheck()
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
  else {
    scheduleCallIndicatorCheck()
    if (activeCh.value && (nearBottom.value || showSceneRoom.value)) saveLastRead(activeCh.value)
  }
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
      if (scroller.value && nearBottom.value) {
        scroller.value.scrollTop = scroller.value.scrollHeight
      }
    })
    mainRO.observe(mainRef.value)
    if (scroller.value) mainRO.observe(scroller.value)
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
  originalIdempotencyKey?: string
  shrunk: boolean
  convertedFromHeic: boolean
  originalSize: number
  finalSize: number
}
interface FailedUpload {
  id: string
  roomId: string
  prepared: PreparedPhoto
  idempotencyKey: string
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
  actions.addRoomUploadingCount(roomId, delta)
}

function openFilePicker() {
  if (dm.value || !state.filesEnabled || !state.filesAvailable || uploading.value) return
  fileInput.value?.click()
}

const MAX_429_RETRIES = 3
const RETRY_429_DELAY_MS = 2000

async function uploadWithRetry(file: File, roomId: string, idempotencyKey: string) {
  let attempt = 0
  while (true) {
    try {
      return await actions.uploadFiles([file], roomId, idempotencyKey)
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

async function uploadSinglePrepared(item: PreparedPhoto, roomId: string, idempotencyKey: string) {
  ensureRoomBuckets(roomId)
  const res = await uploadWithRetry(item.file, roomId, idempotencyKey)
  if (!actions.isChannelLive(roomId)) {
    for (const att of res.attachments) {
      actions.removeFile(att.id).catch(() => { /* best effort */ })
    }
    actions.noteClosedPlaceInFlight(roomId, "Your upload was not sent because you're no longer in this channel.")
    return
  }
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
      if (!actions.isChannelLive(roomId)) {
        actions.noteClosedPlaceInFlight(roomId, "Your upload was not sent because you're no longer in this channel.")
        break
      }
      const item = await preparePhotoForUpload(rawFile)
      if (!actions.isChannelLive(roomId)) {
        actions.noteClosedPlaceInFlight(roomId, "Your upload was not sent because you're no longer in this channel.")
        break
      }
      const idempotencyKey = makeIdempotencyKey()
      try {
        await uploadSinglePrepared(item, roomId, idempotencyKey)
      } catch (e: unknown) {
        if (!actions.isChannelLive(roomId)) {
          actions.noteClosedPlaceInFlight(roomId, "Your upload was not sent because you're no longer in this channel.")
          break
        }
        failedByRoom.value[roomId].push({
          id: `fail-${++failSeq}`,
          roomId,
          prepared: item,
          idempotencyKey,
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
    await uploadSinglePrepared(entry.prepared, targetRoomId, entry.idempotencyKey)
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
  if (!meta.originalIdempotencyKey) {
    meta.originalIdempotencyKey = makeIdempotencyKey()
  }
  const origKey = meta.originalIdempotencyKey
  addRoomUploading(targetRoomId, 1)
  uploadErrorByRoom.value = { ...uploadErrorByRoom.value, [targetRoomId]: '' }
  try {
    const res = await actions.uploadFiles([orig], targetRoomId, origKey)
    if (!actions.isChannelLive(targetRoomId)) {
      for (const att of res.attachments) {
        actions.removeFile(att.id).catch(() => { /* best effort */ })
      }
      actions.noteClosedPlaceInFlight(targetRoomId, "Your upload was not sent because you're no longer in this channel.")
      return
    }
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

function onDragEnter(e: DragEvent) {
  if (!dm.value && state.filesEnabled && e.dataTransfer?.types?.includes('Files')) {
    stopCountdown('dragenter')
  }
}

function onDrop(e: DragEvent) {
  dragging.value = false
  if (dm.value || !e.dataTransfer?.files?.length) return
  e.preventDefault()
  stopCountdown('drop')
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

const checkingSend = ref(false)
const showCheckingSend = ref(false)
let sendWaitSeq = 0

function performSubmit(expectedCh?: string) {
  if (uploading.value) {
    uploadError.value = 'Wait for uploads to finish before sending.'
    return
  }
  const ch = activeChannelId.value
  if (!ch || (expectedCh && ch !== expectedCh) || state.closedPlace?.channelId === ch) return
  if (taRef.value && taRef.value.value !== text.value) {
    text.value = taRef.value.value
  }
  const roomId = activeRoomKey.value
  const ids = pendingAtts.value.map((a) => a.id)
  if (!text.value.trim() && !ids.length) return
  const isLocalCharCmd = /^\/char(?:\s+(.+))?$/i.test(text.value.trimEnd()) && !ids.length
  if (!state.connected && !isLocalCharCmd) {
    if (ch) actions.persistChannelDraft(ch)
    state.sendError = OFFLINE_SEND_NOTICE
    return
  }
  jumpedInRoom.value = false
  nearBottom.value = true
  if (activeCh.value && state.channelNotice[activeCh.value]) {
    delete state.channelNotice[activeCh.value]
  }
  actions.send(text.value, ids.length ? ids : undefined)
  stopTypingNow()
  text.value = ''
  if (taRef.value) taRef.value.value = ''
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
  if (checkingSend.value) return
  if (roomId && verifyingSendByRoom.value[roomId]) return
  if (taRef.value && taRef.value.value !== text.value) {
    text.value = taRef.value.value
  }
  const ids = pendingAtts.value.map((a) => a.id)
  if (!text.value.trim() && !ids.length) return
  const trimmedEnd = text.value.trimEnd()
  const isLocalCharCmd = /^\/char(?:\s+(.+))?$/i.test(trimmedEnd) && !ids.length
  const isSlashCmd = trimmedEnd.startsWith('/') && !isLocalCharCmd

  if (!isLocalCharCmd && state.connected && (actions.isCheckingLiveness() || (isSlashCmd && actions.hasGateway()))) {
    const seq = ++sendWaitSeq
    checkingSend.value = true
    showCheckingSend.value = false
    const labelTimer = setTimeout(() => {
      if (checkingSend.value && seq === sendWaitSeq) showCheckingSend.value = true
    }, 300)
    const checkPromise = actions.isCheckingLiveness()
      ? actions.waitForLiveness()
      : actions.probeLiveness(ch)
    void checkPromise.then((ok) => {
      clearTimeout(labelTimer)
      if (seq !== sendWaitSeq) return
      checkingSend.value = false
      showCheckingSend.value = false
      if (activeChannelId.value !== ch) return
      if (!ok) {
        if (ch) actions.persistChannelDraft(ch)
        state.sendError = OFFLINE_SEND_NOTICE
        return
      }
      submitAfterLiveness(ch, roomId)
    })
    return
  }
  submitAfterLiveness(ch, roomId)
}

function submitAfterLiveness(ch: string, roomId: string) {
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
const isComposing = ref(false)
// Guards against a browser firing a trailing compositionend right after
// acComplete replaced the partial token while an IME composition was open.
let completedWhileComposing: { value: string; caret: number; expiresAt: number } | null = null

function onComposerInput(e: Event) {
  const el = e.target as HTMLTextAreaElement | null
  if (!el) return
  const ie = e as InputEvent
  if (ie.inputType !== 'insertCompositionText') {
    completedWhileComposing = null
  }
  stopCountdown('typing')
  text.value = el.value
  const ch = activeChannelId.value
  if (ch) {
    if (el.value) state.drafts[ch] = el.value
    else delete state.drafts[ch]
    actions.persistChannelDraft(ch)
  }
  if (ch && !el.value.trim() && state.spokenDrafts[ch]) {
    actions.discardSpokenDraft(ch)
    clearSuggestions()
  }
  updateToken()
  resizeComposer()
  notifyTyping()
}

// --- Hold to talk (mouse, touch, button Space/Enter, and Alt+V shortcut) ---
const voiceListeningHere = computed(() =>
  voiceState.phase === 'listening' &&
  voiceState.targetChannelId === activeChannelId.value &&
  !voiceState.targetThreadRootId,
)
const voiceBusyHere = computed(() =>
  (voiceState.phase === 'opening' || voiceState.phase === 'listening' || voiceState.phase === 'trailing' || voiceState.phase === 'transcribing') &&
  voiceState.targetChannelId === activeChannelId.value &&
  !voiceState.targetThreadRootId,
)
let voicePointerId: number | null = null
let voiceKeyHeld = false
let voiceShortcutHeld = false
let pendingVoiceWhileComposing: string[] = []
let unregisterVoiceComposer: (() => void) | null = null

function applyVoiceToVisibleComposer(spokenText: string): boolean {
  const ch = activeChannelId.value
  if (!ch) return false
  const clean = spokenText.trim()
  if (!clean) return false
  if (isComposing.value) {
    pendingVoiceWhileComposing.push(clean)
    return false
  }
  const el = taRef.value
  const cur = el ? el.value : text.value
  const focused = Boolean(el && document.activeElement === el)
  const selStart = el?.selectionStart ?? cur.length
  const selEnd = el?.selectionEnd ?? cur.length
  const nextVal = cur.trim() ? `${cur.trimEnd()} ${clean}` : clean
  text.value = nextVal
  if (el && el.value !== nextVal) {
    el.value = nextVal
  }
  if (focused && el) {
    const caretStart = cur.length > 0 ? selStart : nextVal.length
    const caretEnd = cur.length > 0 ? selEnd : nextVal.length
    try { el.setSelectionRange?.(caretStart, caretEnd) } catch { /* ignore */ }
  }
  state.drafts[ch] = nextVal
  state.spokenDrafts[ch] = { rawText: clean, spoken: true }
  actions.persistChannelDraft(ch)
  nextTick(resizeComposer)
  return Boolean(el && el.value.trim() === nextVal.trim())
}

watch(
  activeChannelId,
  (ch) => {
    unregisterVoiceComposer?.()
    unregisterVoiceComposer = null
    pendingVoiceWhileComposing = []
    if (!ch) return
    unregisterVoiceComposer = registerVoiceComposer(ch, {
      insertSpoken: (spoken) => applyVoiceToVisibleComposer(spoken),
      getVisibleState: () => {
        const el = taRef.value
        if (!el) return null
        return { value: el.value, composing: isComposing.value }
      },
      clearAfterSend: () => {
        text.value = ''
        if (taRef.value) taRef.value.value = ''
        nextTick(resizeComposer)
      },
    })
  },
  { immediate: true },
)

function startRoomVoiceHold(eventTrusted: boolean) {
  const ch = activeChannelId.value
  if (!ch || !state.voiceEnabled || isInCall()) return
  const liveText = taRef.value ? taRef.value.value : text.value
  beginVoiceHold({
    channelId: ch,
    existingDraftText: liveText,
    eventTrusted,
  })
}

function onVoicePointerDown(e: PointerEvent) {
  if (!state.voiceEnabled || isInCall() || e.button > 0) return
  e.preventDefault()
  const btn = e.currentTarget as HTMLElement | null
  try { btn?.setPointerCapture?.(e.pointerId) } catch { /* ignore */ }
  voicePointerId = e.pointerId
  startRoomVoiceHold(e.isTrusted)
}

function onVoicePointerUp(e: PointerEvent) {
  if (voicePointerId !== null && e.pointerId !== voicePointerId) return
  const btn = e.currentTarget as HTMLElement | null
  try { if (voicePointerId !== null) btn?.releasePointerCapture?.(voicePointerId) } catch { /* ignore */ }
  voicePointerId = null
  endVoiceHold({ eventTrusted: e.isTrusted })
}

function onVoicePointerCancel(e: PointerEvent) {
  if (voicePointerId !== null && e.pointerId !== voicePointerId) return
  voicePointerId = null
  cancelVoiceHold(false)
}

function onVoiceBtnKeydown(e: KeyboardEvent) {
  if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) {
    e.preventDefault()
    voiceKeyHeld = true
    startRoomVoiceHold(e.isTrusted)
  }
}

function onVoiceBtnKeyup(e: KeyboardEvent) {
  if ((e.key === ' ' || e.key === 'Enter') && voiceKeyHeld) {
    e.preventDefault()
    voiceKeyHeld = false
    endVoiceHold({ eventTrusted: e.isTrusted })
  }
}

function onVoiceBtnBlur() {
  if (voiceKeyHeld) {
    voiceKeyHeld = false
    cancelVoiceHold(false)
  }
}

function onVoiceShortcutKeydown(e: KeyboardEvent) {
  if (!e.isTrusted) return
  if (!state.voiceEnabled || isInCall() || state.activeThread || state.ui.view !== 'chat') return
  if (e.altKey && !e.ctrlKey && !e.metaKey && e.code === 'KeyV' && !e.repeat) {
    e.preventDefault()
    voiceShortcutHeld = true
    startRoomVoiceHold(e.isTrusted)
  }
}

function onVoiceShortcutKeyup(e: KeyboardEvent) {
  if (voiceKeyHeld && (e.key === ' ' || e.key === 'Enter')) {
    voiceKeyHeld = false
    if (isVoiceHolding()) endVoiceHold({ eventTrusted: e.isTrusted })
  }
  if (!voiceShortcutHeld) return
  if (e.code === 'KeyV' || e.key === 'Alt') {
    voiceShortcutHeld = false
    if (isVoiceHolding()) endVoiceHold({ eventTrusted: e.isTrusted })
  }
}

function onVoiceWindowBlur() {
  voicePointerId = null
  voiceKeyHeld = false
  voiceShortcutHeld = false
}

function onCompositionStart() {
  isComposing.value = true
  completedWhileComposing = null
  stopCountdown('composing')
}

function onCompositionEnd(e: CompositionEvent) {
  isComposing.value = false
  const el = e.target as HTMLTextAreaElement | null
  if (!el) return
  if (completedWhileComposing) {
    const { value, caret, expiresAt } = completedWhileComposing
    completedWhileComposing = null
    if (Date.now() <= expiresAt && !el.value.startsWith(value)) {
      el.value = value
      el.setSelectionRange?.(caret, caret)
      text.value = value
      updateToken()
      resizeComposer()
      if (pendingVoiceWhileComposing.length) {
        const queued = pendingVoiceWhileComposing.splice(0)
        for (const chunk of queued) applyVoiceToVisibleComposer(chunk)
      }
      return
    }
  }
  text.value = el.value
  if (pendingVoiceWhileComposing.length) {
    const queued = pendingVoiceWhileComposing.splice(0)
    for (const chunk of queued) applyVoiceToVisibleComposer(chunk)
  }
  updateToken()
  resizeComposer()
}

function updateToken() {
  const el = taRef.value
  if (!el) { acToken.value = null; return }
  // Read the live DOM value so mobile IME compositions update the popup on every letter.
  const raw = el.value
  const pos = el.selectionStart ?? raw.length
  const upto = raw.slice(0, pos)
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
  const seenIds = new Set<string>()
  const people: { name: string; kind: string; hint: string }[] = []
  for (const p of state.roster[ch] ?? []) {
    if (meId && p.id === meId) continue
    if (p.id) seenIds.add(p.id)
    if (!seen.has(p.name)) { seen.add(p.name); people.push({ name: p.name, kind: p.kind, hint: p.kind === 'persona' ? 'agent' : '' }) }
  }
  // Granted offline agents stay selectable in @ autocomplete (marked offline).
  if (!state.currentDMId && state.currentRoomId) {
    for (const p of state.personas) {
      if (p.roomIds?.includes(state.currentRoomId) && !seenIds.has(p.id) && !seen.has(p.displayName)) {
        seen.add(p.displayName)
        people.push({ name: p.displayName, kind: 'persona', hint: 'agent · not connected' })
      }
    }
  }
  // Cast members (DH-2): @Grimble routes to the persona who voices him.
  for (const sp of state.cast[ch] ?? []) {
    if (!seen.has(sp.displayName)) { seen.add(sp.displayName); people.push({ name: sp.displayName, kind: 'cast', hint: '▹ ' + (sp.personaName ?? 'cast') }) }
  }
  // In a locked room, only suggest people who are actually in that room.
  const humanPool = isPrivateRoom.value && roomMemberData.value
    ? roomMemberData.value.members
    : state.registry
  for (const m of humanPool) {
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
  const current = el ? el.value : text.value
  const pos = el?.selectionStart ?? current.length
  const nextVal = current.slice(0, tk.start) + item.insert + current.slice(pos)
  const np = tk.start + item.insert.length
  const wasComposing = isComposing.value
  acToken.value = null
  if (wasComposing) {
    completedWhileComposing = { value: nextVal, caret: np, expiresAt: Date.now() + 250 }
  } else {
    completedWhileComposing = null
  }
  text.value = nextVal
  if (el) {
    // Write directly to the DOM textarea so an active mobile IME composition is
    // replaced immediately, keeping focus (and the soft keyboard) on the input.
    el.value = nextVal
    el.setSelectionRange?.(np, np)
    el.focus()
  }
  nextTick(() => {
    if (el) {
      if (el.value !== nextVal) el.value = nextVal
      el.setSelectionRange?.(np, np)
      el.focus()
    }
    resizeComposer()
  })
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
  if (e.key === 'ArrowUp' && !text.value && !e.shiftKey && !e.ctrlKey && !e.metaKey && !e.altKey) {
    for (let i = messages.value.length - 1; i >= 0; i--) {
      if (canEditMessage(messages.value[i])) {
        e.preventDefault()
        startEdit(messages.value[i])
        return
      }
    }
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

// Smart scroll, unread divider, offscreen call indicator, and "Jump to newest" pill.
const nearBottom = ref(true)
const jumpedInRoom = ref(false)
const unreadBelow = ref(0)
const firstUnreadId = ref('')
let pendingUnreadCh = ''
let pendingUnreadSavedId = ''

const offscreenCalls = ref<{ count: number; capped: boolean; direction: 'up' | 'down'; target: Notification } | null>(null)
let callCheckTimer: ReturnType<typeof setTimeout> | undefined
let callReadTimer: ReturnType<typeof setTimeout> | undefined
let stopAttention: (() => void) | null = null

function pinToBottomIfNear() {
  if (!nearBottom.value || jumpedInRoom.value || hasPendingHighlightFor(activeCh.value)) return
  const snap = () => {
    if (!nearBottom.value || jumpedInRoom.value || hasPendingHighlightFor(activeCh.value)) return
    const el = scroller.value
    if (el && el.scrollHeight - el.scrollTop - el.clientHeight > 0) {
      el.scrollTop = el.scrollHeight
    }
  }
  void nextTick(() => {
    snap()
    if (typeof requestAnimationFrame === 'function') requestAnimationFrame(snap)
  })
}
function cancelCallReadTimer() {
  if (callReadTimer !== undefined) {
    clearTimeout(callReadTimer)
    callReadTimer = undefined
  }
}

function isRoomCoveredByWindow(): boolean {
  if (
    state.shipOpen
    || state.ui.searchOpen
    || state.ui.switcherOpen
    || state.ui.workPanelOpen
    || state.ui.membersPanelOpen
    || state.ui.channelMenuOpen
    || state.roomNotifOpen
    || state.pinsOpen
    || Boolean(state.activePicture)
    || Boolean(sheetMsg.value)
    || Boolean(makeTaskSource.value)
    || peopleOnlyOpen.value
    || stopsOpen.value
  ) {
    return true
  }
  if (typeof document !== 'undefined' && document.querySelector('[role="dialog"][aria-modal="true"], [role="alertdialog"][aria-modal="true"]')) {
    return true
  }
  return false
}

function refreshCallIndicators(allowMarkRead = false) {
  if (dm.value || !state.currentRoomId || state.ui.view !== 'chat') {
    offscreenCalls.value = null
    return
  }
  const roomId = state.currentRoomId
  const unread = state.notifications.filter(
    (n) => !n.readAt && n.kind === 'mention' && n.roomId === roomId && Boolean(n.messageId),
  )
  if (!unread.length) {
    offscreenCalls.value = null
    return
  }
  const container = scroller.value
  const cRect = container?.getBoundingClientRect()
  const hasLayout = Boolean(cRect && cRect.height > 0)
  const seenIds: string[] = []
  const offscreen: { n: Notification; direction: 'up' | 'down' }[] = []
  const attending = allowMarkRead && !isRoomCoveredByWindow() && isUserAttending() && !hasPendingHighlightFor(roomId)

  for (const n of unread) {
    if (n.threadRootId) {
      if (state.activeThread?.rootId === n.threadRootId) {
        // ThreadPanel handles visibility and read-marking while the thread is open.
        continue
      }
      let dir: 'up' | 'down' = 'up'
      if (container && hasLayout && cRect) {
        const rootEl = container.querySelector(`[data-msg-id="${CSS.escape(n.threadRootId)}"]`) as HTMLElement | null
        if (rootEl) {
          const rRect = rootEl.getBoundingClientRect()
          if (rRect.top >= cRect.bottom - 8) dir = 'down'
        }
      }
      offscreen.push({ n, direction: dir })
      continue
    }

    const el = container?.querySelector(`[data-msg-id="${CSS.escape(n.messageId)}"]`) as HTMLElement | null
    if (!el) {
      let dir: 'up' | 'down' = 'up'
      if (viewingOlder.value && messages.value.length > 0) {
        const lastTs = Date.parse(messages.value[messages.value.length - 1].ts)
        const nTs = Date.parse(n.createdAt)
        if (Number.isFinite(lastTs) && Number.isFinite(nTs) && nTs > lastTs) dir = 'down'
      }
      offscreen.push({ n, direction: dir })
      continue
    }
    if (!hasLayout || !cRect) {
      continue
    }
    const eRect = el.getBoundingClientRect()
    if (eRect.bottom <= cRect.top + 8) {
      offscreen.push({ n, direction: 'up' })
    } else if (eRect.top >= cRect.bottom - 8) {
      offscreen.push({ n, direction: 'down' })
    } else if (attending && isElementUncovered(el, cRect)) {
      seenIds.push(n.id)
    }
  }

  if (seenIds.length > 0) {
    void actions.markNotificationsRead(seenIds)
  }
  const prevExists = Boolean(offscreenCalls.value)
  if (offscreen.length > 0) {
    // Notifications are newest-first; jump to the oldest unread call first.
    const pick = offscreen[offscreen.length - 1]
    offscreenCalls.value = {
      count: offscreen.length,
      capped: actions.isRoomCallsCapped(roomId),
      direction: pick.direction,
      target: pick.n,
    }
    // Keep the last message (and any "Put it back" button) visible above the pill.
    if (!prevExists || nearBottom.value) {
      pinToBottomIfNear()
    }
  } else {
    offscreenCalls.value = null
  }
}

function scheduleCallIndicatorCheck() {
  if (callCheckTimer !== undefined) clearTimeout(callCheckTimer)
  cancelCallReadTimer()
  void nextTick(() => {
    refreshCallIndicators(false)
  })
  callCheckTimer = setTimeout(() => {
    callCheckTimer = undefined
    refreshCallIndicators(false)
  }, 120)
  // Mark visible calls read only after scroll settles AND the user is actively
  // focused, not idle, and the message is not covered by any overlay.
  callReadTimer = setTimeout(() => {
    callReadTimer = undefined
    refreshCallIndicators(true)
  }, 350)
}

function jumpToOffscreenCall() {
  const cur = offscreenCalls.value
  if (!cur) return
  void actions.openNotification(cur.target)
}

watch(
  () => [
    activeCh.value,
    messages.value.length,
    state.ui.view,
    state.shipOpen,
    state.ui.drawer,
    state.ui.rosterOpen,
    state.ui.searchOpen,
    state.ui.switcherOpen,
    state.ui.workPanelOpen,
    state.ui.membersPanelOpen,
    state.ui.channelMenuOpen,
    state.roomNotifOpen,
    state.activeThread?.rootId ?? '',
    state.activePicture?.attachment?.id ?? '',
    state.pinsOpen,
    scripturePanelState.visible,
    scripturePanelState.minimized,
    characterPanelState.visible,
    sheetMsg.value?.id ?? '',
    makeTaskSource.value?.id ?? '',
    peopleOnlyOpen.value,
    stopsOpen.value,
    pickerFor.value,
    reactPickerMsgId.value,
    menuFor.value,
    plusOpen.value,
    state.notifications.map((n) => `${n.id}:${n.readAt ? 1 : 0}`).join(','),
  ] as const,
  () => scheduleCallIndicatorCheck(),
  { immediate: true },
)

onMounted(() => {
  stopAttention = subscribeAttention(
    () => scheduleCallIndicatorCheck(),
    () => cancelCallReadTimer(),
  )
  window.addEventListener('keydown', onVoiceShortcutKeydown)
  window.addEventListener('keyup', onVoiceShortcutKeyup)
  window.addEventListener('blur', onVoiceWindowBlur)
  window.addEventListener('online', retryTopLoadIfAtTop)
})

onUnmounted(() => {
  stopAttention?.()
  stopAttention = null
  unregisterVoiceComposer?.()
  unregisterVoiceComposer = null
  pendingVoiceWhileComposing = []
  window.removeEventListener('keydown', onVoiceShortcutKeydown)
  window.removeEventListener('keyup', onVoiceShortcutKeyup)
  window.removeEventListener('blur', onVoiceWindowBlur)
  window.removeEventListener('online', retryTopLoadIfAtTop)
  if (voicePointerId !== null || voiceKeyHeld || voiceShortcutHeld) {
    voicePointerId = null
    voiceKeyHeld = false
    voiceShortcutHeld = false
    cancelVoiceHold(false)
  }
  if (callCheckTimer !== undefined) {
    clearTimeout(callCheckTimer)
    callCheckTimer = undefined
  }
  cancelCallReadTimer()
})

function hasPendingHighlightFor(ch: string): boolean {
  return Boolean(
    state.highlightMessageId &&
    (!state.highlightChannelId || state.highlightChannelId === ch),
  )
}

async function tryScrollToHighlighted() {
  const targetId = state.highlightMessageId
  if (!targetId) return
  const ch = activeCh.value
  if (state.highlightChannelId && state.highlightChannelId !== ch) return
  nearBottom.value = false
  jumpedInRoom.value = true
  await nextTick()
  const container = scroller.value
  if (!container || state.ui.view !== 'chat') return
  const el = container.querySelector(`[data-msg-id="${CSS.escape(targetId)}"]`) as HTMLElement | null
  if (!el) {
    // Once this channel's list has loaded and does not draw the target (for
    // example a thread-only reply id), give up so future messages still scroll in.
    const inLoaded = messages.value.some((m) => m.id === targetId)
    if (ch && state.messages[ch] !== undefined && !inLoaded) {
      state.highlightMessageId = ''
      state.highlightChannelId = ''
      jumpedInRoom.value = false
      if (!state.viewingAround[ch]) nearBottom.value = true
    }
    return
  }
  el.scrollIntoView?.({ behavior: 'auto', block: 'center' })
  el.classList.add('cm-flash')
  setTimeout(() => el.classList.remove('cm-flash'), 1800)
  state.highlightMessageId = ''
  state.highlightChannelId = ''
}

watch(
  () => [state.highlightMessageId, activeCh.value, messages.value.length, state.ui.view] as const,
  ([targetId]) => {
    if (!targetId) return
    void tryScrollToHighlighted()
  },
  { immediate: true },
)

function readKey(ch: string) { return `cm.lastRead.${ch}` }
function isCountableForDivider(m: Message, myUserId: string): boolean {
  if (!m || m.id.startsWith('local-') || m.deletedAt) return false
  if (m.systemNotice || m.senderKind === 'system') return false
  if (myUserId && m.senderKind === 'human' && m.senderId === myUserId) return false
  return true
}
function findFirstUnreadAfterRoomMark(
  list: Message[],
  mark: { hasMark: boolean; lastReadNum: number; lastReadId: string } | undefined,
  myUserId: string,
): string {
  if (!mark || !mark.hasMark) return ''
  if (mark.lastReadNum > 0) {
    const first = list.find((m) => isCountableForDivider(m, myUserId) && typeof m.num === 'number' && m.num > mark.lastReadNum)
    if (first) return first.id
  }
  if (mark.lastReadId) {
    const idx = list.findIndex((m) => m.id === mark.lastReadId)
    if (idx >= 0) {
      const next = list.slice(idx + 1).find((m) => isCountableForDivider(m, myUserId))
      if (next) return next.id
    }
  }
  if (mark.lastReadNum === 0 && !mark.lastReadId) {
    const first = list.find((m) => isCountableForDivider(m, myUserId) && (typeof m.num !== 'number' || m.num > 0))
    if (first) return first.id
  }
  return ''
}
function canMarkRoomReadNow(ch: string): boolean {
  if (!ch || dm.value) return false
  if (state.shipOpen) return false
  if (state.ui.view !== 'chat' || state.currentRoomId !== ch || state.currentDMId) return false
  if (!showSceneRoom.value) {
    if (state.viewingAround[ch] || hasPendingHighlightFor(ch) || jumpedInRoom.value) return false
    if (!nearBottom.value) return false
  }
  if (typeof document !== 'undefined' && document.hidden) return false
  if (state.ui.drawer) return false
  return true
}
function sceneReadCandidate(ch: string, list: Message[]): Message | null {
  if (!ch || !list.length) return null
  // The gray room renders only one line: the latest non-deleted, non-unsent message.
  let displayed: Message | null = null
  for (let i = list.length - 1; i >= 0; i--) {
    const m = list[i]
    if (m && !m.deletedAt && !state.unsentIds[m.id]) {
      displayed = m
      break
    }
  }
  if (!displayed || displayed.id.startsWith('local-')) return null

  const unread = state.roomUnread[ch] ?? 0
  if (unread > 1) return null

  const mark = state.roomReadMarks[ch]
  if (!mark?.hasMark) return null

  const myUserId = state.me?.id ?? ''
  let unreadAfterMark: Message[] = []
  if (mark.lastReadNum > 0) {
    unreadAfterMark = list.filter(
      (m) => isCountableForDivider(m, myUserId) && typeof m.num === 'number' && m.num > mark.lastReadNum,
    )
  } else if (mark.lastReadId) {
    const idx = list.findIndex((m) => m.id === mark.lastReadId)
    if (idx < 0) return null
    unreadAfterMark = list.slice(idx + 1).filter((m) => isCountableForDivider(m, myUserId))
  } else {
    unreadAfterMark = list.filter((m) => isCountableForDivider(m, myUserId))
  }

  if (unreadAfterMark.length > 1) return null
  if (unreadAfterMark.length === 1) {
    if (unreadAfterMark[0].id !== displayed.id) return null
    return displayed
  }
  if (unread > 0) return null
  return displayed
}
function saveLastRead(ch: string) {
  const list = state.messages[ch]
  if (!ch || !list?.length) return
  if (dm.value) {
    if (!isDMVisibleToUser(ch) || !nearBottom.value) return
    for (let i = list.length - 1; i >= 0; i--) {
      const m = list[i]
      if (m && !m.id.startsWith('local-') && !m.deletedAt) {
        actions.markDMRead(ch, m.id, m.num)
        return
      }
    }
    return
  }
  if (!canMarkRoomReadNow(ch)) return
  if (showSceneRoom.value) {
    const candidate = sceneReadCandidate(ch, list)
    if (candidate) {
      actions.markRoomRead(ch, candidate.id, candidate.num ?? 0)
    }
    return
  }
  for (let i = list.length - 1; i >= 0; i--) {
    const m = list[i]
    if (m && !m.id.startsWith('local-')) {
      actions.markRoomRead(ch, m.id, m.num ?? 0)
      return
    }
  }
}
let pendingUnreadMark: { hasMark: boolean; lastReadNum: number; lastReadId: string } | null = null
const loadingOlder = ref(false)
const hasOlderInActiveCh = computed(() => Boolean(activeCh.value && state.hasOlder[activeCh.value]))
let topLoadFailedCh = ''
let topPullStartY: number | null = null
let topPullTriggered = false

function canTrimActiveWindow(ch: string): boolean {
  if (!ch || !nearBottom.value) return false
  if (state.viewingAround[ch] || hasPendingHighlightFor(ch)) return false
  if (editingMsgId.value || sheetMsg.value || pickerFor.value || menuFor.value) return false
  return true
}

function onLoadOlderClick() {
  void maybeLoadOlder(true)
}

function onScrollerWheel(e: WheelEvent) {
  const el = scroller.value
  if (!el || e.deltaY >= 0) return
  if (el.scrollTop <= 120 && activeCh.value && state.hasOlder[activeCh.value]) {
    void maybeLoadOlder(el.scrollTop === 0 && nearBottom.value)
  }
}

function onScrollerTouchStart(e: TouchEvent) {
  const el = scroller.value
  topPullTriggered = false
  if (!el || el.scrollTop > 120 || !e.touches?.length) {
    topPullStartY = null
    return
  }
  topPullStartY = e.touches[0].clientY
}

function onScrollerTouchMove(e: TouchEvent) {
  const el = scroller.value
  if (topPullStartY === null || topPullTriggered || !el || !e.touches?.length) return
  if (el.scrollTop > 120) {
    topPullStartY = null
    return
  }
  if (e.touches[0].clientY - topPullStartY > 12) {
    topPullTriggered = true
    if (activeCh.value && state.hasOlder[activeCh.value]) {
      void maybeLoadOlder(el.scrollTop === 0 && nearBottom.value)
    }
  }
}

function onScrollerTouchEnd() {
  topPullStartY = null
  topPullTriggered = false
}

function retryTopLoadIfAtTop() {
  const ch = activeCh.value
  const el = scroller.value
  if (!ch || !el || loadingOlder.value) return
  if (el.scrollTop <= 120 && state.hasOlder[ch] && (!nearBottom.value || topLoadFailedCh === ch)) {
    void maybeLoadOlder(topLoadFailedCh === ch)
  }
}

async function maybeLoadOlder(force = false) {
  const ch = activeCh.value
  const el = scroller.value
  if (!ch || !el || loadingOlder.value) return
  if (!force && (nearBottom.value || el.scrollTop > 120)) return
  if (!state.hasOlder[ch]) return
  const wasViewingAround = Boolean(state.viewingAround[ch])
  const startedNearBottom = nearBottom.value
  const restoreLoadFocus = Boolean(
    typeof document !== 'undefined' && document.activeElement?.closest?.('.cm-load-older-btn'),
  )
  loadingOlder.value = true
  let prevScrollHeight = 0
  let prevScrollTop = 0
  let anchorId = ''
  let anchorRelBottom = 0
  let didPrepend = false
  try {
    const added = await actions.loadOlderMessages(ch, !!dm.value, () => {
      if (
        activeCh.value !== ch
        || scroller.value !== el
        || (!startedNearBottom && nearBottom.value)
        || Boolean(state.viewingAround[ch]) !== wasViewingAround
      ) {
        return false
      }
      prevScrollHeight = el.scrollHeight
      prevScrollTop = el.scrollTop
      const cRect = el.getBoundingClientRect()
      const cTop = cRect.top
      const cMid = cTop + (cRect.height > 0 ? cRect.height / 2 : 0)
      const rows = el.querySelectorAll('[data-msg-id]')
      const oldestId = messages.value[0]?.id ?? ''
      let fallbackId = ''
      let fallbackRelBottom = 0
      for (const row of rows) {
        const r = row.getBoundingClientRect()
        if (r.bottom < cTop) continue
        const id = row.getAttribute('data-msg-id') || ''
        if (!id) continue
        if (!fallbackId) {
          fallbackId = id
          fallbackRelBottom = r.bottom - cTop
        }
        if (id !== oldestId && (cRect.height <= 0 || r.bottom >= cMid || !anchorId)) {
          anchorId = id
          anchorRelBottom = r.bottom - cTop
          if (cRect.height <= 0 || r.bottom >= cMid) break
        }
      }
      if (!anchorId && fallbackId) {
        anchorId = fallbackId
        anchorRelBottom = fallbackRelBottom
      }
      loadingOlder.value = false
      didPrepend = true
      return true
    })
    if (added > 0) {
      topLoadFailedCh = ''
    } else if (activeCh.value === ch && state.hasOlder[ch]) {
      topLoadFailedCh = ch
    }
    if (didPrepend && added > 0 && activeCh.value === ch && scroller.value === el) {
      await nextTick()
      const heightDelta = el.scrollHeight - prevScrollHeight
      el.scrollTop = prevScrollTop + heightDelta
      if (anchorId) {
        const anchorEl = el.querySelector(`[data-msg-id="${CSS.escape(anchorId)}"]`) as HTMLElement | null
        if (anchorEl) {
          const afterRelBottom = anchorEl.getBoundingClientRect().bottom - el.getBoundingClientRect().top
          const drift = afterRelBottom - anchorRelBottom
          if (Math.abs(drift) > 0.5) {
            el.scrollTop += drift
          }
        }
      }
    }
    if (restoreLoadFocus && activeCh.value === ch && scroller.value === el) {
      await nextTick()
      const loadBtn = el.querySelector('.cm-load-older-btn') as HTMLElement | null
      if (loadBtn) {
        loadBtn.focus({ preventScroll: true })
      } else {
        const firstRow = el.querySelector('[data-msg-id]') as HTMLElement | null
        if (firstRow) {
          if (!firstRow.hasAttribute('tabindex')) firstRow.tabIndex = -1
          firstRow.focus({ preventScroll: true })
        } else {
          if (!el.hasAttribute('tabindex')) el.tabIndex = -1
          el.focus({ preventScroll: true })
        }
      }
    }
  } finally {
    loadingOlder.value = false
  }
}

function onScroll() {
  const el = scroller.value
  if (!el) return
  const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 80
  nearBottom.value = atBottom
  if (atBottom) {
    unreadBelow.value = 0
    saveLastRead(activeCh.value)
  } else if (el.scrollTop <= 120 && state.hasOlder[activeCh.value]) {
    void maybeLoadOlder()
  }
  refreshCallIndicators(false)
  if (callReadTimer !== undefined) clearTimeout(callReadTimer)
  callReadTimer = setTimeout(() => {
    callReadTimer = undefined
    refreshCallIndicators(true)
  }, 200)
}
function openUnsentThreadNotice(ch: string) {
  const n = state.unsentThreadNotice[ch]
  if (!n) return
  delete state.unsentThreadNotice[ch]
  void actions.openThreadById(ch, n.rootId)
}

async function jumpToNewest() {
  jumpedInRoom.value = false
  const ch = activeCh.value
  if (ch && state.viewingAround[ch]) {
    await actions.returnToLiveTail(ch, !!dm.value)
    await nextTick()
  } else if (ch && messages.value.length > LIVE_MESSAGE_LIMIT) {
    actions.trimLiveWindow(ch, LIVE_MESSAGE_LIMIT)
    await nextTick()
  }
  if (scroller.value) scroller.value.scrollTop = scroller.value.scrollHeight
  nearBottom.value = true
  unreadBelow.value = 0
  firstUnreadId.value = ''
  saveLastRead(ch)
}

watch(activeCh, async (ch, prevCh) => {
  if (prevCh && prevCh !== ch) {
    stopTypingNow(prevCh)
    if (!state.viewingAround[prevCh] && (state.messages[prevCh]?.length ?? 0) > LIVE_MESSAGE_LIMIT) {
      actions.trimLiveWindow(prevCh, LIVE_MESSAGE_LIMIT)
    }
  }
  if (prevCh && state.channelNotice[prevCh]) {
    delete state.channelNotice[prevCh]
  }
  unreadBelow.value = 0
  firstUnreadId.value = ''
  pendingUnreadCh = ''
  pendingUnreadSavedId = ''
  topLoadFailedCh = ''
  topPullStartY = null
  topPullTriggered = false
  const jumpingHere = Boolean(ch && (state.viewingAround[ch] || hasPendingHighlightFor(ch)))
  jumpedInRoom.value = jumpingHere
  nearBottom.value = !jumpingHere
  sendWaitSeq++
  checkingSend.value = false
  showCheckingSend.value = false
  plusOpen.value = false
  workPanelOpen.value = false
  roomUsage.value = null
  workErr.value = ''
  state.ui.setupSceneConfirmRoomId = ''
  membersErr.value = ''
  membersMsg.value = ''
  menuFor.value = ''
  pickerFor.value = ''
  closeFullReactionPicker()
  sheetMsg.value = null
  makeTaskSource.value = null
  cancelEdit()
  if (ch && !jumpingHere) {
    try {
      const list = state.messages[ch] ?? []
      const hasServerMsgs = list.some((m) => !m.id.startsWith('local-'))
      if (!dm.value) {
        const mark = state.roomReadMarks[ch]
        if (mark?.hasMark) {
          if (hasServerMsgs) {
            firstUnreadId.value = findFirstUnreadAfterRoomMark(list, mark, state.me?.id ?? '')
          } else if (mark.lastReadNum > 0 || mark.lastReadId || (state.roomUnread[ch] ?? 0) > 0) {
            pendingUnreadCh = ch
            pendingUnreadMark = { ...mark }
          }
        } else {
          // Pre-init legacy browser mark fallback (until server init migrates it once).
          const saved = localStorage.getItem(readKey(ch))
          if (saved && hasServerMsgs) {
            const idx = list.findIndex((m) => m.id === saved)
            if (idx >= 0) {
              const nextServer = list.slice(idx + 1).find((m) => !m.id.startsWith('local-'))
              if (nextServer) firstUnreadId.value = nextServer.id
            }
          } else if (saved && !hasServerMsgs) {
            pendingUnreadCh = ch
            pendingUnreadSavedId = saved
          }
        }
      } else {
        const saved = localStorage.getItem(readKey(ch))
        if (saved && hasServerMsgs) {
          const idx = list.findIndex((m) => m.id === saved)
          if (idx >= 0) {
            const nextServer = list.slice(idx + 1).find((m) => !m.id.startsWith('local-'))
            if (nextServer) firstUnreadId.value = nextServer.id
          }
        } else if (saved && !hasServerMsgs) {
          // Reload case: history has not arrived yet; hold the saved marker until
          // server messages arrive so "New messages" stands above the first unread.
          pendingUnreadCh = ch
          pendingUnreadSavedId = saved
        }
      }
    } catch { /* ignore */ }
  }
  await nextTick()
  resizeComposer()
  if (hasPendingHighlightFor(ch)) {
    void tryScrollToHighlighted()
    return
  }
  if (scroller.value && nearBottom.value) scroller.value.scrollTop = scroller.value.scrollHeight
  if (ch && (nearBottom.value || showSceneRoom.value)) saveLastRead(ch)
}, { immediate: true })

watch(
  () => [state.ui.view, state.ui.drawer, state.ui.rosterOpen, showSceneRoom.value, state.shipOpen, viewingOlder.value] as const,
  () => {
    if (activeCh.value && (nearBottom.value || showSceneRoom.value)) saveLastRead(activeCh.value)
  },
)

watch(
  () => state.connected,
  (isConnected, wasConnected) => {
    if (!isConnected) return
    workErr.value = ''
    membersErr.value = ''
    notifError.value = ''
    if (wasConnected === false || state.sendError === OFFLINE_SEND_NOTICE) state.sendError = ''
    if (editError.value === OFFLINE_SEND_NOTICE) editError.value = ''
    if (wasConnected === false) retryTopLoadIfAtTop()
  },
)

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

const lastServerMsgId = computed(() => {
  const list = messages.value
  for (let i = list.length - 1; i >= 0; i--) {
    if (!list[i].id.startsWith('local-')) return list[i].id
  }
  return ''
})

const lastAnyMsgId = computed(() => {
  const list = messages.value
  return list.length > 0 ? list[list.length - 1].id : ''
})

watch(
  () => [messages.value.length, lastServerMsgId.value, lastAnyMsgId.value] as const,
  async ([newLen, newTailId], prev) => {
    const oldLen = prev?.[0] ?? 0
    const prevTailId = prev?.[1] ?? ''
    const prevLastAnyId = prev?.[2] ?? ''
    if (activeCh.value && state.viewingAround[activeCh.value]) return
    if (hasPendingHighlightFor(activeCh.value)) {
      void tryScrollToHighlighted()
      return
    }
    const list = messages.value
    if (pendingUnreadCh && pendingUnreadCh === activeCh.value && lastServerMsgId.value) {
      if (!dm.value && pendingUnreadMark) {
        firstUnreadId.value = findFirstUnreadAfterRoomMark(list, pendingUnreadMark, state.me?.id ?? '')
      } else if (pendingUnreadSavedId) {
        const idx = list.findIndex((m) => m.id === pendingUnreadSavedId)
        if (idx >= 0) {
          const nextServer = list.slice(idx + 1).find((m) => !m.id.startsWith('local-'))
          if (nextServer) firstUnreadId.value = nextServer.id
        }
      }
      pendingUnreadCh = ''
      pendingUnreadSavedId = ''
      pendingUnreadMark = null
    }
    const newest = newLen > 0 ? list[newLen - 1] : null
    const isOwnNew = Boolean(
      newLen > oldLen &&
      newest &&
      newest.id !== prevLastAnyId &&
      actions.isFreshLocalSend(newest.id),
    )
    if ((!oldLen && !jumpedInRoom.value) || nearBottom.value || isOwnNew || showSceneRoom.value) {
      nearBottom.value = true
      if (canTrimActiveWindow(activeCh.value) && list.length > LIVE_MESSAGE_LIMIT) {
        actions.trimLiveWindow(activeCh.value, LIVE_MESSAGE_LIMIT)
      }
      if (dm.value && activeCh.value && !isOwnNew && !isDMVisibleToUser(activeCh.value) && !firstUnreadId.value && newTailId && newTailId !== prevTailId) {
        let saved = ''
        try { saved = localStorage.getItem(readKey(activeCh.value)) ?? '' } catch { /* ignore */ }
        const savedIdx = saved ? list.findIndex((m) => m.id === saved) : -1
        const prevIdx = prevTailId ? list.findIndex((m) => m.id === prevTailId) : -1
        const afterIdx = savedIdx >= 0 ? savedIdx : prevIdx
        const firstUnread = afterIdx >= 0
          ? list.slice(afterIdx + 1).find((m) => !m.id.startsWith('local-') && !m.deletedAt)
          : newest
        if (firstUnread && !firstUnread.id.startsWith('local-')) {
          firstUnreadId.value = firstUnread.id
        }
      }
      await nextTick()
      if (scroller.value) scroller.value.scrollTop = scroller.value.scrollHeight
      if (isOwnNew) {
        unreadBelow.value = 0
        firstUnreadId.value = ''
      }
      saveLastRead(activeCh.value)
      scheduleCallIndicatorCheck()
    } else if (newTailId && newTailId !== prevTailId && newest) {
      const prevIdx = prevTailId ? list.findIndex((m) => m.id === prevTailId) : -1
      const addedAtTail = prevIdx >= 0 ? Math.max(0, list.length - 1 - prevIdx) : Math.max(1, newLen - oldLen)
      if (addedAtTail > 0) {
        const firstAdded = prevIdx >= 0 ? list[prevIdx + 1] : newest
        if (!firstUnreadId.value && firstAdded) firstUnreadId.value = firstAdded.id
        unreadBelow.value += addedAtTail
        scheduleCallIndicatorCheck()
      }
    }
  },
)
</script>

<template>
  <section ref="mainRef" class="cm-main" :class="{ dragging, 'is-scene': showSceneRoom }"
           @dragenter="onDragEnter"
           @dragover.prevent="!dm && !showSceneRoom && state.filesEnabled && (dragging = true)"
           @dragleave="dragging = false"
           @drop="onDrop">
    <SceneRoomView
      v-if="showSceneRoom && room"
      :room="room"
      @switch-chat="actions.setRoomViewMode(room.id, 'chat')"
    />
    <template v-else>
    <header class="cm-roomhead" :class="{ 'cm-mobile-hide': !dm && !room?.hasScene && !state.dndCampaign[state.currentRoomId] && !isWorkingRoom && !isWorkingStopped && !isPeopleOnlyRoom && !workPanelOpen && !isPrivateRoom && !state.ui.membersPanelOpen, 'is-working-mobile': !dm && (isWorkingRoom || isWorkingStopped || isPeopleOnlyRoom || room?.hasScene), 'is-private-mobile': isPrivateRoom && !isWorkingRoom && !isWorkingStopped && !isPeopleOnlyRoom && !room?.hasScene }">
      <template v-if="dm">
        <span class="h">{{ dm.otherKind === 'persona' ? '◆' : '@' }} {{ dm.otherName }}</span>
        <span class="topic">direct message</span>
        <button class="cm-btn xs danger" style="margin-left:auto" @click="deleteDM">Delete</button>
      </template>
      <template v-else>
        <span class="h">{{ room?.visibility === 'private' ? '🔒' : '#' }} {{ room?.name }}</span>
        <span v-if="isPrivateRoom" class="cm-lockchip">Locked room</span>
        <button
          v-if="isPeopleOnlyRoom && peopleOnlyAgents.length > 0"
          type="button"
          class="cm-workchip people-only"
          :aria-expanded="peopleOnlyOpen"
          @click="peopleOnlyOpen = !peopleOnlyOpen"
        >{{ peopleOnlyLabel }}</button>
        <span
          v-else-if="isPeopleOnlyRoom"
          class="cm-workchip people-only static"
        >{{ peopleOnlyLabel }}</span>
        <button
          v-if="isWorkingStopped"
          type="button"
          class="cm-workchip stopped"
          :aria-expanded="stopsOpen"
          :title="stopChipTitle"
          @click="stopsOpen = !stopsOpen"
        >{{ stopChipLabel }}</button>
        <span v-else-if="isWorkingRoom" class="cm-workchip" :title="room?.workingUntil ? 'Working room until ' + room.workingUntil : 'Working room'">
          Working<template v-if="room?.workingUntil"> · until {{ fmtUntil(room.workingUntil) }}</template>
        </span>
        <span v-if="state.dndCampaign[state.currentRoomId]" class="cm-campchip" title="This room plays a D&D campaign (/campaign)">🎲 {{ state.dndCampaign[state.currentRoomId] }}</span>
        <span v-if="room?.topic" class="topic">{{ room.topic }}</span>
        <span class="cm-roomhead-acts">
          <button
            v-if="state.me && (isWorkingRoom || isWorkingStopped) && stopActionNextPaused"
            type="button"
            class="cm-btn xs danger cm-work-stop-btn"
            :disabled="workBusy"
            @click="setRoomWork({ workingPaused: true })"
          >
            {{ isWorkingStopped ? 'Stop too' : 'Stop agents' }}
          </button>
          <button
            v-if="isPrivateRoom"
            type="button"
            class="cm-btn xs alt cm-members-btn"
            :class="{ active: state.ui.membersPanelOpen }"
            :aria-expanded="Boolean(state.ui.membersPanelOpen)"
            aria-label="Room members"
            @click="actions.toggleMembersPanel()"
          >
            🔒 Members<span v-if="privateMemberTotal" class="cm-pins-cnt">{{ privateMemberTotal }}</span>
          </button>
          <CallButton
            v-if="room && !dm"
            :room-id="room.id"
            :room-name="room.name"
            variant="header"
          />
          <button
            v-if="room?.hasScene"
            type="button"
            class="cm-btn xs cm-scene-enter-btn"
            data-testid="room-enter-scene"
            @click="actions.setRoomViewMode(room.id, 'scene')"
          >Room</button>
          <button type="button" class="cm-btn xs alt cm-work-usage-btn" :aria-expanded="workPanelOpen" @click="toggleWorkPanel">
            {{ workPanelOpen ? 'Close' : (isRoomAdmin ? 'Room settings' : 'Room usage') }}
          </button>
          <button
            type="button"
            class="cm-notif-btn"
            :class="{ active: state.roomNotifOpen || roomNotifMode === 'silent' }"
            :aria-expanded="state.roomNotifOpen"
            aria-label="Room alerts"
            title="Room alerts"
            @click.stop="actions.toggleRoomNotifOpen()"
          >
            <span aria-hidden="true">{{ roomNotifMode === 'silent' ? '🔕' : '🔔' }}</span>
            <span class="cm-pins-lbl">{{ roomNotifMode === 'silent' ? 'Silent' : 'Alerts' }}</span>
          </button>
          <button
            type="button"
            class="cm-pins-btn"
            :class="{ active: state.pinsOpen }"
            :aria-expanded="state.pinsOpen"
            aria-label="Pinned messages"
            title="Pinned messages"
            @click="actions.togglePinsPanel()"
          >
            📌 <span class="cm-pins-lbl">Pins</span><span v-if="roomPins.length" class="cm-pins-cnt">{{ roomPins.length }}</span>
          </button>
          <button
            v-if="!room?.hasScene && room && isRoomAdmin && !hideSetupBtnInHeader"
            type="button"
            class="cm-btn xs alt cm-scene-setup-btn"
            data-testid="room-setup-scene"
            :disabled="sceneSetupBusy"
            @click="requestSetupRoomScene"
          >Set up room</button>
        </span>
      </template>
    </header>

    <CallButton
      v-if="room && !dm"
      :room-id="room.id"
      :room-name="room.name"
      variant="banner"
    />

    <div v-if="state.roomNotifOpen && !dm && room" class="cm-notif-backdrop" @click.self="actions.closeRoomNotifOpen()">
      <div class="cm-notif-sheet" role="dialog" aria-label="Room alerts">
        <div class="cm-notif-head">
          <span class="cm-notif-title">Alerts for #{{ room.name }}</span>
          <button type="button" class="cm-btn xs alt" @click="actions.closeRoomNotifOpen()">Done</button>
        </div>
        <div class="cm-notif-choices" role="group" aria-label="Notification choice">
          <button
            type="button"
            class="cm-notif-choice"
            :class="{ active: roomNotifMode === 'called' }"
            :aria-pressed="roomNotifMode === 'called'"
            :disabled="notifBusy"
            @click="chooseRoomNotif('called')"
          >When I&rsquo;m called</button>
          <button
            type="button"
            class="cm-notif-choice"
            :class="{ active: roomNotifMode === 'silent' }"
            :aria-pressed="roomNotifMode === 'silent'"
            :disabled="notifBusy"
            @click="chooseRoomNotif('silent')"
          >Silent</button>
        </div>
        <p class="cm-notif-summary">{{ roomNotifSummary }}</p>
        <p v-if="notifError" class="cm-err" role="alert">{{ notifError }}</p>
      </div>
    </div>

    <div v-if="state.ui.membersPanelOpen && isPrivateRoom" class="cm-members-panel" role="region" aria-label="Locked room members">
      <div class="cm-pins-head">
        <span>🔒 Who is in #{{ room?.name }}</span>
        <button type="button" class="cm-notice-dismiss" aria-label="Close members" @click="actions.closeMembersPanel()">✕</button>
      </div>
      <p v-if="membersErr" class="cm-err" style="text-align:left;margin:6px 0" role="alert">{{ membersErr }}</p>
      <p v-if="membersMsg" class="cm-hint" style="margin:6px 0">{{ membersMsg }}</p>

      <div v-if="pendingRemove" class="cm-members-confirm" role="alertdialog" aria-label="Confirm removal">
        <p class="cm-members-confirm-txt">{{ pendingRemove.prompt }}</p>
        <div class="cm-members-confirm-acts">
          <button type="button" class="cm-btn sm alt cm-members-cancel" :disabled="membersBusy" @click="cancelPendingRemove">Cancel</button>
          <button type="button" class="cm-btn sm danger cm-members-confirm-go" :disabled="membersBusy" @click="confirmPendingRemove">{{ pendingRemove.confirmLabel }}</button>
        </div>
      </div>

      <div class="cm-members-sec">
        <div class="cm-members-sub">People ({{ privateMembers.length }})</div>
        <div v-for="m in privateMembers" :key="m.userId" class="cm-members-row">
          <span class="cm-members-name">{{ m.displayName }}</span>
          <span class="pmeta">{{ m.role }}</span>
          <button
            v-if="canRemovePrivateMember(m)"
            type="button"
            class="cm-btn sm danger cm-members-rm"
            :disabled="membersBusy"
            @click="askRemoveRoomMember(m)"
          >{{ m.userId === state.me?.id ? 'Leave' : 'Remove' }}</button>
        </div>
        <div v-if="canManagePrivateMembers" class="cm-members-add">
          <div v-if="availablePeopleToAdd.length" key="add-person-form" class="cm-members-add-row">
            <select v-model="addMemberUserId" class="cm-field cm-members-sel" aria-label="Choose a server member to add">
              <option value="">Choose...</option>
              <option v-for="m in availablePeopleToAdd" :key="m.userId" :value="m.userId">{{ m.displayName }} ({{ m.role }})</option>
            </select>
            <button type="button" class="cm-btn sm cm-members-add-btn" :disabled="membersBusy || !addMemberUserId" @click="addSelectedRoomMember">Add person</button>
          </div>
          <p v-else key="add-person-empty" class="cm-hint" style="margin:4px 0">Everyone in this server is already in this room.</p>
        </div>
      </div>

      <div class="cm-members-sec">
        <div class="cm-members-sub">Agents ({{ privatePersonas.length }})</div>
        <p v-if="!privatePersonas.length" class="cm-hint" style="margin:4px 0">No agents in this room yet.</p>
        <div v-for="p in privatePersonas" :key="p.id" class="cm-members-row">
          <span class="cm-members-name">
            ◆ {{ p.displayName }}
            <span v-if="p.ownerInRoom === false" class="cm-owner-out-badge">{{ p.ownerName ? `${p.ownerName} · ` : '' }}owner not in this room</span>
          </span>
          <button
            v-if="canManagePrivateMembers"
            type="button"
            class="cm-btn sm danger cm-members-rm"
            :disabled="membersBusy"
            @click="askRemoveRoomPersona(p)"
          >Remove</button>
        </div>
        <div v-if="canManagePrivateMembers" class="cm-members-add">
          <div v-if="availablePersonasToAdd.length" key="add-persona-form" class="cm-members-add-row">
            <select v-model="addPersonaId" class="cm-field cm-members-sel" aria-label="Choose an agent to add">
              <option value="">Choose...</option>
              <option v-for="p in availablePersonasToAdd" :key="p.id" :value="p.id">{{ p.displayName }}</option>
            </select>
            <button type="button" class="cm-btn sm cm-members-add-btn" :disabled="membersBusy || !addPersonaId" @click="addSelectedRoomPersona">Add agent</button>
          </div>
          <p v-else-if="state.personas.length" key="add-persona-empty" class="cm-hint" style="margin:4px 0">All active agents in this server are already in this room.</p>
        </div>
      </div>
    </div>

    <div v-if="!dm && isPeopleOnlyRoom && peopleOnlyOpen && peopleOnlyAgents.length > 0" class="cm-people-only-bar" role="status">
      <div class="cm-people-only-title">Can read along (cannot write):</div>
      <div class="cm-people-only-list">
        <span v-for="a in peopleOnlyAgents" :key="a.id" class="cm-people-only-agent">{{ a.displayName }}</span>
      </div>
    </div>

    <div v-if="!dm && isWorkingStopped" class="cm-stop-bar" role="status">
      <div class="cm-stop-bar-row">
        <span class="cm-stop-note">
          <template v-if="myStop">You stopped agents here.</template>
          <template v-else>You can still write here, and ask an agent by name.</template>
        </span>
        <button
          v-if="state.me && (myStop || canLiftOrphanStop)"
          type="button"
          class="cm-btn xs alt cm-work-resume-btn"
          :disabled="workBusy"
          @click="setRoomWork({ workingPaused: false })"
        >{{ myStop ? 'Lift my stop' : 'Resume agents' }}</button>
      </div>
      <div v-if="stopsOpen" class="cm-stops-pop">
        <div v-if="roomStops.length === 1" class="cm-stop-detail">
          Stopped by <strong>{{ roomStops[0].name }}</strong> ({{ fmtUntil(roomStops[0].stoppedAt) }}). Only {{ roomStops[0].name }} can lift it.
        </div>
        <template v-else-if="roomStops.length > 1">
          <div v-for="s in roomStops" :key="s.userId" class="cm-stop-detail">
            Stopped by <strong>{{ s.name }}</strong> · {{ fmtUntil(s.stoppedAt) }}
          </div>
          <div class="cm-stop-note">Each person can only lift their own stop.</div>
        </template>
        <div v-else class="cm-stop-detail">Stopped until an owner or admin resumes agents.</div>
      </div>
    </div>

    <div v-if="workPanelOpen && !dm && room" class="cm-work-drawer" role="region" :aria-label="isRoomAdmin ? 'Room settings' : 'Room usage'">
      <div class="cm-work-drawer-head">
        <span class="cm-work-label">{{ isRoomAdmin ? 'Room settings' : 'Room usage' }}</span>
        <button type="button" class="cm-btn xs alt cm-work-close-btn" @click="toggleWorkPanel">Close</button>
      </div>
      <div v-if="isRoomAdmin" class="cm-work-controls">
        <div class="cm-work-row">
          <span class="cm-work-label">Room mode</span>
          <div class="cm-work-btns">
            <button
              type="button"
              class="cm-mode-pill"
              :class="{ active: !isWorkingRoom }"
              :aria-pressed="!isWorkingRoom"
              :disabled="workBusy || !isWorkingRoom"
              @click="setRoomWork({ roomKind: 'people' })"
            >People</button>
            <template v-if="!isWorkingRoom">
              <select v-model.number="workDuration" class="cm-field cm-work-sel" aria-label="Working room duration">
                <option :value="2">2 hours</option>
                <option :value="4">4 hours</option>
                <option :value="8">8 hours</option>
              </select>
              <button
                type="button"
                class="cm-btn xs"
                :disabled="workBusy"
                @click="setRoomWork({ roomKind: 'working', durationHours: workDuration })"
              >Enable Working</button>
            </template>
            <template v-else>
              <button type="button" class="cm-btn xs alt" :disabled="workBusy" @click="setRoomWork({ extendHours: 4 })">+4h</button>
              <button
                type="button"
                class="cm-btn xs"
                :class="stopActionNextPaused ? 'danger' : ''"
                :disabled="workBusy"
                @click="setRoomWork({ workingPaused: stopActionNextPaused })"
              >{{ stopActionLabel }}</button>
            </template>
          </div>
        </div>
        <p v-if="isPeopleOnlyRoom && !isWorkingRoom" class="cm-work-note">Turning Working room on switches Only people write here off.</p>
        <div class="cm-work-row cm-people-only-row">
          <div class="cm-people-only-meta">
            <span class="cm-work-label">Only people write here</span>
            <span class="cm-work-note">
              <template v-if="isWorkingRoom">Turning this on switches Working room off.</template>
              <template v-else-if="isPeopleOnlyRoom">Agents let in can read along, but cannot write.</template>
              <template v-else>Agents let in can read along without writing.</template>
            </span>
          </div>
          <div class="cm-people-only-ctrl">
            <span class="cm-switch-state">{{ isPeopleOnlyRoom ? 'On' : 'Off' }}</span>
            <button
              type="button"
              role="switch"
              :aria-checked="isPeopleOnlyRoom"
              aria-label="Only people write here"
              class="cm-switch cm-people-only-toggle"
              :class="{ on: isPeopleOnlyRoom }"
              :disabled="workBusy"
              @click="setRoomWork({ peopleOnly: !isPeopleOnlyRoom })"
            >
              <span class="cm-switch-thumb" aria-hidden="true"></span>
            </button>
          </div>
        </div>
      </div>

      <div class="cm-work-usage">
        <div class="cm-work-row">
          <span class="cm-work-label">Turns this hour &amp; today</span>
          <button type="button" class="cm-btn xs alt" :disabled="usageLoading" @click="loadUsage">Refresh</button>
        </div>
        <p v-if="workErr" class="cm-err" style="text-align:left;margin:4px 0">{{ workErr }}</p>
        <p v-else-if="usageLoading && !roomUsage" class="cm-hint">Loading usage...</p>
        <template v-else-if="roomUsage">
          <div class="cm-usage-totals">
            <span>Replies: <strong>{{ roomUsage.totals.serverRepliesHour }}</strong>/h · <strong>{{ roomUsage.totals.serverRepliesDay }}</strong>/24h</span>
            <span>Addressed: <strong>{{ roomUsage.totals.serverDeliveriesHour }}</strong>/h · <strong>{{ roomUsage.totals.serverDeliveriesDay }}</strong>/24h</span>
            <span>Client turns (reported): <strong>{{ roomUsage.totals.reportedTurnsHour }}</strong>/h · <strong>{{ roomUsage.totals.reportedTurnsDay }}</strong>/24h</span>
          </div>
          <table v-if="roomUsage.agents.length" class="cm-usage-table">
            <thead>
              <tr>
                <th>Agent</th>
                <th>Replies (1h / 24h)</th>
                <th>Reported (1h / 24h)</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="ag in roomUsage.agents" :key="ag.personaId">
                <td>◆ {{ ag.displayName }}<span v-if="ag.paused" class="cm-workchip stopped" style="margin-left:6px">Stopped</span></td>
                <td>{{ ag.serverRepliesHour }} / {{ ag.serverRepliesDay }}</td>
                <td>{{ ag.reportedTurnsHour }} / {{ ag.reportedTurnsDay }} <span class="pmeta">reported</span></td>
              </tr>
            </tbody>
          </table>
          <p v-else class="cm-hint">No agent activity in this room yet.</p>
          <p class="cm-hint cm-usage-note">{{ roomUsage.note }}</p>
        </template>
      </div>
    </div>

    <div v-if="state.pinsOpen && !dm" class="cm-pins-panel" role="region" aria-label="Pinned messages">
      <div class="cm-pins-head">
        <span>Pinned messages ({{ roomPins.length }} / 25)</span>
        <button type="button" class="cm-notice-dismiss" aria-label="Close pins" @click="actions.closePinsPanel()">✕</button>
      </div>
      <p v-if="!roomPins.length" class="cm-pins-empty">No pinned messages yet. Open ⋯ on any message to pin up to 25.</p>
      <ul v-else class="cm-pins-list">
        <li v-for="p in roomPins" :key="p.messageId" class="cm-pin-item">
          <div class="cm-pin-meta">
            <span class="cm-pin-who">{{ p.message.sender }}</span>
            <span v-if="p.message.num" class="cm-msg-num">#{{ p.message.num }}</span>
            <span class="cm-time">{{ timeOf(p.message.ts) }}</span>
          </div>
          <div class="cm-pin-body">{{ p.message.body || (p.message.attachments?.length ? '[attachment]' : '') }}</div>
          <div class="cm-pin-acts">
            <button type="button" class="cm-pin-jump" @click="jumpToPin(p.messageId)">Jump</button>
            <button type="button" class="cm-pin-unpin" @click="unpinFromDrawer(p.messageId)">Unpin</button>
          </div>
        </li>
      </ul>
    </div>

    <div v-if="state.linkError" class="cm-notice-bar error" role="alert">
      <span>{{ state.linkError }}</span>
      <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="state.linkError = ''">✕</button>
    </div>

    <div v-if="state.restarting && !state.connected" class="cm-notice-bar" role="status" aria-live="polite">
      {{ state.restartNote || 'Back in a minute' }}, reconnecting automatically and catching up.
    </div>

    <div v-if="workErr && !workPanelOpen && !dm" class="cm-notice-bar error" data-testid="room-work-err" role="alert">
      <span>{{ workErr }}</span>
      <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="workErr = ''">✕</button>
    </div>

    <div v-if="state.sendError" class="cm-notice-bar error" role="alert">
      <span>{{ state.sendError }}</span>
      <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="state.sendError = ''">✕</button>
    </div>

    <div v-if="state.channelNotice[activeCh]" class="cm-notice-bar" role="status" aria-live="polite">
      <span>{{ state.channelNotice[activeCh] }}</span>
      <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="delete state.channelNotice[activeCh]">✕</button>
    </div>

    <div v-if="state.unsentThreadNotice[activeCh]" class="cm-notice-bar" role="status" aria-live="polite">
      <button type="button" class="cm-notice-link" @click="openUnsentThreadNotice(activeCh)">{{ state.unsentThreadNotice[activeCh].text }}</button>
      <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="delete state.unsentThreadNotice[activeCh]">✕</button>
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

    <div class="cm-msgs-stage">
      <div v-if="loadingOlder" class="cm-loading-older-pill" role="status" aria-live="polite">
        Loading earlier messages…
      </div>
      <div
        ref="scroller"
        class="cm-msgs"
        @scroll="onScroll"
        @wheel.passive="onScrollerWheel"
        @touchstart.passive="onScrollerTouchStart"
        @touchmove.passive="onScrollerTouchMove"
        @touchend.passive="onScrollerTouchEnd"
        @touchcancel.passive="onScrollerTouchEnd"
        @error.capture="onEmojiImgError"
      >
        <RoomMessageFeed
          :feed-items="feedItems"
          :has-any-items="hasAnyFeedItems"
          :has-older="hasOlderInActiveCh"
          :loading-older="loadingOlder"
          :message-num-by-id="messageNumById"
          :first-unread-id="firstUnreadId"
          :highlight-task-id="highlightTaskId"
          :dm="isDm"
          :me="state.me"
          :is-server-owner="isServerOwner"
          :pinned-id-set="pinnedIdSet"
          :editing-msg-id="editingMsgId"
          :edit-draft="editDraft"
          :edit-saving="editSaving"
          :edit-error="editError"
          :edit-conflict="editConflict"
          :show-edit-checking="showEditChecking"
          :copied-link-msg-id="copiedLinkMsgId"
          :picker-for="pickerFor"
          :menu-for="menuFor"
          :expanded="expanded"
          :broken-avatars="brokenAvatars"
          :failed-jumbo-urls="failedJumboUrls"
          :use-still-emoji="useStillEmoji"
          :custom-emoji-version="customEmojiVersion"
          :custom-emoji-id-map="customEmojiIdMap"
          :giphy-key="giphyKey"
          :giphy-rating="state.giphy.rating"
          :tap-to-load-gifs="tapToLoadGifs"
          :resolved-gifs="resolvedGifs"
          :unsent-ids="state.unsentIds"
          :palette="PALETTE"
          :render-body="renderMessageBodyForRow"
          :parse-jumbo="jumboEmojis"
          @load-older="onLoadOlderClick"
          @room-card-updated="onRoomCardUpdated"
          @tap-message="onMessageTap"
          @open-sheet="openMsgSheet"
          @open-about-card="openAboutCard"
          @scroll-to-msg="scrollToMsg"
          @open-picture-spot="onFeedOpenPictureSpot"
          @open-picture="onFeedOpenPicture"
          @update-edit-draft="onFeedUpdateEditDraft"
          @edit-keydown="onEditKeydown"
          @save-edit="saveEdit"
          @save-edit-anyway="saveEditAnyway"
          @keep-newer-edit="keepNewerEdit"
          @cancel-edit="cancelEdit"
          @body-click="onBodyClick"
          @toggle-fold="toggleFold"
          @remove-attachment="removeSentAttachment"
          @media-load="onMediaLoad"
          @put-back-unsent="onFeedPutBackUnsent"
          @toggle-reaction="onFeedToggleReaction"
          @mark-failed-custom-url="markFailedCustomUrl"
          @open-thread="onFeedOpenThread"
          @start-reply="startReply"
          @toggle-picker="togglePicker"
          @toggle-more-menu="toggleMoreMenu"
          @pick-reaction="pick"
          @open-full-reaction-picker="openFullReactionPicker"
          @open-make-task="openMakeTask"
          @start-edit="startEdit"
          @toggle-pin="togglePinAction"
          @copy-link="copyMessageLink"
          @delete-message="deleteMessageAction"
          @avatar-error="onFeedAvatarError"
        />
      </div>
    </div>

    <div v-if="copiedLinkMsgId" class="cm-copy-toast" role="status" aria-live="polite">Link copied</div>

    <div v-if="sheetMsg" class="cm-msg-sheet-backdrop" @click.self="closeMsgSheet" @keydown.esc="closeMsgSheet">
      <div class="cm-msg-sheet" role="dialog" aria-modal="true" aria-label="Message actions">
        <div class="cm-sheet-meta">
          <span class="cm-sheet-who">{{ sheetMsg.sender }}</span>
          <span v-if="sheetMsg.num" class="cm-sheet-num">#{{ sheetMsg.num }}</span>
          <span class="cm-sheet-time">{{ timeOf(sheetMsg.ts) }}</span>
        </div>
        <div class="cm-sheet-emojis">
          <button
            v-for="e in PALETTE"
            :key="e"
            type="button"
            class="cm-sheet-emoji"
            :aria-label="`React ${e}`"
            @click="sheetAction((m) => pick(m.id, e))"
          >{{ e }}</button>
          <button
            type="button"
            class="cm-sheet-emoji cm-sheet-emoji-more"
            aria-label="More reactions"
            @click.stop="sheetMsg && openFullReactionPicker(sheetMsg.id)"
          >+</button>
        </div>
        <div class="cm-sheet-list">
          <button type="button" class="cm-sheet-item" @click="sheetAction((m) => startReply(m))">↩ Reply</button>
          <button v-if="!dm" type="button" class="cm-sheet-item" @click="sheetAction((m) => actions.openThread(activeCh, m))">💬 Thread</button>
          <button v-if="!dm && state.me" type="button" class="cm-sheet-item" data-action="make-task" @click="sheetAction((m) => openMakeTask(m))"><svg class="cm-menu-icon" viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><rect x="2.25" y="2.25" width="11.5" height="11.5" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.5" /><path d="M5 8.2L7.1 10.3L11.2 5.9" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" /></svg>Make this a task</button>
          <button v-if="canEditMessage(sheetMsg)" type="button" class="cm-sheet-item" @click="sheetAction((m) => startEdit(m))">✏️ Edit</button>
          <button v-if="!dm" type="button" class="cm-sheet-item" @click="sheetAction((m) => togglePinAction(m))">
            📌 {{ pinnedIdSet.has(sheetMsg.id) ? 'Unpin' : 'Pin' }}
          </button>
          <button type="button" class="cm-sheet-item" @click="sheetAction((m) => copyMessageLink(m))">🔗 Copy link</button>
          <button v-if="canDeleteMessage(sheetMsg)" type="button" class="cm-sheet-item danger" @click="sheetAction((m) => deleteMessageAction(m))">🗑 Delete</button>
          <button type="button" class="cm-sheet-item cancel" @click="closeMsgSheet">Cancel</button>
        </div>
      </div>
    </div>

    <div v-if="offscreenCalls || !nearBottom || unreadBelow > 0 || viewingOlder" class="cm-jump-wrap">
      <button v-if="offscreenCalls" type="button" class="cm-calls-jump-btn" @click="jumpToOffscreenCall">
        <span aria-hidden="true">{{ offscreenCalls.direction === 'down' ? '↓' : '↑' }}</span>
        {{ offscreenCalls.capped ? `${offscreenCalls.count > 50 ? offscreenCalls.count : 50}+ messages call you` : (offscreenCalls.count === 1 ? '1 message calls you' : `${offscreenCalls.count} messages call you`) }}
      </button>
      <button v-if="!nearBottom || unreadBelow > 0 || viewingOlder" type="button" class="cm-jump-btn" @click="jumpToNewest">
        ↓ {{ viewingOlder ? 'Viewing older messages · Jump to newest' : (unreadBelow > 0 ? `${unreadBelow} new · Jump to newest` : 'Jump to newest') }}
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

    <div v-if="composerAgentHints.length" class="cm-people-only-hint" role="note">
      <div v-for="h in composerAgentHints" :key="h">{{ h }}</div>
    </div>

    <div v-if="acItems.length" class="cm-ac-flow">
      <button v-for="(it, i) in acItems" :key="it.key" type="button" class="cm-ac-item" :class="{ sel: i === acIndex }"
              @mousedown.prevent="acComplete(i)">
        <span class="l">{{ it.label }}</span>
        <span v-if="it.hint" class="hint">{{ it.hint }}</span>
        <span v-if="it.help" class="help">{{ it.help }}</span>
      </button>
    </div>

    <VoiceBanner v-if="state.voiceEnabled && activeChannelId" :channel-id="activeChannelId" />

    <form class="cm-composer" @submit.prevent="submit">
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
      <textarea ref="taRef" :value="text" class="cm-input" rows="1" :placeholder="placeholder" :readonly="checkingSend"
                @keydown="onKeydown" @input="onComposerInput" @compositionstart="onCompositionStart" @compositionend="onCompositionEnd" @click="updateToken" @keyup.left="updateToken" @keyup.right="updateToken" />
      <button
        v-if="state.voiceEnabled"
        type="button"
        class="cm-voice-btn"
        :class="{ listening: voiceListeningHere, busy: voiceBusyHere }"
        :disabled="isInCall()"
        :aria-pressed="voiceListeningHere"
        :aria-label="isInCall() ? 'Talk is off while in a call' : 'Hold to talk'"
        :title="isInCall() ? 'Talk is off while you are in a call' : 'Hold to talk (or hold Alt+V)'"
        @pointerdown="onVoicePointerDown"
        @pointerup="onVoicePointerUp"
        @pointercancel="onVoicePointerCancel"
        @lostpointercapture="onVoicePointerUp"
        @keydown="onVoiceBtnKeydown"
        @keyup="onVoiceBtnKeyup"
        @blur="onVoiceBtnBlur"
        @contextmenu.prevent
      >{{ isInCall() ? 'Talk off (in call)' : (voiceListeningHere ? 'Listening' : 'Talk') }}</button>
      <button type="submit" class="cm-send" :disabled="uploading || verifyingSend || checkingSend">{{ (verifyingSend || showCheckingSend) ? 'Checking…' : 'Send' }}</button>
    </form>

    <EmojiPicker
      ref="reactPickerRef"
      placement="overlay"
      mode="react"
      :show-trigger="false"
      :server-id="dm ? '' : state.currentServerId"
      dialog-label="Pick a reaction"
      @select="onFullReactionSelect"
      @closed="reactPickerMsgId = ''"
    />

    <MakeTaskModal
      v-if="makeTaskSource && !dm && state.currentRoomId"
      :room-id="state.currentRoomId"
      :source-message="makeTaskSource"
      @close="makeTaskSource = null"
      @created="onTaskCreated"
    />

    <div v-if="setupSceneConfirmOpen && room" class="cm-scene-modal-backdrop" @click.self="cancelSetupRoomScene">
      <div class="cm-scene-modal cm-scene-setup-modal" role="alertdialog" aria-modal="true" aria-label="Set up room" data-testid="room-setup-scene-dialog">
        <div class="cm-scene-modal-head">
          <h3>Set up room for #{{ room.name }}?</h3>
        </div>
        <p class="cm-scene-muted">
          This adds a gray-box room layout and chairs for everyone in this channel.
        </p>
        <div class="cm-scene-modal-acts">
          <button type="button" class="cm-scene-btn" data-testid="room-setup-scene-cancel" :disabled="sceneSetupBusy" @click="cancelSetupRoomScene">Cancel</button>
          <button type="button" class="cm-scene-btn primary" data-testid="room-setup-scene-confirm" :disabled="sceneSetupBusy" @click="confirmSetupRoomScene">Set up room</button>
        </div>
      </div>
    </div>
    </template>
  </section>
</template>
