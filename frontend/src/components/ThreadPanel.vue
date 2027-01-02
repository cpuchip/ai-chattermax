<script setup lang="ts">
import { ref, reactive, computed, watch, nextTick, onMounted, onUnmounted } from 'vue'
import { state, actions, OFFLINE_SEND_NOTICE } from '../store'
import type { Message } from '../api'
import { messageCallsMe, renderThreadMentions } from '../lib/markdown'
import { isElementUncovered, isUserAttending, subscribeAttention } from '../lib/attention'
import AttachmentList from './AttachmentList.vue'
import { safeAvatarUrl } from '../lib/avatar'
import VoiceBanner from './VoiceBanner.vue'
import { isInCall } from '../lib/callSession'
import {
  voiceState,
  beginVoiceHold,
  endVoiceHold,
  cancelVoiceHold,
  clearSuggestions,
  stopCountdown,
  registerVoiceComposer,
} from '../lib/voiceSession'

const brokenAvatars = reactive<Record<string, boolean>>({})

const active = computed(() => state.activeThread)
const root = computed(() => {
  const id = active.value?.rootId
  if (!id) return null
  return state.threadRoots[id] ?? state.messages[active.value!.roomId]?.find((m) => m.id === id) ?? null
})
const replies = computed(() => {
  const id = active.value?.rootId
  return id ? (state.threadMessages[id] ?? []) : []
})
const liveReplyCount = computed(() => {
  const loaded = replies.value.filter((m) => !m.deletedAt && !m.id.startsWith('local-')).length
  const srv = root.value?.thread?.count ?? 0
  return srv > replies.value.length ? srv : loaded
})

const isRoomAdmin = computed(() => {
  if (!state.me) return false
  const srv = actions.currentServer()
  if (srv && srv.ownerUserId === state.me.id) return true
  const meReg = state.registry.find((m) => m.userId === state.me!.id)
  return meReg?.role === 'owner' || meReg?.role === 'admin'
})

function canEditReply(m: Message): boolean {
  return !!state.me && !m.deletedAt && !m.id.startsWith('local-') && m.senderKind === 'human' && m.senderId === state.me.id
}

function canDeleteReply(m: Message): boolean {
  if (!state.me || m.deletedAt || m.id.startsWith('local-')) return false
  if (m.senderKind === 'human' && m.senderId === state.me.id) return true
  return isRoomAdmin.value
}

const editingId = ref('')
const editDraft = ref('')
const editSaving = ref(false)
const editError = ref('')
const lastAttemptedEdit = ref<{ id: string; body: string } | null>(null)
const editExpectedEditedAt = ref('')
const editConflict = ref<{ latestBody: string; latestEditedAt: string } | null>(null)

function startEditReply(m: Message) {
  editingId.value = m.id
  editDraft.value = m.body
  editError.value = ''
  editExpectedEditedAt.value = m.editedAt ?? ''
  editConflict.value = null
  lastAttemptedEdit.value = null
}

function cancelEditReply() {
  editingId.value = ''
  editDraft.value = ''
  editError.value = ''
  showEditChecking.value = false
  editExpectedEditedAt.value = ''
  editConflict.value = null
  lastAttemptedEdit.value = null
}

watch(
  () => {
    if (!editingId.value) return null
    const live = replies.value.find((x) => x.id === editingId.value)
    return live ? { id: live.id, body: live.body, editedAt: live.editedAt, deletedAt: live.deletedAt } : null
  },
  (live) => {
    if (!editingId.value || !live) return
    if (live.deletedAt) {
      cancelEditReply()
      return
    }
    const attempted = lastAttemptedEdit.value
    if (attempted && attempted.id === live.id && live.body.trim() === attempted.body) {
      if (editDraft.value.trim() === attempted.body) {
        cancelEditReply()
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

async function saveEditReply(m: Message) {
  if (!active.value || editSaving.value) return
  const next = editDraft.value.trim()
  if (!next) {
    editError.value = 'Message cannot be empty.'
    return
  }
  if (!state.connected) {
    editError.value = OFFLINE_SEND_NOTICE
    return
  }
  const expectedRoom = active.value.roomId
  const expectedRoot = active.value.rootId
  const expectedEditId = editingId.value
  editSaving.value = true
  editError.value = ''
  lastAttemptedEdit.value = { id: m.id, body: next }
  if (actions.isCheckingLiveness()) {
    const labelTimer = setTimeout(() => {
      if (editSaving.value) showEditChecking.value = true
    }, 300)
    const ok = await actions.waitForLiveness()
    clearTimeout(labelTimer)
    showEditChecking.value = false
    if (
      !active.value ||
      active.value.roomId !== expectedRoom ||
      active.value.rootId !== expectedRoot ||
      editingId.value !== expectedEditId
    ) {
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
    await actions.editMessage(active.value.roomId, false, m.id, next, editExpectedEditedAt.value)
    cancelEditReply()
  } catch (e: unknown) {
    const apiErr = e as { status?: number; data?: { code?: string; message?: Message } }
    if (apiErr?.status === 409 && apiErr.data?.code === 'edit_conflict' && apiErr.data.message) {
      const latest = apiErr.data.message
      editConflict.value = {
        latestBody: latest.body,
        latestEditedAt: latest.editedAt ?? '',
      }
      editError.value = ''
      lastAttemptedEdit.value = null
      return
    }
    const live = replies.value.find((x) => x.id === m.id)
    if (live && live.deletedAt) {
      cancelEditReply()
      return
    }
    if (live && live.body.trim() === next) {
      if (editDraft.value.trim() === next) {
        cancelEditReply()
      } else {
        editExpectedEditedAt.value = live.editedAt ?? ''
        editConflict.value = null
        editError.value = ''
        lastAttemptedEdit.value = null
      }
      return
    }
    editError.value = e instanceof Error ? e.message : 'Could not save edit.'
  } finally {
    editSaving.value = false
  }
}

async function saveEditReplyAnyway(m: Message) {
  if (!editConflict.value || editSaving.value || !editDraft.value.trim()) return
  editExpectedEditedAt.value = editConflict.value.latestEditedAt
  editConflict.value = null
  await saveEditReply(m)
}

function onEditKeydown(e: KeyboardEvent, m: Message) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    cancelEditReply()
    return
  }
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault()
    if (editConflict.value) return
    void saveEditReply(m)
  }
}

const deletingReplyIds = new Set<string>()

async function deleteReply(m: Message) {
  if (!active.value || deletingReplyIds.has(m.id)) return
  if (!state.connected) {
    state.sendError = OFFLINE_SEND_NOTICE
    return
  }
  if (typeof window !== 'undefined' && !window.confirm('Delete this reply?')) return
  deletingReplyIds.add(m.id)
  try {
    await actions.deleteMessage(active.value.roomId, false, m.id)
    if (editingId.value === m.id) cancelEditReply()
  } catch (e: unknown) {
    const live = replies.value.find((x) => x.id === m.id)
    if (!live || live.deletedAt) {
      if (editingId.value === m.id) cancelEditReply()
      return
    }
    state.sendError = e instanceof Error ? e.message : 'Could not delete reply.'
  } finally {
    deletingReplyIds.delete(m.id)
  }
}

const draft = ref(active.value?.rootId ? (state.threadDrafts[active.value.rootId] ?? '') : '')
const replyError = ref('')
const checkingReply = ref(false)
const showCheckingReply = ref(false)
let replyWaitSeq = 0
const listRef = ref<HTMLElement | null>(null)
const inputRef = ref<HTMLTextAreaElement | null>(null)

const mentionNotifMsgIds = computed(() => {
  const set = new Set<string>()
  for (const n of state.notifications) {
    if (n.kind === 'mention' && n.messageId) set.add(n.messageId)
  }
  return set
})

function isCallsMe(m: Message | null | undefined): boolean {
  return messageCallsMe(m, state.me?.id ?? '', mentionNotifMsgIds.value)
}

function renderThreadBody(m: Message): string {
  return renderThreadMentions(m.body, { callsMe: isCallsMe(m), meName: state.me?.displayName })
}

watch(draft, (val) => {
  const rid = active.value?.rootId
  if (!rid) return
  if ((state.threadDrafts[rid] ?? '') === val) return
  if (val) state.threadDrafts[rid] = val
  else delete state.threadDrafts[rid]
  actions.persistThreadDraft(rid)
})

watch(
  () => (active.value?.rootId ? (state.threadDrafts[active.value.rootId] ?? '') : ''),
  (storeVal) => {
    if (storeVal === draft.value) return
    draft.value = storeVal
    nextTick(() => {
      const el = inputRef.value
      if (!el) return
      if (el.value !== storeVal) el.value = storeVal
      const end = storeVal.length
      el.focus()
      el.setSelectionRange?.(end, end)
    })
  },
)

watch(
  () => state.connected,
  (isConnected) => {
    if (!isConnected) return
    if (replyError.value === OFFLINE_SEND_NOTICE) replyError.value = ''
    if (editError.value === OFFLINE_SEND_NOTICE) editError.value = ''
    if (state.sendError === OFFLINE_SEND_NOTICE) state.sendError = ''
  },
)

function timeOf(iso: string) {
  try {
    return new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  } catch {
    return ''
  }
}

function initial(name: string) {
  return (name || '?').slice(0, 1).toUpperCase()
}

const jumpedInThread = ref(false)

let threadCallReadTimer: ReturnType<typeof setTimeout> | undefined
let stopThreadAttention: (() => void) | null = null

function cancelThreadCallRead() {
  if (threadCallReadTimer !== undefined) {
    clearTimeout(threadCallReadTimer)
    threadCallReadTimer = undefined
  }
}

function checkVisibleThreadCalls() {
  const act = active.value
  const container = listRef.value
  if (!act || !container || state.highlightThreadMessageId) return
  if (!isUserAttending()) return
  const cRect = container.getBoundingClientRect()
  if (cRect.height <= 0) return
  const unread = state.notifications.filter(
    (n) =>
      !n.readAt &&
      n.kind === 'mention' &&
      n.roomId === act.roomId &&
      (n.threadRootId === act.rootId || n.messageId === act.rootId),
  )
  if (!unread.length) return
  const seenIds: string[] = []
  for (const n of unread) {
    const el = (
      n.messageId === act.rootId
        ? container.querySelector('.cm-thread-root')
        : container.querySelector(`[data-thread-msg-id="${CSS.escape(n.messageId)}"]`)
    ) as HTMLElement | null
    if (!el) continue
    if (isElementUncovered(el, cRect)) {
      seenIds.push(n.id)
    }
  }
  if (seenIds.length > 0) {
    void actions.markNotificationsRead(seenIds)
  }
}

function scheduleThreadCallRead() {
  cancelThreadCallRead()
  threadCallReadTimer = setTimeout(() => {
    threadCallReadTimer = undefined
    checkVisibleThreadCalls()
  }, 250)
}

function onThreadScroll() {
  const el = listRef.value
  if (!el) return
  const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 36
  if (atBottom && !state.highlightThreadMessageId) {
    jumpedInThread.value = false
  }
  scheduleThreadCallRead()
}

function scrollToEnd() {
  if (state.highlightThreadMessageId || jumpedInThread.value) return
  nextTick(() => {
    if (state.highlightThreadMessageId || jumpedInThread.value) return
    const el = listRef.value
    if (el) el.scrollTop = el.scrollHeight
  })
}

async function tryScrollToHighlightedThreadMsg() {
  const targetId = state.highlightThreadMessageId
  if (!targetId || !active.value) return
  jumpedInThread.value = true
  await nextTick()
  const container = listRef.value
  if (!container) return
  const el = (
    container.querySelector(`[data-thread-msg-id="${CSS.escape(targetId)}"]`) ??
    (targetId === active.value.rootId ? container.querySelector('.cm-thread-root') : null)
  ) as HTMLElement | null
  if (!el) {
    // Once the thread has finished loading without the target reply, give up so
    // future replies and the user's own reply still scroll into view.
    const inLoaded = targetId === active.value.rootId
      ? Boolean(root.value)
      : replies.value.some((m) => m.id === targetId)
    if (!state.threadLoading && !inLoaded) {
      state.highlightThreadMessageId = ''
      jumpedInThread.value = false
    }
    return
  }
  el.scrollIntoView?.({ behavior: 'auto', block: 'center' })
  el.classList.add('cm-flash')
  setTimeout(() => el.classList.remove('cm-flash'), 1800)
  state.highlightThreadMessageId = ''
}

watch(
  () => active.value?.rootId,
  (rid) => {
    draft.value = rid ? (state.threadDrafts[rid] ?? '') : ''
    replyWaitSeq++
    checkingReply.value = false
    showCheckingReply.value = false
    if (state.highlightThreadMessageId) {
      jumpedInThread.value = true
      void tryScrollToHighlightedThreadMsg()
    } else {
      jumpedInThread.value = false
      scrollToEnd()
      nextTick(() => inputRef.value?.focus())
    }
  },
)

watch(
  () => [state.highlightThreadMessageId, replies.value.length, state.threadLoading] as const,
  ([targetId, newLen], prev) => {
    const oldLen = prev?.[1] ?? 0
    if (targetId) {
      void tryScrollToHighlightedThreadMsg()
    } else if (!jumpedInThread.value && newLen > oldLen) {
      scrollToEnd()
    }
  },
  { immediate: true },
)

function performReplySubmit(roomId: string, rootId: string) {
  if (!active.value || active.value.roomId !== roomId || active.value.rootId !== rootId) return
  if (inputRef.value && inputRef.value.value !== draft.value) {
    draft.value = inputRef.value.value
  }
  const text = draft.value.trim()
  if (!text) return
  if (!state.connected) {
    replyError.value = OFFLINE_SEND_NOTICE
    state.sendError = OFFLINE_SEND_NOTICE
    return
  }
  replyError.value = ''
  jumpedInThread.value = false
  actions.sendThreadReply(roomId, rootId, text)
  draft.value = ''
  delete state.threadDrafts[rootId]
  actions.persistThreadDraft(rootId)
  if (inputRef.value) inputRef.value.value = ''
  scrollToEnd()
}

function submitReply() {
  if (!active.value || checkingReply.value) return
  if (inputRef.value && inputRef.value.value !== draft.value) {
    draft.value = inputRef.value.value
  }
  const text = draft.value.trim()
  if (!text) return
  const roomId = active.value.roomId
  const rootId = active.value.rootId
  if (!state.connected) {
    replyError.value = OFFLINE_SEND_NOTICE
    state.sendError = OFFLINE_SEND_NOTICE
    return
  }
  if (actions.isCheckingLiveness()) {
    const seq = ++replyWaitSeq
    checkingReply.value = true
    showCheckingReply.value = false
    const labelTimer = setTimeout(() => {
      if (checkingReply.value && seq === replyWaitSeq) showCheckingReply.value = true
    }, 300)
    void actions.waitForLiveness().then((ok) => {
      clearTimeout(labelTimer)
      if (seq !== replyWaitSeq) return
      checkingReply.value = false
      showCheckingReply.value = false
      if (!active.value || active.value.roomId !== roomId || active.value.rootId !== rootId) return
      if (!ok) {
        replyError.value = OFFLINE_SEND_NOTICE
        state.sendError = OFFLINE_SEND_NOTICE
        return
      }
      performReplySubmit(roomId, rootId)
    })
    return
  }
  performReplySubmit(roomId, rootId)
}

const threadVoiceListening = computed(() =>
  Boolean(active.value) &&
  voiceState.phase === 'listening' &&
  voiceState.targetChannelId === active.value!.roomId &&
  voiceState.targetThreadRootId === active.value!.rootId,
)
let threadVoicePointerId: number | null = null
let threadVoiceKeyHeld = false
const isThreadComposing = ref(false)
let pendingThreadVoiceWhileComposing: string[] = []
let unregisterThreadVoiceComposer: (() => void) | null = null

function applyThreadVoiceToVisibleComposer(spokenText: string): boolean {
  const curActive = active.value
  if (!curActive) return false
  const clean = spokenText.trim()
  if (!clean) return false
  if (isThreadComposing.value) {
    pendingThreadVoiceWhileComposing.push(clean)
    return false
  }
  const el = inputRef.value
  const cur = el ? el.value : draft.value
  const focused = Boolean(el && document.activeElement === el)
  const selStart = el?.selectionStart ?? cur.length
  const selEnd = el?.selectionEnd ?? cur.length
  const nextVal = cur.trim() ? `${cur.trimEnd()} ${clean}` : clean
  draft.value = nextVal
  if (el && el.value !== nextVal) {
    el.value = nextVal
  }
  if (focused && el) {
    const caretStart = cur.length > 0 ? selStart : nextVal.length
    const caretEnd = cur.length > 0 ? selEnd : nextVal.length
    try { el.setSelectionRange?.(caretStart, caretEnd) } catch { /* ignore */ }
  }
  state.threadDrafts[curActive.rootId] = nextVal
  state.spokenDrafts[`thread:${curActive.rootId}`] = { rawText: clean, spoken: true }
  actions.persistThreadDraft(curActive.rootId)
  return Boolean(el && el.value.trim() === nextVal.trim())
}

watch(
  () => (active.value ? `${active.value.roomId}|${active.value.rootId}` : ''),
  () => {
    unregisterThreadVoiceComposer?.()
    unregisterThreadVoiceComposer = null
    pendingThreadVoiceWhileComposing = []
    const curActive = active.value
    if (!curActive) return
    unregisterThreadVoiceComposer = registerVoiceComposer(
      curActive.roomId,
      {
        insertSpoken: (spoken) => applyThreadVoiceToVisibleComposer(spoken),
        getVisibleState: () => {
          const el = inputRef.value
          if (!el) return null
          return { value: el.value, composing: isThreadComposing.value }
        },
        clearAfterSend: () => {
          draft.value = ''
          if (inputRef.value) inputRef.value.value = ''
        },
      },
      curActive.rootId,
    )
  },
  { immediate: true },
)

function onThreadVoiceDown(e: PointerEvent) {
  if (!active.value || !state.voiceEnabled || isInCall() || e.button > 0) return
  e.preventDefault()
  const btn = e.currentTarget as HTMLElement | null
  try { btn?.setPointerCapture?.(e.pointerId) } catch { /* ignore */ }
  threadVoicePointerId = e.pointerId
  const liveText = inputRef.value ? inputRef.value.value : draft.value
  beginVoiceHold({
    channelId: active.value.roomId,
    threadRootId: active.value.rootId,
    existingDraftText: liveText,
    eventTrusted: e.isTrusted,
  })
}

function onThreadVoiceUp(e: PointerEvent) {
  if (threadVoicePointerId !== null && e.pointerId !== threadVoicePointerId) return
  const btn = e.currentTarget as HTMLElement | null
  try { if (threadVoicePointerId !== null) btn?.releasePointerCapture?.(threadVoicePointerId) } catch { /* ignore */ }
  threadVoicePointerId = null
  endVoiceHold({ eventTrusted: e.isTrusted })
}

function onThreadVoiceCancel(e: PointerEvent) {
  if (threadVoicePointerId !== null && e.pointerId !== threadVoicePointerId) return
  threadVoicePointerId = null
  cancelVoiceHold(false)
}

function onThreadVoiceKeydown(e: KeyboardEvent) {
  if (!active.value || !state.voiceEnabled || isInCall()) return
  if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) {
    e.preventDefault()
    threadVoiceKeyHeld = true
    const liveText = inputRef.value ? inputRef.value.value : draft.value
    beginVoiceHold({
      channelId: active.value.roomId,
      threadRootId: active.value.rootId,
      existingDraftText: liveText,
      eventTrusted: e.isTrusted,
    })
  }
}

function onThreadVoiceKeyup(e: KeyboardEvent) {
  if ((e.key === ' ' || e.key === 'Enter') && threadVoiceKeyHeld) {
    e.preventDefault()
    threadVoiceKeyHeld = false
    endVoiceHold({ eventTrusted: e.isTrusted })
  }
}

function onThreadVoiceBtnBlur() {
  if (threadVoiceKeyHeld) {
    threadVoiceKeyHeld = false
    cancelVoiceHold(false)
  }
}

function onThreadVoiceWindowKeyup(e: KeyboardEvent) {
  if (threadVoiceKeyHeld && (e.key === ' ' || e.key === 'Enter')) {
    threadVoiceKeyHeld = false
    endVoiceHold({ eventTrusted: e.isTrusted })
  }
}

function onThreadCompositionStart() {
  isThreadComposing.value = true
  stopCountdown('composing')
}

function onThreadCompositionEnd(e: CompositionEvent) {
  isThreadComposing.value = false
  const el = e.target as HTMLTextAreaElement | null
  if (!el) return
  draft.value = el.value
  if (pendingThreadVoiceWhileComposing.length) {
    const queued = pendingThreadVoiceWhileComposing.splice(0)
    for (const chunk of queued) applyThreadVoiceToVisibleComposer(chunk)
  }
}

function onThreadVoiceBlur() {
  threadVoicePointerId = null
  threadVoiceKeyHeld = false
}

function onThreadDraftInput(e: Event) {
  const val = (e.target as HTMLTextAreaElement).value
  stopCountdown('typing')
  draft.value = val
  if (active.value) {
    if (val) state.threadDrafts[active.value.rootId] = val
    else delete state.threadDrafts[active.value.rootId]
    actions.persistThreadDraft(active.value.rootId)
  }
  if (active.value && !val.trim() && state.spokenDrafts[`thread:${active.value.rootId}`]) {
    actions.discardSpokenDraft(active.value.roomId, active.value.rootId)
    clearSuggestions()
  }
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    if (!draft.value.trim()) {
      actions.closeThread()
    }
    return
  }
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault()
    submitReply()
  }
}

function onDocKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && active.value) {
    if (editingId.value) {
      cancelEditReply()
      return
    }
    if (!draft.value.trim()) {
      actions.closeThread()
    }
  }
}

watch(
  () => [
    active.value?.rootId ?? '',
    replies.value.length,
    state.ui.drawer,
    state.activePicture?.attachment?.id ?? '',
    state.notifications.map((n) => `${n.id}:${n.readAt ? 1 : 0}`).join(','),
  ] as const,
  () => {
    scheduleThreadCallRead()
  },
  { immediate: true },
)

onMounted(() => {
  document.addEventListener('keydown', onDocKeydown)
  window.addEventListener('keyup', onThreadVoiceWindowKeyup)
  window.addEventListener('blur', onThreadVoiceBlur)
  stopThreadAttention = subscribeAttention(
    () => scheduleThreadCallRead(),
    () => cancelThreadCallRead(),
  )
})
onUnmounted(() => {
  unregisterThreadVoiceComposer?.()
  unregisterThreadVoiceComposer = null
  pendingThreadVoiceWhileComposing = []
  stopThreadAttention?.()
  stopThreadAttention = null
  cancelThreadCallRead()
  document.removeEventListener('keydown', onDocKeydown)
  window.removeEventListener('keyup', onThreadVoiceWindowKeyup)
  window.removeEventListener('blur', onThreadVoiceBlur)
  if (threadVoicePointerId !== null || threadVoiceKeyHeld) {
    threadVoicePointerId = null
    threadVoiceKeyHeld = false
    cancelVoiceHold(false)
  }
})
</script>

<template>
  <aside
    v-if="active"
    class="cm-thread-panel"
    role="region"
    aria-label="Thread"
  >
    <header class="cm-thread-head">
      <div class="cm-thread-title-wrap">
        <div class="cm-thread-title">Thread</div>
        <div v-if="root" class="cm-thread-sub">
          Started by {{ root.sender }}<template v-if="root.num"> · #{{ root.num }}</template>
        </div>
      </div>
      <button
        type="button"
        class="cm-thread-close"
        aria-label="Close thread"
        @click="actions.closeThread()"
      >✕</button>
    </header>

    <div v-if="state.threadNotice" class="cm-thread-notice" role="alert">
      <span>{{ state.threadNotice }}</span>
      <button type="button" class="cm-notice-dismiss" aria-label="Dismiss" @click="state.threadNotice = ''">✕</button>
    </div>

    <div ref="listRef" class="cm-thread-body" @scroll="onThreadScroll">
      <div v-if="root" class="cm-thread-root" :class="{ 'calls-me': isCallsMe(root) }">
        <div class="cm-thread-meta">
          <span class="cm-thread-ava" :class="{ persona: root.senderKind === 'persona' }">
            <img
              v-if="safeAvatarUrl(root.senderAvatar) && !brokenAvatars[safeAvatarUrl(root.senderAvatar)]"
              :src="safeAvatarUrl(root.senderAvatar)"
              alt=""
              class="cm-ava-img"
              @error="brokenAvatars[safeAvatarUrl(root.senderAvatar)] = true"
            />
            <template v-else>{{ root.senderKind === 'persona' ? '◆' : initial(root.sender) }}</template>
          </span>
          <span class="cm-thread-who" :class="{ persona: root.senderKind === 'persona' }">{{ root.sender }}</span>
          <span v-if="root.senderKind === 'persona'" class="cm-badge">agent</span>
          <span class="cm-thread-time">{{ timeOf(root.ts) }}</span>
          <span v-if="isCallsMe(root)" class="cm-calls-me-badge" title="Calls you"><span aria-hidden="true">@</span><span class="sr-only">calls you</span></span>
        </div>
        <div v-if="root.body" class="cm-thread-text" v-html="renderThreadBody(root)" />
        <div v-else-if="!root.attachments?.length" class="cm-thread-removed">Message removed</div>
        <AttachmentList
          v-if="root.attachments?.length"
          :attachments="root.attachments"
          :can-remove="false"
          :giphy-key="state.giphy.enabled ? (state.giphy.apiKey || '') : ''"
          :giphy-rating="state.giphy.rating"
          :interactive-open="true"
          @open-picture="(att) => actions.openPicture(active!.roomId, root!.id, root!.sender, att)"
        />
      </div>

      <div class="cm-thread-sep">
        <span>{{ liveReplyCount === 1 ? '1 reply' : `${liveReplyCount} replies` }}</span>
      </div>

      <p v-if="state.threadLoading && !replies.length" class="cm-thread-empty">Loading thread…</p>
      <p v-else-if="!replies.length" class="cm-thread-empty">No replies yet. Start the side conversation below.</p>

      <div
        v-for="m in replies"
        :key="m.id"
        :data-thread-msg-id="m.id"
        class="cm-thread-msg"
        :class="{ deleted: !!m.deletedAt, 'calls-me': isCallsMe(m) }"
      >
        <div class="cm-thread-meta">
          <span class="cm-thread-ava" :class="{ persona: m.senderKind === 'persona' }">
            <img
              v-if="safeAvatarUrl(m.senderAvatar) && !brokenAvatars[safeAvatarUrl(m.senderAvatar)]"
              :src="safeAvatarUrl(m.senderAvatar)"
              alt=""
              class="cm-ava-img"
              @error="brokenAvatars[safeAvatarUrl(m.senderAvatar)] = true"
            />
            <template v-else>{{ m.senderKind === 'persona' ? '◆' : initial(m.sender) }}</template>
          </span>
          <span class="cm-thread-who" :class="{ persona: m.senderKind === 'persona' }">{{ m.sender }}</span>
          <span v-if="m.senderKind === 'persona'" class="cm-badge">agent</span>
          <span class="cm-thread-time">{{ timeOf(m.ts) }}</span>
          <span v-if="isCallsMe(m)" class="cm-calls-me-badge" title="Calls you"><span aria-hidden="true">@</span><span class="sr-only">calls you</span></span>
          <span v-if="m.num" class="cm-msg-num">#{{ m.num }}</span>
          <span v-if="m.editedAt && !m.deletedAt" class="cm-edited-tag">(edited)</span>
          <span v-if="m.spoken && !m.deletedAt" class="cm-spoken-tag" title="Transcribed from voice">spoken</span>
          <span v-if="canEditReply(m) || canDeleteReply(m)" class="cm-thread-acts">
            <button v-if="canEditReply(m)" type="button" class="cm-thread-act" aria-label="Edit reply" @click="startEditReply(m)">Edit</button>
            <button v-if="canDeleteReply(m)" type="button" class="cm-thread-act danger" aria-label="Delete reply" @click="deleteReply(m)">Delete</button>
          </span>
        </div>
        <div v-if="m.deletedAt" class="cm-thread-removed">Message deleted</div>
        <div v-else-if="editingId === m.id" class="cm-thread-edit">
          <div v-if="editConflict" class="cm-edit-conflict" role="alert">
            <div class="cm-edit-conflict-title">Changed on another device. Both versions are shown below:</div>
            <div class="cm-edit-conflict-label">Newest saved:</div>
            <div class="cm-edit-conflict-latest">{{ editConflict.latestBody }}</div>
            <div class="cm-edit-conflict-label">Your text:</div>
          </div>
          <textarea
            :value="editDraft"
            class="cm-thread-edit-input"
            rows="2"
            aria-label="Edit reply"
            :readonly="editSaving"
            @input="editDraft = ($event.target as HTMLTextAreaElement).value"
            @keydown="onEditKeydown($event, m)"
          />
          <div v-if="editError" class="cm-thread-edit-err" role="alert">{{ editError }}</div>
          <div v-if="editConflict" class="cm-thread-edit-acts cm-edit-conflict-acts">
            <button type="button" class="cm-thread-act cm-edit-keep-newer" :disabled="editSaving" @click="cancelEditReply">Keep newer text</button>
            <button type="button" class="cm-send cm-thread-edit-save cm-edit-use-mine" :disabled="editSaving || !editDraft.trim()" @click="saveEditReplyAnyway(m)">
              {{ showEditChecking ? 'Checking…' : editSaving ? 'Saving…' : 'Save mine anyway' }}
            </button>
          </div>
          <div v-else class="cm-thread-edit-acts">
            <button type="button" class="cm-thread-act" :disabled="editSaving" @click="cancelEditReply">Cancel</button>
            <button type="button" class="cm-send cm-thread-edit-save" :disabled="editSaving || !editDraft.trim()" @click="saveEditReply(m)">
              {{ showEditChecking ? 'Checking…' : editSaving ? 'Saving…' : 'Save' }}
            </button>
          </div>
        </div>
        <template v-else>
          <button
            v-if="m.aboutCard"
            type="button"
            class="cm-about-card-tag"
            @click.stop="actions.openCardById(m.aboutCard.id)"
          >About: {{ m.aboutCard.title }}</button>
          <div v-if="m.body" class="cm-thread-text" v-html="renderThreadBody(m)" />
          <AttachmentList
            v-if="m.attachments?.length"
            :attachments="m.attachments"
            :can-remove="false"
            :giphy-key="state.giphy.enabled ? (state.giphy.apiKey || '') : ''"
            :giphy-rating="state.giphy.rating"
            :interactive-open="true"
            @open-picture="(att) => actions.openPicture(active!.roomId, m.id, m.sender, att)"
          />
          <div v-if="state.unsentIds[m.id]" class="cm-unsent-bar" role="status">
            <span class="cm-unsent-label">Not sent</span>
            <button type="button" class="cm-unsent-btn" @click.stop="actions.putBackUnsent(m.id)">Put it back</button>
          </div>
        </template>
      </div>
    </div>

    <VoiceBanner v-if="state.voiceEnabled && active" :channel-id="active.roomId" :thread-root-id="active.rootId" />

    <form class="cm-thread-form" @submit.prevent="submitReply">
      <textarea
        ref="inputRef"
        :value="draft"
        class="cm-thread-input"
        rows="2"
        maxlength="4000"
        placeholder="Reply in thread…"
        :readonly="checkingReply"
        @input="onThreadDraftInput"
        @compositionstart="onThreadCompositionStart"
        @compositionend="onThreadCompositionEnd"
        @keydown="onKeydown"
      />
      <div v-if="replyError" class="cm-thread-edit-err" role="alert">{{ replyError }}</div>
      <div class="cm-thread-form-acts">
        <button
          v-if="state.voiceEnabled"
          type="button"
          class="cm-voice-btn cm-voice-btn-sm"
          :class="{ listening: threadVoiceListening }"
          :disabled="isInCall()"
          :aria-pressed="threadVoiceListening"
          :aria-label="isInCall() ? 'Talk is off while in a call' : 'Hold to talk in thread'"
          :title="isInCall() ? 'Talk is off while you are in a call' : 'Hold to talk in thread'"
          @pointerdown="onThreadVoiceDown"
          @pointerup="onThreadVoiceUp"
          @pointercancel="onThreadVoiceCancel"
          @lostpointercapture="onThreadVoiceUp"
          @keydown="onThreadVoiceKeydown"
          @keyup="onThreadVoiceKeyup"
          @blur="onThreadVoiceBtnBlur"
          @contextmenu.prevent
        >{{ isInCall() ? 'Talk off (in call)' : (threadVoiceListening ? 'Listening' : 'Talk') }}</button>
        <button type="submit" class="cm-send cm-thread-submit" :disabled="!draft.trim() || checkingReply">{{ showCheckingReply ? 'Checking…' : 'Reply' }}</button>
      </div>
    </form>
  </aside>
</template>

<style scoped>
.cm-thread-panel {
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  background: var(--ship-panel, #0d1626);
  border: 1px solid rgba(212, 168, 83, 0.45);
  border-radius: 14px;
  overflow: hidden;
}
@media (max-width: 1023px) {
  .cm-thread-panel {
    position: fixed;
    inset: 0;
    width: auto;
    border-radius: 0;
    border: none;
    z-index: 60;
    box-shadow: 0 18px 48px rgba(0, 0, 0, 0.55);
  }
}
.cm-thread-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 12px 14px;
  border-bottom: 1px solid rgba(212, 168, 83, 0.25);
  background: rgba(15, 25, 44, 0.92);
}
.cm-thread-title-wrap {
  min-width: 0;
}
.cm-thread-title {
  font-size: 14px;
  font-weight: 700;
  color: var(--ship-ink, #e8edf5);
}
.cm-thread-sub {
  font-size: 12px;
  color: var(--ship-muted, #94a3b8);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.cm-thread-close {
  min-width: 36px;
  min-height: 36px;
  padding: 4px 10px;
  border-radius: 8px;
  border: 1px solid rgba(212, 168, 83, 0.35);
  background: transparent;
  color: var(--ship-ink, #e8edf5);
  cursor: pointer;
  font-size: 14px;
}
.cm-thread-body {
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.cm-thread-notice {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 12px;
  background: rgba(212, 168, 83, 0.14);
  border-bottom: 1px solid rgba(212, 168, 83, 0.35);
  color: var(--ship-ink, #e8edf5);
  font-size: 13px;
}
.cm-thread-msg.cm-flash,
.cm-thread-root.cm-flash {
  box-shadow: 0 0 0 2px var(--ship-gold, #d4a853);
  background: rgba(212, 168, 83, 0.14);
  border-radius: 10px;
}
.cm-unsent-bar {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  margin-top: 6px;
  font-size: 12px;
}
.cm-unsent-label {
  color: #f4a460;
  font-weight: 600;
}
.cm-unsent-btn {
  padding: 8px 16px;
  min-height: 44px;
  border-radius: 999px;
  border: 1px solid rgba(212, 168, 83, 0.55);
  background: rgba(212, 168, 83, 0.14);
  color: var(--ship-gold-light, #f3d286);
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
}
.cm-unsent-btn:hover {
  background: rgba(212, 168, 83, 0.24);
}
.cm-thread-root {
  padding: 10px 12px;
  border-radius: 10px;
  background: rgba(255, 255, 255, 0.04);
  border: 1px solid rgba(212, 168, 83, 0.22);
}
.cm-thread-sep {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 11px;
  font-weight: 600;
  text-transform: uppercase;
  letter-spacing: 0.06em;
  color: var(--ship-muted, #94a3b8);
}
.cm-thread-sep::after {
  content: '';
  flex: 1;
  height: 1px;
  background: rgba(212, 168, 83, 0.2);
}
.cm-thread-empty {
  font-size: 13px;
  color: var(--ship-muted, #94a3b8);
  margin: 6px 0;
}
.cm-thread-msg {
  padding: 8px 10px;
  border-radius: 10px;
  background: rgba(255, 255, 255, 0.025);
}
.cm-thread-msg.calls-me,
.cm-thread-root.calls-me {
  border: 1px solid rgba(240, 201, 107, 0.55);
  border-left: 3.5px solid var(--ship-gold-bright, #f0c96b);
  background: linear-gradient(135deg, rgba(229, 185, 92, 0.16), rgba(212, 168, 83, 0.08)), rgba(15, 25, 44, 0.72);
}
.cm-thread-meta {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-bottom: 4px;
  font-size: 12px;
}
.cm-thread-ava {
  width: 22px;
  height: 22px;
  border-radius: 50%;
  overflow: hidden;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: 11px;
  font-weight: 700;
  background: rgba(212, 168, 83, 0.2);
  color: #f0c96b;
  flex: 0 0 auto;
}
.cm-thread-ava.persona {
  background: rgba(56, 178, 172, 0.22);
  color: #63e6be;
}
.cm-thread-who {
  font-weight: 700;
  color: var(--ship-ink, #e8edf5);
}
.cm-thread-who.persona {
  color: #63e6be;
}
.cm-thread-time {
  color: var(--ship-muted, #94a3b8);
  font-size: 11px;
}
.cm-thread-text {
  font-size: 14px;
  line-height: 1.45;
  color: var(--ship-ink, #e8edf5);
  white-space: pre-wrap;
  word-break: break-word;
}
.cm-thread-removed {
  font-size: 13px;
  font-style: italic;
  color: var(--ship-muted, #94a3b8);
}
.cm-thread-acts {
  margin-left: auto;
  display: inline-flex;
  gap: 6px;
}
.cm-thread-act {
  padding: 2px 8px;
  min-height: 28px;
  border-radius: 6px;
  border: 1px solid rgba(212, 168, 83, 0.28);
  background: transparent;
  color: var(--ship-muted, #cbd5e1);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
}
.cm-thread-act:hover { border-color: rgba(212, 168, 83, 0.65); color: #f0c96b; }
.cm-thread-act.danger { color: #ff8b8b; border-color: rgba(255, 139, 139, 0.35); }
.cm-thread-edit { display: flex; flex-direction: column; gap: 6px; margin-top: 4px; }
.cm-thread-edit-input {
  width: 100%;
  box-sizing: border-box;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid rgba(212, 168, 83, 0.45);
  background: rgba(7, 13, 24, 0.85);
  color: var(--ship-ink, #e8edf5);
  font-size: 16px;
  font-family: inherit;
}
.cm-thread-edit-err { color: #ff8b8b; font-size: 12px; }
.cm-thread-edit-acts { display: flex; justify-content: flex-end; gap: 8px; }
.cm-thread-edit-save { min-height: 36px; padding: 0 14px; }
.cm-thread-form {
  padding: 10px 12px;
  border-top: 1px solid rgba(212, 168, 83, 0.22);
  background: rgba(15, 25, 44, 0.92);
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.cm-thread-input {
  width: 100%;
  box-sizing: border-box;
  resize: vertical;
  min-height: 44px;
  max-height: 160px;
  padding: 10px 12px;
  border-radius: 10px;
  border: 1px solid rgba(212, 168, 83, 0.35);
  background: rgba(7, 13, 24, 0.85);
  color: var(--ship-ink, #e8edf5);
  font-size: 16px;
  line-height: 1.4;
  font-family: inherit;
}
.cm-thread-form-acts {
  display: flex;
  justify-content: flex-end;
}
.cm-thread-submit {
  min-height: 40px;
  padding: 0 16px;
}
@media (max-width: 1023px) {
  .cm-thread-close,
  .cm-thread-submit,
  .cm-thread-act,
  .cm-thread-edit-save {
    min-width: 44px;
    min-height: 44px;
  }
}
</style>
