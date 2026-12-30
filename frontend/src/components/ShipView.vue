<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api } from '../api'
import { actions, state } from '../store'
import {
  hasOwnSeatInPicture,
  sanitizeShipPictureForFrame,
  shipSupport,
  validateShipMessageFromFrame,
} from '../lib/ship'

const LOAD_TIMEOUT_MS = 20_000
const JOIN_TIMEOUT_MS = 10_000
const REJOIN_MIN_INTERVAL_MS = 2_000
const JOIN_FAILED_TEXT = 'Could not come aboard right now.'

const frameEl = ref<HTMLIFrameElement | null>(null)
const frameMounted = ref(false)
const frameReady = ref(false)
const aboard = ref(false)
const loadCount = ref(0)
const loading = ref(true)
const bridgeCut = ref(false)
const errorText = ref('')
const joinErrorText = ref('')
const browserOnline = ref(typeof navigator === 'undefined' ? true : navigator.onLine !== false)
const lineUp = computed(() => state.connected && browserOnline.value)

const winId = `w-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`
let loadTimer: ReturnType<typeof setTimeout> | undefined
let joinTimer: ReturnType<typeof setTimeout> | undefined
let joinedSent = false
let lastRejoinAt = 0
let pushedHistory = false
let closingViaPopstate = false

const shipSrc = computed(() =>
  state.currentServerId ? api.shipUrl(state.currentServerId) : '',
)

function clearLoadTimer() {
  if (loadTimer !== undefined) {
    clearTimeout(loadTimer)
    loadTimer = undefined
  }
}

function clearJoinTimer() {
  if (joinTimer !== undefined) {
    clearTimeout(joinTimer)
    joinTimer = undefined
  }
}

function armJoinTimer() {
  clearJoinTimer()
  if (bridgeCut.value || aboard.value) return
  joinTimer = setTimeout(() => {
    joinTimer = undefined
    if (!aboard.value && !bridgeCut.value && !errorText.value) {
      loading.value = false
      joinErrorText.value = JOIN_FAILED_TEXT
    }
  }, JOIN_TIMEOUT_MS)
}

function cutBridgeWithReason(reason: string) {
  if (!bridgeCut.value) {
    bridgeCut.value = true
    if (joinedSent) actions.sendShipLeave(winId)
  }
  clearLoadTimer()
  clearJoinTimer()
  loading.value = false
  aboard.value = false
  frameMounted.value = false
  frameReady.value = false
  joinErrorText.value = ''
  errorText.value = reason
}

function ensureJoined() {
  if (bridgeCut.value || !state.connected || !state.shipHasSeat) return
  if (!joinedSent) {
    joinedSent = true
    if (!aboard.value) armJoinTimer()
    actions.sendShipJoin(winId)
  }
}

function retryJoin() {
  if (bridgeCut.value || !state.shipHasSeat) return
  joinErrorText.value = ''
  loading.value = true
  joinedSent = true
  armJoinTimer()
  actions.sendShipJoin(winId)
}

function postPictureToFrame() {
  if (bridgeCut.value || loadCount.value > 1 || !frameMounted.value || !frameReady.value) return
  const target = frameEl.value?.contentWindow
  const pic = state.shipState
  if (!target || !hasOwnSeatInPicture(pic)) return
  clearJoinTimer()
  aboard.value = true
  loading.value = false
  joinErrorText.value = ''
  try {
    target.postMessage({ ship: 1, state: sanitizeShipPictureForFrame(pic!) }, '*')
  } catch { /* ignore postMessage error */ }
}

function postLineToFrame(online: boolean) {
  if (bridgeCut.value || loadCount.value > 1 || !frameMounted.value || !frameReady.value) return
  const target = frameEl.value?.contentWindow
  if (!target) return
  try {
    target.postMessage({ ship: 1, line: online }, '*')
  } catch { /* ignore */ }
}

function onFrameLoad() {
  if (bridgeCut.value) return
  loadCount.value += 1
  if (loadCount.value > 1) {
    // A frame that navigates keeps its contentWindow; a second load event
    // cuts the line and removes the frame immediately.
    cutBridgeWithReason('The ship closed because the page tried to navigate away.')
    return
  }
  if (frameReady.value) {
    ensureJoined()
    postPictureToFrame()
  }
}

function onWindowMessage(ev: MessageEvent) {
  if (bridgeCut.value || loadCount.value > 1 || !frameEl.value) return
  if (ev.source !== frameEl.value.contentWindow) return
  const msg = validateShipMessageFromFrame(ev.data, state.shipPlaces)
  if (!msg) return
  if (msg.word === 'ready') {
    frameReady.value = true
    clearLoadTimer()
    ensureJoined()
    if (!lineUp.value) {
      postLineToFrame(false)
    }
    postPictureToFrame()
  } else if (msg.word === 'me') {
    const front = typeof msg.front === 'boolean'
      ? msg.front
      : (typeof document === 'undefined' ? true : document.visibilityState === 'visible')
    actions.sendShipMe(winId, msg.at, msg.e, msg.y, msg.p, front)
  } else if (msg.word === 'table') {
    actions.sendShipTable(msg.what)
  } else if (msg.word === 'escape') {
    closeBackToChat()
  }
}

function onKeydown(ev: KeyboardEvent) {
  if (ev.key === 'Escape') {
    ev.preventDefault()
    closeBackToChat()
  }
}

function onPopstate() {
  if (!state.shipOpen) return
  closingViaPopstate = true
  pushedHistory = false
  actions.closeShip(joinedSent ? winId : undefined)
}

function closeBackToChat() {
  if (pushedHistory && !closingViaPopstate && typeof window !== 'undefined') {
    pushedHistory = false
    try { window.history.back() } catch { /* ignore */ }
  }
  actions.closeShip(joinedSent ? winId : undefined)
}

watch(() => state.shipState, () => {
  postPictureToFrame()
})

watch(() => state.shipKickedReason, (reason) => {
  if (reason) {
    cutBridgeWithReason(reason)
  }
})

watch(() => state.shipErrorSeq, () => {
  if (!state.shipOpen || bridgeCut.value || aboard.value || errorText.value) {
    return
  }
  clearJoinTimer()
  loading.value = false
  joinErrorText.value = JOIN_FAILED_TEXT
})

watch(() => state.shipRejoinSeq, () => {
  if (!state.shipOpen || bridgeCut.value || state.shipKickedReason || !state.shipHasSeat || !lineUp.value) {
    return
  }
  const now = Date.now()
  if (lastRejoinAt > 0 && now - lastRejoinAt < REJOIN_MIN_INTERVAL_MS) {
    return
  }
  lastRejoinAt = now
  joinedSent = true
  actions.sendShipJoin(winId)
})

function onBrowserOffline() {
  browserOnline.value = false
}

function onBrowserOnline() {
  browserOnline.value = true
}

watch(lineUp, (up) => {
  if (bridgeCut.value || loadCount.value > 1) return
  postLineToFrame(up)
})

watch(() => state.connected, (connected, prev) => {
  if (bridgeCut.value || loadCount.value > 1) return
  if (!connected && !aboard.value) {
    clearJoinTimer()
    return
  }
  if (connected && !prev && state.shipHasSeat) {
    joinedSent = true
    if (!aboard.value && !joinErrorText.value) armJoinTimer()
    actions.sendShipJoin(winId)
  }
})

onMounted(() => {
  if (typeof window !== 'undefined') {
    window.addEventListener('message', onWindowMessage)
    window.addEventListener('keydown', onKeydown)
    window.addEventListener('popstate', onPopstate)
    window.addEventListener('offline', onBrowserOffline)
    window.addEventListener('online', onBrowserOnline)
    try {
      window.history.pushState({ cmShip: true }, '')
      pushedHistory = true
    } catch { /* ignore */ }
  }

  if (!state.shipHasSeat) {
    loading.value = false
    bridgeCut.value = true
    frameMounted.value = false
    errorText.value = 'You do not have a chair on the ship yet.'
    return
  }

  if (!shipSupport.hasWebGL()) {
    loading.value = false
    bridgeCut.value = true
    frameMounted.value = false
    errorText.value = 'This browser cannot open the 3D ship view.'
    return
  }

  frameMounted.value = true
  loadTimer = setTimeout(() => {
    if (!frameReady.value && !bridgeCut.value) {
      cutBridgeWithReason('The ship took too long to load.')
    }
  }, LOAD_TIMEOUT_MS)
})

onBeforeUnmount(() => {
  clearLoadTimer()
  clearJoinTimer()
  if (typeof window !== 'undefined') {
    window.removeEventListener('message', onWindowMessage)
    window.removeEventListener('keydown', onKeydown)
    window.removeEventListener('popstate', onPopstate)
    window.removeEventListener('offline', onBrowserOffline)
    window.removeEventListener('online', onBrowserOnline)
  }
  if (!bridgeCut.value && joinedSent) {
    actions.sendShipLeave(winId)
  }
})
</script>

<template>
  <div class="cm-ship-overlay" role="dialog" aria-modal="true" aria-label="The ship">
    <div class="cm-ship-bar">
      <button type="button" class="cm-ship-back" @click="closeBackToChat">
        ← Back to the chat
      </button>
      <span v-if="!lineUp && !errorText && !joinErrorText" class="cm-ship-status" role="status">
        Line down. Waiting to reconnect…
      </span>
    </div>

    <div v-if="loading && !errorText && !joinErrorText" class="cm-ship-loading" role="status" aria-live="polite">
      Coming aboard
    </div>

    <div v-if="errorText || joinErrorText" class="cm-ship-error" role="alert">
      <p>{{ errorText || joinErrorText }}</p>
      <div class="cm-ship-error-actions">
        <button
          v-if="joinErrorText && !errorText"
          type="button"
          class="cm-btn cm-ship-retry"
          @click="retryJoin"
        >
          Try again
        </button>
        <button type="button" class="cm-btn" @click="closeBackToChat">Back to the chat</button>
      </div>
    </div>

    <iframe
      v-if="frameMounted && shipSrc"
      ref="frameEl"
      class="cm-ship-frame"
      :class="{ ready: !loading && aboard }"
      :src="shipSrc"
      sandbox="allow-scripts"
      title="The ship"
      @load="onFrameLoad"
    />
  </div>
</template>
