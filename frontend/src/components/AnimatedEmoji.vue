<script setup lang="ts">
import { computed, inject, onMounted, onUnmounted, ref, watch, type Ref } from 'vue'
import {
  animatedEmojiUrl,
  ensureMotionListener,
  getAnimatedEmoji,
  useStillEmoji,
} from '../lib/animatedEmoji'

const props = withDefaults(defineProps<{
  emoji: string
  size?: number
  alt?: string
  forceStill?: boolean
  lazyAnimate?: boolean
}>(), {
  size: 36,
  alt: '',
  forceStill: false,
  lazyAnimate: false,
})

const rootRef = ref<HTMLImageElement | null>(null)
const failed = ref(false)
const inView = ref(!props.lazyAnimate)
const scrollRoot = inject<Ref<HTMLElement | null> | null>('emojiScrollRoot', null)

let observer: IntersectionObserver | null = null

function stopObserver() {
  if (observer) {
    observer.disconnect()
    observer = null
  }
}

function startObserver() {
  stopObserver()
  if (!props.lazyAnimate) {
    inView.value = true
    return
  }
  if (inView.value) return
  if (typeof IntersectionObserver === 'undefined' || !rootRef.value) return
  observer = new IntersectionObserver(
    (entries) => {
      for (const e of entries) {
        if (e.isIntersecting) {
          inView.value = true
          stopObserver()
          return
        }
      }
    },
    {
      root: scrollRoot?.value ?? null,
      rootMargin: '0px',
      threshold: 0.1,
    },
  )
  observer.observe(rootRef.value)
}

const entry = computed(() => getAnimatedEmoji(props.emoji))
// Render the tiny still picture first when lazyAnimate is enabled; only request
// the animated WebP once the element actually enters the visible scroll region.
const still = computed(() => props.forceStill || useStillEmoji.value || (props.lazyAnimate && !inView.value))
const src = computed(() => (entry.value ? animatedEmojiUrl(entry.value, still.value) : ''))
const label = computed(() => props.alt || entry.value?.name || props.emoji)

watch(() => props.emoji, () => { failed.value = false })
watch(() => props.lazyAnimate, (lazy) => {
  if (!lazy) {
    inView.value = true
    stopObserver()
  } else {
    startObserver()
  }
})
watch(() => scrollRoot?.value, () => {
  if (props.lazyAnimate && !inView.value) startObserver()
})

onMounted(() => {
  ensureMotionListener()
  startObserver()
})
onUnmounted(() => stopObserver())
</script>

<template>
  <img
    v-if="entry && !failed"
    ref="rootRef"
    :src="src"
    :alt="label"
    :width="size"
    :height="size"
    class="cm-anim-emoji"
    loading="lazy"
    decoding="async"
    draggable="false"
    referrerpolicy="no-referrer"
    @error="failed = true"
  />
  <span v-else class="cm-anim-emoji-fallback" :style="{ fontSize: Math.round(size * 0.72) + 'px' }">{{ emoji }}</span>
</template>

<style scoped>
.cm-anim-emoji {
  display: inline-block;
  object-fit: contain;
  vertical-align: middle;
}
.cm-anim-emoji-fallback {
  display: inline-block;
  line-height: 1;
  vertical-align: middle;
}
</style>
