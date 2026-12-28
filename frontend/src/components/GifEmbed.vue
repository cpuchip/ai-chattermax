<script setup lang="ts">
import { ref, computed, watch } from 'vue'
import {
  GIPHY_API_BASE,
  clearGiphyCacheEntry,
  lookupGiphyByIds,
  type ResolvedGif,
} from '../lib/giphy'

const props = withDefaults(defineProps<{
  externalId: string
  senderTitle?: string
  apiKey: string
  rating: string
  tapToLoad?: boolean
  resolved?: ResolvedGif | null
  deferLookup?: boolean
  apiBase?: string
  fetchImpl?: typeof fetch
}>(), {
  senderTitle: '',
  tapToLoad: false,
  resolved: null,
  deferLookup: false,
  apiBase: GIPHY_API_BASE,
})

const emit = defineEmits<{
  (e: 'load'): void
}>()

const userTapped = ref(false)
const localResolved = ref<ResolvedGif | null>(null)
const loading = ref(false)

const current = computed<ResolvedGif | null>(() => localResolved.value ?? props.resolved)
const hasKey = computed(() => props.apiKey.trim().length > 0)
const fallbackTitle = computed(() => props.senderTitle.trim() || 'GIF')
const gifAspectStyle = computed<Record<string, string> | undefined>(() => {
  const c = current.value
  if (c?.status === 'ok' && c.width && c.height && c.width > 0 && c.height > 0) {
    return { aspectRatio: `${c.width} / ${c.height}` }
  }
  return undefined
})

async function load(ignoreResolvedProp = false) {
  if (!hasKey.value || !props.externalId.trim() || loading.value) return
  if (props.resolved && !ignoreResolvedProp) return
  loading.value = true
  try {
    const map = await lookupGiphyByIds({
      ids: [props.externalId],
      apiKey: props.apiKey,
      maxRating: props.rating,
      apiBase: props.apiBase,
      fetchImpl: props.fetchImpl,
    })
    localResolved.value = map[props.externalId] ?? { status: 'blocked', externalId: props.externalId }
  } catch {
    localResolved.value = { status: 'blocked', externalId: props.externalId }
  } finally {
    loading.value = false
  }
}

function onTapLoad() {
  userTapped.value = true
  void load()
}

function onRetry() {
  clearGiphyCacheEntry(props.externalId, props.rating)
  localResolved.value = null
  userTapped.value = true
  void load(true)
}

watch(
  () => [props.externalId, props.apiKey, props.rating, props.tapToLoad, props.resolved, props.deferLookup] as const,
  () => {
    if (!hasKey.value || props.resolved || props.deferLookup) return
    if (!props.tapToLoad || userTapped.value) {
      void load()
    }
  },
  { immediate: true },
)
</script>

<template>
  <div class="cm-gif-embed">
    <div v-if="!hasKey" class="cm-gif-plain">
      <span>GIF: {{ fallbackTitle }}</span>
    </div>

    <div v-else-if="current?.status === 'blocked'" class="cm-gif-plain">
      <span>GIF not shown</span>
    </div>

    <div v-else-if="current?.status === 'rate_limited'" class="cm-gif-plain">
      <span>GIF limit reached. Try again later.</span>
      <button type="button" class="cm-gif-retry" @click="onRetry">Try again</button>
    </div>

    <div v-else-if="current?.status === 'unreachable'" class="cm-gif-plain">
      <span>Couldn't reach GIPHY.</span>
      <button type="button" class="cm-gif-retry" @click="onRetry">Try again</button>
    </div>

    <button
      v-else-if="tapToLoad && !userTapped"
      type="button"
      class="cm-gif-tap"
      @click="onTapLoad"
    >
      <span class="cm-gif-tap-label">Tap to load GIF</span>
      <span v-if="current?.status === 'ok' && current.title" class="cm-gif-tap-meta">{{ current.title }}</span>
      <span v-else-if="senderTitle" class="cm-gif-tap-meta">{{ senderTitle }}</span>
    </button>

    <figure v-else-if="current?.status === 'ok'" class="cm-gif-figure">
      <img
        :src="current.url"
        :alt="current.title || 'GIF'"
        :width="current.width || undefined"
        :height="current.height || undefined"
        :style="gifAspectStyle"
        loading="lazy"
        referrerpolicy="no-referrer"
        @load="emit('load')"
      />
      <figcaption class="cm-gif-cap">
        <span class="cm-gif-title">{{ current.title || 'GIF' }}</span>
        <span class="cm-gif-attr">Powered By GIPHY</span>
      </figcaption>
    </figure>

    <div v-else class="cm-gif-plain">
      <span>Loading GIF…</span>
    </div>
  </div>
</template>

<style scoped>
.cm-gif-embed {
  margin-top: 6px;
  max-width: min(100%, 340px);
}
.cm-gif-plain,
.cm-gif-tap {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 2px;
  min-height: 44px;
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px solid rgba(255, 255, 255, 0.16);
  background: var(--ship-navy-deep, #0b1220);
  color: var(--ship-text-secondary, #c6d4e6);
  font-size: 13px;
}
.cm-gif-tap {
  width: 100%;
  cursor: pointer;
}
.cm-gif-tap-label {
  font-weight: 700;
  color: var(--ship-text-primary, #f4f7fb);
}
.cm-gif-tap-meta {
  font-size: 12px;
}
.cm-gif-retry {
  margin-top: 4px;
  min-height: 36px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.22);
  background: transparent;
  color: var(--ship-text-primary, #f4f7fb);
  font-size: 12px;
  cursor: pointer;
}
.cm-gif-figure {
  margin: 0;
  border-radius: 8px;
  overflow: hidden;
  border: 1px solid rgba(255, 255, 255, 0.14);
  background: var(--ship-navy-deep, #0b1220);
}
.cm-gif-figure img {
  display: block;
  width: 100%;
  height: auto;
  max-height: 280px;
  object-fit: contain;
}
.cm-gif-cap {
  display: flex;
  justify-content: space-between;
  gap: 8px;
  padding: 4px 8px;
  font-size: 11px;
  color: var(--ship-text-secondary, #c6d4e6);
}
.cm-gif-title {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cm-gif-attr {
  flex: none;
  font-weight: 700;
}
</style>
