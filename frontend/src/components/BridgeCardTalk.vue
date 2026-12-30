<script setup lang="ts">
// Hold-to-talk strip beside an open card on the Bridge.
// Sends a chat message to the card's own room (or the Bridge's fallback room
// for repo-list items without a chat room) with spoken=true and structured
// aboutCardId. Never answers a card or touches QuestionCard inputs.
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import type { Room } from '../api'
import type { BridgeItem } from '../lib/bridge'
import { actions, OFFLINE_SEND_NOTICE, state } from '../store'
import VoiceBanner from './VoiceBanner.vue'
import {
  beginVoiceHold,
  cancelVoiceHold,
  clearSuggestions,
  endVoiceHold,
  registerVoiceComposer,
  stopCountdown,
  voiceState,
} from '../lib/voiceSession'

const props = defineProps<{
  item: BridgeItem
  generalRoom: Room | null
}>()

const taRef = ref<HTMLTextAreaElement | null>(null)
const talkBtnRef = ref<HTMLButtonElement | null>(null)
const isComposing = ref(false)
const sendErr = ref('')
const lastSent = ref<{
  cardKey: string
  raw: string
  spoken: boolean
  roomId: string
  roomName: string
  body: string
  sentAtMs: number
  minNum: number
  agentId: string
  agentName: string
  restoredOnFailure?: boolean
} | null>(null)

const TOUCH_HOLD_DELAY_MS = 250
const TOUCH_SLOP_PX = 10

let voicePointerId: number | null = null
let voiceKeyHeld = false
let touchHoldActive = false
let touchHoldPointerId: number | null = null
let pendingTouch: {
  pointerId: number
  startX: number
  startY: number
  trusted: boolean
  timer: ReturnType<typeof setTimeout>
} | null = null
let touchListenersAttached = false
let unregisterVoice: (() => void) | null = null

const cardKey = computed(() => props.item.id || '')

// Resolve the room the message belongs in:
// - Chat card: strictly the card's own room (never falls back to #general).
// - Task: the task's own room.
// - Repo-list item without a chat room: the Bridge strip's room (#general).
const targetRoom = computed<Room | null>(() => {
  const ownRoomId = props.item.card?.roomId || props.item.openItem?.roomId || ''
  if (ownRoomId) {
    return state.rooms.find((r) => r.id === ownRoomId) ?? null
  }
  return props.generalRoom
})

const disabledReason = computed(() => {
  const r = targetRoom.value
  if (!r) return ''
  if (r.workingPaused) return `Agents are stopped in #${r.name}.`
  if (r.peopleOnly) return `#${r.name} is people only.`
  if (r.canWrite === false || r.writeMode === 'read' || r.writeMode === 'react') {
    return `#${r.name} is read only.`
  }
  return ''
})

const canTalk = computed(() => Boolean(state.voiceEnabled && targetRoom.value && !disabledReason.value))

// Resolve the agent that asked the question (or the house agent named on the card).
const targetAgent = computed<{ id: string; name: string; handle: string }>(() => {
  const pid = props.item.card?.ownerPersonaId || ''
  if (pid) {
    const p = state.personas.find((x) => x.id === pid)
    if (p) return { id: p.id, name: p.displayName, handle: p.slug || p.displayName }
  }
  const ownerName = (props.item.card?.owner || props.item.owner || '').trim()
  const ownerSlug = (props.item.ownerSlug || '').trim()
  if (ownerSlug) {
    const p = state.personas.find(
      (x) => x.slug?.toLowerCase() === ownerSlug.toLowerCase() || x.displayName.toLowerCase() === ownerSlug.toLowerCase(),
    )
    if (p) return { id: p.id, name: p.displayName, handle: p.slug || p.displayName }
  }
  if (ownerName) {
    const p = state.personas.find(
      (x) => x.displayName.toLowerCase() === ownerName.toLowerCase() || x.slug?.toLowerCase() === ownerName.toLowerCase(),
    )
    if (p) return { id: p.id, name: p.displayName, handle: p.slug || p.displayName }
  }
  return { id: '', name: '', handle: '' }
})

const draftText = computed({
  get: () => (cardKey.value ? (state.cardTalkDrafts[cardKey.value] ?? '') : ''),
  set: (v: string) => {
    if (!cardKey.value) return
    if (v) {
      state.cardTalkDrafts[cardKey.value] = v
      recordCardTalkMeta()
      actions.persistCardTalkDraft(cardKey.value)
    } else {
      actions.clearCardTalkDraft(cardKey.value)
    }
  },
})

const voiceListeningHere = computed(() =>
  voiceState.phase === 'listening' &&
  voiceState.targetCardKey === cardKey.value &&
  voiceState.targetChannelId === (targetRoom.value?.id ?? ''),
)

const voiceBusyHere = computed(() =>
  (voiceState.phase === 'opening' || voiceState.phase === 'listening' || voiceState.phase === 'trailing' || voiceState.phase === 'transcribing') &&
  voiceState.targetCardKey === cardKey.value &&
  voiceState.targetChannelId === (targetRoom.value?.id ?? ''),
)

const talkButtonLabel = computed(() => {
  if (voiceListeningHere.value) return 'Listening… release to write'
  if (voiceState.phase === 'transcribing' && voiceState.targetCardKey === cardKey.value) return 'Writing down…'
  if (targetRoom.value) return `Talk about this in #${targetRoom.value.name}`
  return 'Talk about this'
})

function recordCardTalkMeta() {
  const key = cardKey.value
  const r = targetRoom.value
  if (!key || !r) return
  state.cardTalkMeta[key] = {
    title: props.item.title || 'Card',
    roomId: r.id,
    roomName: r.name,
    cardId: props.item.card?.id,
    agentName: targetAgent.value.name || undefined,
    agentHandle: targetAgent.value.handle || undefined,
  }
}

function insertSpokenIntoField(spokenText: string): boolean {
  const clean = spokenText.trim()
  if (!clean || !cardKey.value) return false
  if (isComposing.value) return false
  const prev = state.cardTalkDrafts[cardKey.value] ?? ''
  state.cardTalkDrafts[cardKey.value] = prev.trim() ? `${prev.trimEnd()} ${clean}` : clean
  state.cardTalkSpoken[cardKey.value] = true
  recordCardTalkMeta()
  actions.persistCardTalkDraft(cardKey.value)
  sendErr.value = ''
  return true
}

function clearDraft() {
  stopCountdown('clear')
  clearSuggestions()
  sendErr.value = ''
  if (cardKey.value) actions.clearCardTalkDraft(cardKey.value)
}

function sendCardTalk(): boolean {
  sendErr.value = ''
  const r = targetRoom.value
  const key = cardKey.value
  const raw = (state.cardTalkDrafts[key] ?? '').trim()
  if (!r || !key || !raw) return false
  if (disabledReason.value) {
    sendErr.value = disabledReason.value
    return false
  }
  if (!state.connected) {
    sendErr.value = OFFLINE_SEND_NOTICE
    return false
  }

  const isSpoken = Boolean(state.cardTalkSpoken[key])
  const aboutCardId = props.item.card?.id || undefined
  const aboutCardTitle = props.item.card?.title || props.item.title || ''

  // For repo-list items without a chat card, include visible About prefix + @agent.
  // For real chat cards, the server attaches structured aboutCard and auto-addresses the card's agent.
  let body = raw
  if (!aboutCardId) {
    const prefix = targetAgent.value.handle ? `@${targetAgent.value.handle} ` : ''
    body = `${prefix}About: ${props.item.title} - ${raw}`
  }

  const prevMsgs = state.messages[r.id] ?? []
  const maxNum = prevMsgs.reduce((acc, m) => Math.max(acc, m.num ?? 0), 0)
  const ok = actions.sendToRoom(r.id, body, {
    spoken: isSpoken,
    aboutCardId,
    aboutCardTitle,
    cardTalk: true,
  })
  if (!ok) {
    sendErr.value = state.sendError || 'Could not send right now. Your words are kept above.'
    return false
  }

  lastSent.value = {
    cardKey: key,
    raw,
    spoken: isSpoken,
    roomId: r.id,
    roomName: r.name,
    body,
    sentAtMs: Date.now(),
    minNum: maxNum,
    agentId: targetAgent.value.id,
    agentName: targetAgent.value.name,
  }
  stopCountdown('sent')
  clearSuggestions()
  actions.clearCardTalkDraft(key)
  return true
}

function findConfirmedMessage(s: NonNullable<typeof lastSent.value>) {
  const msgs = state.messages[s.roomId] ?? []
  return msgs.find(
    (m) =>
      !m.id.startsWith('local-') &&
      m.senderId === state.me?.id &&
      m.body === s.body &&
      ((m.num ?? 0) > s.minNum || Date.parse(m.ts) >= s.sentAtMs - 5000),
  )
}

// If a send is refused or slow, restore the spoken words into the field and
// show the honest error instead of stalling on "Sending…". Keep watching in
// case a slow send confirms later so unchanged restored words clear instead of
// being sent twice.
watch(
  () => {
    const s = lastSent.value
    if (!s || s.restoredOnFailure) return null
    if (findConfirmedMessage(s)) return null
    const msgs = state.messages[s.roomId] ?? []
    const failedLocal = msgs.find(
      (m) => m.id.startsWith('local-') && Boolean(state.unsentIds[m.id]) && m.body === s.body,
    )
    if (failedLocal) {
      return {
        localId: failedLocal.id,
        errMsg: state.sendError || 'Could not send right now. Your words are kept above.',
      }
    }
    return null
  },
  (failed) => {
    const s = lastSent.value
    if (!failed || !s || s.restoredOnFailure) return
    const cur = (state.cardTalkDrafts[s.cardKey] ?? '').trimEnd()
    state.cardTalkDrafts[s.cardKey] = cur ? `${cur}\n${s.raw}` : s.raw
    if (s.spoken) state.cardTalkSpoken[s.cardKey] = true
    recordCardTalkMeta()
    actions.persistCardTalkDraft(s.cardKey)
    actions.dismissUnsent(failed.localId)
    sendErr.value = failed.errMsg
    lastSent.value = { ...s, restoredOnFailure: true }
  },
)

// When late confirmation arrives for a slow send whose words were restored,
// clear the field ONLY if nobody edited those restored words.
watch(
  () => {
    const s = lastSent.value
    if (!s || !s.restoredOnFailure) return false
    return Boolean(findConfirmedMessage(s))
  },
  (lateConfirmed) => {
    const s = lastSent.value
    if (!lateConfirmed || !s || !s.restoredOnFailure) return
    sendErr.value = ''
    lastSent.value = { ...s, restoredOnFailure: false }
    if ((state.cardTalkDrafts[s.cardKey] ?? '') === s.raw) {
      actions.clearCardTalkDraft(s.cardKey)
    }
  },
)

// Honest delivery & read status derived strictly from server state (echoed messages + live presence roster).
const honestStatus = computed(() => {
  const s = lastSent.value
  const confirmed = s ? findConfirmedMessage(s) : undefined
  if (sendErr.value && !confirmed) return sendErr.value
  if (!s) return ''
  const msgs = state.messages[s.roomId] ?? []
  if (!confirmed) {
    return state.connected ? 'Sending…' : OFFLINE_SEND_NOTICE
  }
  const confirmedNum = confirmed.num ?? 0
  const confirmedTs = Date.parse(confirmed.ts) || s.sentAtMs
  const agentReply = msgs.find((m) => {
    if (m.deletedAt || m.senderKind !== 'persona') return false
    const isAfter = confirmedNum > 0 && (m.num ?? 0) > 0
      ? (m.num ?? 0) > confirmedNum
      : Date.parse(m.ts) > confirmedTs
    if (!isAfter) return false
    if (s.agentId && m.senderId === s.agentId) return true
    if (s.agentName && m.sender.toLowerCase() === s.agentName.toLowerCase()) return true
    return false
  })
  if (agentReply) {
    return `${agentReply.sender} replied in #${s.roomName}.`
  }
  if (s.agentName) {
    const roster = state.roster[s.roomId]
    if (Array.isArray(roster) && roster.length > 0 && s.agentId) {
      const online = roster.some((p) => p.id === s.agentId)
      if (!online) return `Sent. ${s.agentName} isn't in #${s.roomName} right now.`
    }
    return `Sent. ${s.agentName} hasn't read it yet.`
  }
  return `Sent to #${s.roomName}.`
})

function startHold(eventTrusted: boolean) {
  if (!canTalk.value || !targetRoom.value || !cardKey.value) return
  sendErr.value = ''
  recordCardTalkMeta()
  const existing = taRef.value ? taRef.value.value : draftText.value
  beginVoiceHold({
    channelId: targetRoom.value.id,
    cardKey: cardKey.value,
    existingDraftText: existing,
    eventTrusted,
  })
}

function detachTouchWindowListeners() {
  if (!touchListenersAttached || typeof window === 'undefined') return
  touchListenersAttached = false
  window.removeEventListener('pointermove', onWindowPointerMove)
  window.removeEventListener('pointerup', onWindowPointerUp)
  window.removeEventListener('pointercancel', onWindowPointerCancel)
  window.removeEventListener('touchmove', onActiveTouchMove)
  window.removeEventListener('touchend', onWindowTouchEnd)
  window.removeEventListener('touchcancel', onWindowTouchCancel)
}

function attachTouchWindowListeners() {
  if (touchListenersAttached || typeof window === 'undefined') return
  touchListenersAttached = true
  window.addEventListener('pointermove', onWindowPointerMove)
  window.addEventListener('pointerup', onWindowPointerUp)
  window.addEventListener('pointercancel', onWindowPointerCancel)
  window.addEventListener('touchmove', onActiveTouchMove, { passive: false })
  window.addEventListener('touchend', onWindowTouchEnd)
  window.addEventListener('touchcancel', onWindowTouchCancel)
}

function clearPendingTouch() {
  if (pendingTouch) {
    clearTimeout(pendingTouch.timer)
    pendingTouch = null
  }
  if (!touchHoldActive) {
    detachTouchWindowListeners()
  }
}

function checkTouchSlop(x: number, y: number) {
  if (!pendingTouch) return
  if (Math.hypot(x - pendingTouch.startX, y - pendingTouch.startY) > TOUCH_SLOP_PX) {
    clearPendingTouch()
  }
}

function onActiveTouchMove(e: TouchEvent) {
  if (touchHoldActive) {
    if (e.cancelable) e.preventDefault()
    return
  }
  if (pendingTouch && e.touches?.length) {
    checkTouchSlop(e.touches[0].clientX, e.touches[0].clientY)
  }
}

function onWindowPointerMove(e: PointerEvent) {
  if (pendingTouch && e.pointerId === pendingTouch.pointerId) {
    checkTouchSlop(e.clientX, e.clientY)
  }
}

function finishActiveTouchHold(eventTrusted: boolean) {
  if (!touchHoldActive) return
  touchHoldActive = false
  touchHoldPointerId = null
  detachTouchWindowListeners()
  endVoiceHold({ eventTrusted })
}

function onWindowPointerUp(e: PointerEvent) {
  if (pendingTouch && e.pointerId === pendingTouch.pointerId) {
    clearPendingTouch()
    return
  }
  if (touchHoldActive && (touchHoldPointerId === null || e.pointerId === touchHoldPointerId)) {
    finishActiveTouchHold(e.isTrusted)
  }
}

function onWindowPointerCancel(e: PointerEvent) {
  if (pendingTouch && e.pointerId === pendingTouch.pointerId) {
    clearPendingTouch()
    return
  }
  // Once touchHoldActive is true, let touchend/touchcancel govern the active
  // touch lifecycle so a browser pointercancel quirk never cuts off speech
  // while the finger is still down.
}

function onWindowTouchEnd(e: TouchEvent) {
  if (pendingTouch) {
    clearPendingTouch()
    return
  }
  if (touchHoldActive) {
    finishActiveTouchHold(e.isTrusted)
  }
}

function onWindowTouchCancel() {
  if (pendingTouch) {
    clearPendingTouch()
    return
  }
  if (touchHoldActive) {
    touchHoldActive = false
    touchHoldPointerId = null
    detachTouchWindowListeners()
    cancelVoiceHold(false)
  }
}

function onPointerDown(e: PointerEvent) {
  if (!canTalk.value || e.button > 0) return
  if (e.pointerType === 'touch') {
    // Let a vertical finger swipe starting on this button scroll the Bridge list
    // natively. Only activate hold-to-talk once the finger stays still for 250ms;
    // from then on touchmove is prevented so wobbling/sliding keeps recording.
    clearPendingTouch()
    const pointerId = e.pointerId
    const trusted = e.isTrusted
    const timer = setTimeout(() => {
      if (!pendingTouch || pendingTouch.pointerId !== pointerId) return
      pendingTouch = null
      touchHoldActive = true
      touchHoldPointerId = pointerId
      startHold(trusted)
    }, TOUCH_HOLD_DELAY_MS)
    pendingTouch = {
      pointerId,
      startX: e.clientX,
      startY: e.clientY,
      trusted,
      timer,
    }
    attachTouchWindowListeners()
    return
  }
  e.preventDefault()
  const btn = e.currentTarget as HTMLElement | null
  try { btn?.setPointerCapture?.(e.pointerId) } catch { /* ignore */ }
  voicePointerId = e.pointerId
  startHold(e.isTrusted)
}

function onPointerMove(e: PointerEvent) {
  if (e.pointerType === 'touch' && pendingTouch && e.pointerId === pendingTouch.pointerId) {
    checkTouchSlop(e.clientX, e.clientY)
  }
}

function onPointerUp(e: PointerEvent) {
  if (e.pointerType === 'touch') {
    onWindowPointerUp(e)
    return
  }
  if (voicePointerId !== null && e.pointerId !== voicePointerId) return
  const btn = e.currentTarget as HTMLElement | null
  try { if (voicePointerId !== null) btn?.releasePointerCapture?.(voicePointerId) } catch { /* ignore */ }
  voicePointerId = null
  endVoiceHold({ eventTrusted: e.isTrusted })
}

function onPointerCancel(e: PointerEvent) {
  if (e.pointerType === 'touch') {
    onWindowPointerCancel(e)
    return
  }
  if (voicePointerId !== null && e.pointerId !== voicePointerId) return
  voicePointerId = null
  cancelVoiceHold(false)
}

watch(
  talkBtnRef,
  (el, prev) => {
    if (prev) prev.removeEventListener('touchmove', onActiveTouchMove)
    if (el) el.addEventListener('touchmove', onActiveTouchMove, { passive: false })
  },
  { immediate: true, flush: 'post' },
)

function onKeydown(e: KeyboardEvent) {
  if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) {
    e.preventDefault()
    voiceKeyHeld = true
    startHold(e.isTrusted)
  }
}

function onKeyup(e: KeyboardEvent) {
  if ((e.key === ' ' || e.key === 'Enter') && voiceKeyHeld) {
    e.preventDefault()
    voiceKeyHeld = false
    endVoiceHold({ eventTrusted: e.isTrusted })
  }
}

function onBlur() {
  if (voiceKeyHeld) {
    voiceKeyHeld = false
    cancelVoiceHold(false)
  }
}

watch(
  [() => targetRoom.value?.id ?? '', cardKey],
  ([rid, ck]) => {
    unregisterVoice?.()
    unregisterVoice = null
    if (rid) actions.ensureRoomSubscribed(rid)
    if (rid && ck) {
      unregisterVoice = registerVoiceComposer(
        rid,
        {
          insertSpoken: (spoken) => insertSpokenIntoField(spoken),
          getVisibleState: () => ({
            value: taRef.value ? taRef.value.value : (state.cardTalkDrafts[ck] ?? ''),
            composing: isComposing.value,
          }),
          clearAfterSend: () => {
            void nextTick(() => {
              if (taRef.value) taRef.value.value = ''
            })
          },
          sendSpoken: () => sendCardTalk(),
        },
        undefined,
        ck,
      )
    }
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  if (talkBtnRef.value) {
    talkBtnRef.value.removeEventListener('touchmove', onActiveTouchMove)
  }
  clearPendingTouch()
  if (touchHoldActive) cancelVoiceHold(false)
  touchHoldActive = false
  touchHoldPointerId = null
  detachTouchWindowListeners()
  unregisterVoice?.()
  unregisterVoice = null
})
</script>

<template>
  <div v-if="targetRoom && (canTalk || disabledReason || draftText || honestStatus)" class="cm-bridge-card-talk">
    <p v-if="disabledReason" class="cm-hint cm-bridge-card-talk-disabled" role="status">{{ disabledReason }}</p>
    <button
      v-else-if="canTalk"
      ref="talkBtnRef"
      type="button"
      class="cm-btn sm alt cm-bridge-card-talk-btn"
      :class="{ listening: voiceListeningHere, busy: voiceBusyHere }"
      :aria-pressed="voiceListeningHere"
      @pointerdown="onPointerDown"
      @pointermove="onPointerMove"
      @pointerup="onPointerUp"
      @pointercancel="onPointerCancel"
      @contextmenu.prevent
      @keydown="onKeydown"
      @keyup="onKeyup"
      @blur="onBlur"
    >
      <span class="cm-bridge-card-talk-ico" aria-hidden="true">{{ voiceListeningHere ? '●' : '🎙' }}</span>
      <span>{{ talkButtonLabel }}</span>
    </button>

    <VoiceBanner v-if="state.voiceEnabled && targetRoom" :channel-id="targetRoom.id" :card-key="cardKey" />

    <div v-if="draftText" class="cm-bridge-card-talk-draft">
      <textarea
        ref="taRef"
        v-model="draftText"
        rows="2"
        class="cm-bridge-card-talk-input"
        :aria-label="`Message about ${item.title}`"
        @compositionstart="isComposing = true"
        @compositionend="isComposing = false"
        @keydown.enter.exact="(e) => { if (!isComposing) { e.preventDefault(); sendCardTalk() } }"
      />
      <div class="cm-bridge-card-talk-acts">
        <button
          type="button"
          class="cm-btn sm cm-bridge-card-talk-send"
          :disabled="!draftText.trim() || Boolean(disabledReason)"
          @click="sendCardTalk"
        >Send to #{{ targetRoom.name }}</button>
        <button type="button" class="cm-btn xs alt cm-bridge-card-talk-clear" @click="clearDraft">Clear</button>
      </div>
    </div>

    <p v-if="honestStatus" class="cm-bridge-card-talk-status" :class="{ error: Boolean(sendErr) }" role="status">
      {{ honestStatus }}
    </p>
  </div>
</template>
