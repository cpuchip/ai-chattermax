<script setup lang="ts">
import { ref, onUnmounted, watch } from 'vue'
import {
  GIPHY_API_BASE,
  GIPHY_SEARCH_DEBOUNCE_MS,
  cleanGifTitle,
  searchGiphy,
  type GifSearchResult,
  type GifSelection,
} from '../lib/giphy'

const props = withDefaults(defineProps<{
  apiKey: string
  rating: string
  tapToLoad?: boolean
  apiBase?: string
  fetchImpl?: typeof fetch
}>(), {
  tapToLoad: false,
  apiBase: GIPHY_API_BASE,
})

const emit = defineEmits<{
  (e: 'select', gif: GifSelection): void
}>()

const open = ref(false)
const query = ref('')
const results = ref<GifSearchResult[]>([])
const busy = ref(false)
const statusMsg = ref('')
const previewedIds = ref<Set<string>>(new Set())

let debounceTimer: number | undefined
let activeCtrl: AbortController | null = null

function clearPending() {
  if (debounceTimer !== undefined) {
    window.clearTimeout(debounceTimer)
    debounceTimer = undefined
  }
  if (activeCtrl) {
    activeCtrl.abort()
    activeCtrl = null
  }
}

function openPicker() {
  open.value = true
}

function toggle() {
  open.value = !open.value
  if (!open.value) {
    clearPending()
  }
}

function close() {
  open.value = false
  clearPending()
}

defineExpose({ openPicker, close })

async function runSearch(q: string) {
  const trimmed = q.trim()
  if (!trimmed) {
    results.value = []
    statusMsg.value = ''
    busy.value = false
    return
  }
  if (activeCtrl) activeCtrl.abort()
  const ctrl = new AbortController()
  activeCtrl = ctrl
  busy.value = true
  statusMsg.value = ''
  try {
    const items = await searchGiphy({
      apiKey: props.apiKey,
      query: trimmed,
      rating: props.rating,
      apiBase: props.apiBase,
      signal: ctrl.signal,
      fetchImpl: props.fetchImpl,
    })
    if (activeCtrl !== ctrl) return
    results.value = items
    previewedIds.value = new Set()
    if (!items.length) statusMsg.value = 'No GIFs found.'
  } catch (err) {
    if (ctrl.signal.aborted) return
    results.value = []
    const msg = err instanceof Error ? err.message : ''
    statusMsg.value = msg === 'rate_limited'
      ? 'GIPHY search limit reached for now. Try again later.'
      : 'Could not reach GIPHY right now.'
  } finally {
    if (activeCtrl === ctrl) {
      busy.value = false
      activeCtrl = null
    }
  }
}

watch(query, (val) => {
  if (!open.value) return
  if (debounceTimer !== undefined) window.clearTimeout(debounceTimer)
  if (!val.trim()) {
    clearPending()
    results.value = []
    statusMsg.value = ''
    busy.value = false
    return
  }
  debounceTimer = window.setTimeout(() => {
    debounceTimer = undefined
    void runSearch(val)
  }, GIPHY_SEARCH_DEBOUNCE_MS)
})

function revealPreview(id: string) {
  const next = new Set(previewedIds.value)
  next.add(id)
  previewedIds.value = next
}

function choose(item: GifSearchResult) {
  emit('select', {
    provider: 'giphy',
    externalId: item.externalId,
    title: cleanGifTitle(item.title),
  })
  close()
}

function onSearchEnter() {
  if (debounceTimer !== undefined) {
    window.clearTimeout(debounceTimer)
    debounceTimer = undefined
  }
  void runSearch(query.value)
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && open.value) {
    e.stopPropagation()
    close()
  }
}

onUnmounted(() => clearPending())
</script>

<template>
  <div v-if="apiKey.trim()" class="cm-gif-wrap" @keydown="onKeydown">
    <button
      type="button"
      class="cm-gif-btn"
      :aria-expanded="open"
      aria-label="Search GIFs"
      title="GIFs (GIPHY)"
      @click="toggle"
    >
      GIF
    </button>

    <div v-if="open" class="cm-gif-panel" role="dialog" aria-label="Search GIPHY GIFs">
      <div class="cm-gif-head">
        <input
          v-model="query"
          type="text"
          inputmode="search"
          class="cm-gif-search"
          placeholder="Search GIFs…"
          autocomplete="off"
          aria-label="Search GIFs"
          @keydown.enter.prevent="onSearchEnter"
        />
        <button type="button" class="cm-gif-close" aria-label="Close GIF picker" @click="close">✕</button>
      </div>

      <div class="cm-gif-body">
        <p v-if="busy" class="cm-gif-note">Searching GIPHY…</p>
        <p v-else-if="statusMsg" class="cm-gif-note">{{ statusMsg }}</p>
        <p v-else-if="!query.trim()" class="cm-gif-note">Type a word to search GIPHY.</p>

        <div v-if="results.length" class="cm-gif-grid">
          <div v-for="item in results" :key="item.externalId" class="cm-gif-cell">
            <button
              v-if="tapToLoad && !previewedIds.has(item.externalId)"
              type="button"
              class="cm-gif-tile cm-gif-tap-preview"
              :data-gif-id="item.externalId"
              @click="choose(item)"
            >
              <span class="cm-gif-tap-title">{{ item.title || 'GIF' }}</span>
              <span class="cm-gif-tap-sub">Tap to load or send</span>
            </button>
            <button
              v-else
              type="button"
              class="cm-gif-tile"
              :data-gif-id="item.externalId"
              :title="item.title || 'Send GIF'"
              @click="choose(item)"
            >
              <img
                :src="item.previewUrl"
                :alt="item.title || 'GIF'"
                loading="lazy"
                referrerpolicy="no-referrer"
              />
            </button>
            <button
              v-if="tapToLoad && !previewedIds.has(item.externalId)"
              type="button"
              class="cm-gif-preview-link"
              @click="revealPreview(item.externalId)"
            >
              Preview
            </button>
          </div>
        </div>
      </div>

      <div class="cm-gif-foot">
        <span class="cm-gif-attr">Powered By GIPHY</span>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cm-gif-wrap {
  position: static;
  display: inline-flex;
  align-items: center;
}
.cm-gif-btn {
  min-width: var(--ship-touch-min, 44px);
  min-height: var(--ship-touch-min, 44px);
  padding: 0 10px;
  border-radius: var(--ship-radius-sm, 6px);
  border: var(--ship-border-subtle, 1px solid rgba(255, 255, 255, 0.2));
  background: var(--ship-navy-card, #172338);
  color: var(--ship-text-primary, #f4f7fb);
  font-weight: 700;
  font-size: 13px;
  letter-spacing: 0.05em;
  cursor: pointer;
}
.cm-gif-btn:hover {
  background: var(--ship-navy-hover, #20314e);
}
.cm-gif-panel {
  position: absolute;
  left: 8px;
  right: 8px;
  bottom: calc(100% + 8px);
  max-width: 380px;
  max-height: min(50dvh, 420px);
  display: flex;
  flex-direction: column;
  background: var(--ship-navy-header, #10192b);
  border: var(--ship-border, 1px solid rgba(240, 201, 107, 0.45));
  border-radius: var(--ship-radius-md, 10px);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.45);
  z-index: 40;
  overflow: hidden;
}
.cm-gif-head {
  display: flex;
  gap: 6px;
  padding: 8px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.12);
}
.cm-gif-search {
  flex: 1;
  min-width: 0;
  min-height: 44px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  background: var(--ship-navy-deep, #0b1220);
  color: var(--ship-text-primary, #f4f7fb);
  font-size: 15px;
}
.cm-gif-close {
  min-width: 44px;
  min-height: 44px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  background: transparent;
  color: var(--ship-text-primary, #f4f7fb);
  font-size: 16px;
  cursor: pointer;
}
.cm-gif-body {
  flex: 1;
  min-height: 80px;
  overflow-y: auto;
  padding: 8px;
}
@media (max-height: 540px) {
  .cm-gif-panel {
    position: fixed;
    left: 8px;
    right: 8px;
    top: 8px;
    bottom: auto;
    margin: 0 auto;
    max-height: calc(100dvh - 16px);
  }
  .cm-gif-head {
    padding: 6px 8px;
  }
  .cm-gif-body {
    min-height: 0;
  }
}
.cm-gif-note {
  margin: 12px 4px;
  text-align: center;
  font-size: 14px;
  color: var(--ship-text-secondary, #c6d4e6);
}
.cm-gif-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px;
}
.cm-gif-cell {
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.cm-gif-tile {
  width: 100%;
  min-height: 88px;
  padding: 0;
  border: 1px solid rgba(255, 255, 255, 0.14);
  border-radius: 6px;
  background: var(--ship-navy-deep, #0b1220);
  color: var(--ship-text-primary, #f4f7fb);
  overflow: hidden;
  cursor: pointer;
}
.cm-gif-tile img {
  display: block;
  width: 100%;
  height: 110px;
  object-fit: cover;
}
.cm-gif-tap-preview {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 8px;
  text-align: center;
  gap: 4px;
}
.cm-gif-tap-title {
  font-size: 13px;
  font-weight: 600;
}
.cm-gif-tap-sub {
  font-size: 12px;
  color: var(--ship-text-secondary, #c6d4e6);
}
.cm-gif-preview-link {
  min-height: 36px;
  border: 1px solid rgba(255, 255, 255, 0.18);
  border-radius: 6px;
  background: transparent;
  color: var(--ship-text-secondary, #c6d4e6);
  font-size: 12px;
  cursor: pointer;
}
.cm-gif-foot {
  padding: 6px 10px;
  border-top: 1px solid rgba(255, 255, 255, 0.12);
  display: flex;
  justify-content: flex-end;
}
.cm-gif-attr {
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.04em;
  color: var(--ship-text-secondary, #c6d4e6);
}
</style>
