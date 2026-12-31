<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { CallMediaTrack } from '../../lib/callSession'
import { callState } from '../../lib/callSession'

const props = withDefaults(defineProps<{
  expanded?: boolean
}>(), {
  expanded: false,
})

const emit = defineEmits<{
  (e: 'toggle-expand'): void
}>()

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
  <div v-if="screen && screen.track" class="cm-call-screen" :class="{ 'is-expanded': props.expanded }" data-testid="call-screen">
    <div class="cm-call-screen-head">
      <span class="cm-call-screen-who">
        {{ screen.isLocal ? 'Shared view' : `${screen.displayName} is showing` }}
      </span>
      <button
        type="button"
        class="cm-btn xs alt cm-call-expand-btn"
        :aria-pressed="props.expanded"
        data-testid="call-screen-expand"
        @click="emit('toggle-expand')"
      >{{ props.expanded ? 'Back' : 'Full size' }}</button>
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
