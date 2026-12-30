<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api } from '../api'
import { actions, state } from '../store'
import { sanitizeShipPictureForFrame, shipSupport, validateShipMessageFromFrame } from '../lib/ship'

const LOAD_TIMEOUT_MS = 20_000

const frameEl = ref<HTMLIFrameElement | null>(null)
const frameMounted = ref(false)
const loadCount = ref(0)
const loading = ref(true)
const bridgeCut = ref(false)
const errorText = ref('')

const winId = `w-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`
let loadTimer: ReturnType<typeof setTimeout> | undefined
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

function cutBridgeWithReason(reason: string) {
  if (!bridgeCut.value) {
    bridgeCut.value = true
    actions.sendShipLeave(winId)
  }
  clearLoadTimer()
  loading.value = false
  frameMounted.value = false
  errorText.value = reason
}

function postPictureToFrame() {
  if (bridgeCut.value || loadCount.value !== 1 || !frameMounted.value) return
  const target = frameEl.value?.contentWindow
  const pic = state.shipState
  if (!target || !pic) return
  try {
    target.postMessage(sanitizeShipPictureForFrame(pic), '*')
  } catch { /* ignore postMessage error */ }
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
  clearLoadTimer()
  loading.value = false
  if (state.connected) {
    actions.sendShipJoin(winId)
  }
  postPictureToFrame()
}

function onWindowMessage(ev: MessageEvent) {
  if (bridgeCut.value || loadCount.value !== 1 || !frameEl.value) return
  if (ev.source !== frameEl.value.contentWindow) return
  const msg = validateShipMessageFromFrame(ev.data)
  if (!msg) return
  if (msg.type === 'me') {
    const front = typeof document === 'undefined' ? true : document.visibilityState === 'visible'
    actions.sendShipMe(msg.win || winId, msg.at, msg.e, msg.y, msg.p, front)
  } else if (msg.type === 'table') {
    actions.sendShipTable(msg.what)
  } else if (msg.type === 'bye') {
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
  actions.closeShip(winId)
}

function closeBackToChat() {
  if (pushedHistory && !closingViaPopstate && typeof window !== 'undefined') {
    pushedHistory = false
    try { window.history.back() } catch { /* ignore */ }
  }
  actions.closeShip(winId)
}

watch(() => state.shipState, () => {
  postPictureToFrame()
})

watch(() => state.shipKickedReason, (reason) => {
  if (reason) {
    cutBridgeWithReason(reason)
  }
})

watch(() => state.connected, (connected, prev) => {
  if (connected && !prev && !bridgeCut.value && loadCount.value === 1) {
    actions.sendShipJoin(winId)
  }
})

onMounted(() => {
  if (typeof window !== 'undefined') {
    window.addEventListener('message', onWindowMessage)
    window.addEventListener('keydown', onKeydown)
    window.addEventListener('popstate', onPopstate)
    try {
      window.history.pushState({ cmShip: true }, '')
      pushedHistory = true
    } catch { /* ignore */ }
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
    if (loadCount.value === 0 && !bridgeCut.value) {
      cutBridgeWithReason('The ship took too long to load.')
    }
  }, LOAD_TIMEOUT_MS)
})

onBeforeUnmount(() => {
  clearLoadTimer()
  if (typeof window !== 'undefined') {
    window.removeEventListener('message', onWindowMessage)
    window.removeEventListener('keydown', onKeydown)
    window.removeEventListener('popstate', onPopstate)
  }
  if (!bridgeCut.value) {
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
      <span v-if="!state.connected && !errorText" class="cm-ship-status" role="status">
        Line down. Waiting to reconnect…
      </span>
    </div>

    <div v-if="loading && !errorText" class="cm-ship-loading" role="status" aria-live="polite">
      Coming aboard
    </div>

    <div v-if="errorText" class="cm-ship-error" role="alert">
      <p>{{ errorText }}</p>
      <button type="button" class="cm-btn" @click="closeBackToChat">Back to the chat</button>
    </div>

    <iframe
      v-if="frameMounted && shipSrc"
      ref="frameEl"
      class="cm-ship-frame"
      :class="{ ready: !loading }"
      :src="shipSrc"
      sandbox="allow-scripts"
      allow=""
      title="The ship"
      @load="onFrameLoad"
    />
  </div>
</template>
