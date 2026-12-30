<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { CallMediaTrack } from '../../lib/callSession'
import { callState, stopShare } from '../../lib/callSession'

const screen = computed(() => callState.activeScreen)
const videoRef = ref<HTMLVideoElement | null>(null)
let attached: CallMediaTrack | null = null

function syncTrack() {
  const el = videoRef.value
  const next = screen.value?.track ?? null
  if (attached && attached !== next && el) {
    try { attached.detach(el) } catch { /* ignore */ }
    attached = null
  }
  if (el && next && attached !== next) {
    try {
      next.attach(el)
      attached = next
    } catch { /* ignore */ }
  }
  if (el && !next) {
    el.srcObject = null
  }
}

watch([() => screen.value?.track, videoRef], () => syncTrack(), { immediate: true, flush: 'post' })
onMounted(() => syncTrack())
onBeforeUnmount(() => {
  if (attached && videoRef.value) {
    try { attached.detach(videoRef.value) } catch { /* ignore */ }
  }
  attached = null
})
</script>

<template>
  <div v-if="screen && screen.track" class="cm-call-screen" data-testid="call-screen">
    <div class="cm-call-screen-head">
      <span class="cm-call-screen-who">
        {{ screen.isLocal ? "You're showing this." : `${screen.displayName} is showing` }}
      </span>
      <button
        v-if="screen.isLocal"
        type="button"
        class="cm-btn xs danger"
        data-testid="call-screen-stop"
        @click="stopShare"
      >Stop</button>
    </div>
    <div class="cm-call-screen-viewport">
      <video
        ref="videoRef"
        class="cm-call-screen-video"
        autoplay
        playsinline
        muted
      />
    </div>
  </div>
</template>
