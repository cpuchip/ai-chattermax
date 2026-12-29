<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, provide, ref, watch } from 'vue'
import {
  EMOJI_CATEGORIES,
  emojiByCategory,
  emojiLoadError,
  emojiReady,
  ensureEmojiLoaded,
  getRecentEmoji,
  recordRecentEmoji,
  searchEmoji,
  type EmojiEntry,
} from '../lib/emoji'
import {
  ANIMATED_EMOJI,
  ensureMotionListener,
  osReducedMotion,
  searchAnimatedEmoji,
  setMotionOff,
  useStillEmoji,
  userMotionOff,
} from '../lib/animatedEmoji'
import AnimatedEmoji from './AnimatedEmoji.vue'
import { customEmojiListForServer, customEmojiUrl } from '../lib/customEmoji'

const TAB_RECENT = -1
const TAB_ANIMATED = -2
const TAB_CUSTOM = -3

const props = withDefaults(defineProps<{
  placement?: 'up' | 'overlay'
  mode?: 'insert' | 'react'
  serverId?: string
  buttonLabel?: string
  buttonTitle?: string
  buttonText?: string
  buttonClass?: string
  activeEmoji?: string
  closeOnSelect?: boolean
  showTrigger?: boolean
  dialogLabel?: string
  showClear?: boolean
  clearLabel?: string
}>(), {
  placement: 'up',
  mode: 'insert',
  serverId: '',
  buttonLabel: 'Pick emoji',
  buttonTitle: 'Emoji',
  buttonText: '☺',
  buttonClass: '',
  activeEmoji: '',
  closeOnSelect: true,
  showTrigger: true,
  dialogLabel: 'Choose an emoji',
  showClear: false,
  clearLabel: 'Clear',
})

const emit = defineEmits<{
  (e: 'select', emoji: string): void
  (e: 'clear'): void
  (e: 'closed'): void
}>()

const open = ref(false)
const query = ref('')
const activeCat = ref<number>(0)
const searchRef = ref<HTMLInputElement | null>(null)
const triggerRef = ref<HTMLButtonElement | null>(null)
const wrapRef = ref<HTMLElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
const bodyRef = ref<HTMLElement | null>(null)
provide('emojiScrollRoot', bodyRef)

const recent = computed<EmojiEntry[]>(() => getRecentEmoji())
const isSearching = computed(() => query.value.trim().length > 0)
const searchResults = computed<EmojiEntry[]>(() => searchEmoji(query.value))
const animatedSearchResults = computed(() => searchAnimatedEmoji(query.value))
const customSearchResults = computed(() => {
  const q = query.value.trim().toLowerCase().replace(/^:|:$/g, '')
  if (!q) return []
  const tokens = q.split(/[\s_-]+/).filter(Boolean)
  if (!tokens.length) return []
  return customItems.value.filter((ce) => {
    const norm = ce.name.toLowerCase()
    const words = norm.replace(/[-_]+/g, ' ')
    return tokens.every((tok) => norm.includes(tok) || words.includes(tok))
  })
})
const unicodeSearchResults = computed<EmojiEntry[]>(() => {
  if (!emojiReady.value) return []
  const seen = new Set<string>()
  for (const a of animatedSearchResults.value) {
    seen.add(a.emoji)
    seen.add(a.emoji.replace(/\uFE0F/g, ''))
  }
  return searchResults.value.filter((e) => !seen.has(e.emoji) && !seen.has(e.emoji.replace(/\uFE0F/g, '')))
})
const totalSearchHits = computed(
  () => customSearchResults.value.length + animatedSearchResults.value.length + unicodeSearchResults.value.length,
)

const activeCategoryMeta = computed(() =>
  EMOJI_CATEGORIES.find((c) => c.id === activeCat.value) ?? EMOJI_CATEGORIES[0],
)

const activeCategoryItems = computed<EmojiEntry[]>(() =>
  emojiByCategory(activeCategoryMeta.value.id),
)

const showRecentSection = computed(
  () => !isSearching.value && recent.value.length > 0 && activeCat.value >= 0,
)
const showOnlyRecent = computed(() => !isSearching.value && activeCat.value === TAB_RECENT)
const showAnimatedTab = computed(() => !isSearching.value && activeCat.value === TAB_ANIMATED)
const customItems = computed(() => (props.serverId ? customEmojiListForServer(props.serverId) : []))
const showCustomTab = computed(() => !isSearching.value && activeCat.value === TAB_CUSTOM)

function onDocPointerDown(e: MouseEvent) {
  if (!open.value || props.placement !== 'up') return
  const target = e.target as Node | null
  if (!target) return
  if (wrapRef.value?.contains(target) || panelRef.value?.contains(target)) return
  close(false)
}

function attachDocListener() {
  document.addEventListener('mousedown', onDocPointerDown)
}

function detachDocListener() {
  document.removeEventListener('mousedown', onDocPointerDown)
}

function isTouchDevice(): boolean {
  try {
    return window.matchMedia?.('(pointer: coarse)').matches ?? false
  } catch {
    return false
  }
}

function openPicker() {
  open.value = true
  query.value = ''
  activeCat.value = 0
  ensureMotionListener()
  if (props.placement === 'up') attachDocListener()
  void ensureEmojiLoaded()
  // On touch screens, avoid popping the virtual keyboard over half the emoji grid.
  if (!isTouchDevice()) {
    nextTick(() => {
      searchRef.value?.focus({ preventScroll: true })
    })
  }
}

function close(restoreFocus = true) {
  if (!open.value) return
  open.value = false
  query.value = ''
  detachDocListener()
  if (restoreFocus) {
    nextTick(() => {
      if (triggerRef.value && triggerRef.value.offsetParent !== null) {
        triggerRef.value.focus({ preventScroll: true })
      } else {
        emit('closed')
      }
    })
  } else if (!props.showTrigger) {
    emit('closed')
  }
}

function toggle() {
  if (open.value) close(true)
  else openPicker()
}

function chooseEmoji(emoji: string, saveRecent = true) {
  if (saveRecent) recordRecentEmoji(emoji)
  emit('select', emoji)
  if (props.closeOnSelect) close(false)
}

function chooseClear() {
  emit('clear')
  if (props.closeOnSelect) close(true)
}

function toggleMotion() {
  if (osReducedMotion.value) return
  setMotionOff(!userMotionOff.value)
}

function onSearchEnter() {
  if (!isSearching.value) return
  if (customSearchResults.value.length) {
    const ce = customSearchResults.value[0]
    chooseEmoji(props.mode === 'react' ? `custom:${ce.id}` : `:${ce.name}: `, false)
    return
  }
  if (animatedSearchResults.value.length) {
    chooseEmoji(animatedSearchResults.value[0].emoji)
    return
  }
  if (!emojiReady.value || !unicodeSearchResults.value.length) return
  chooseEmoji(unicodeSearchResults.value[0].emoji)
}

function reloadPage() {
  window.location.reload()
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && open.value) {
    e.preventDefault()
    e.stopPropagation()
    close(true)
  }
}

watch(() => props.placement, (next) => {
  if (!open.value) return
  if (next === 'up') attachDocListener()
  else detachDocListener()
})

onMounted(() => ensureMotionListener())
onUnmounted(() => detachDocListener())

defineExpose({ openPicker, close, isOpen: () => open.value })
</script>

<template>
  <div ref="wrapRef" class="cm-emoji-wrap" @keydown="onKeydown">
    <button
      v-if="showTrigger"
      ref="triggerRef"
      type="button"
      class="cm-emoji-btn"
      :class="buttonClass"
      :aria-expanded="open"
      aria-haspopup="dialog"
      :aria-label="buttonLabel"
      :title="buttonTitle"
      @click="toggle"
    >
      {{ buttonText }}
    </button>

    <Teleport v-if="open" to="body" :disabled="placement !== 'overlay'">
      <div
        :class="placement === 'overlay' ? 'cm-emoji-backdrop' : 'cm-emoji-anchor'"
        @click.self="placement === 'overlay' && close(true)"
        @keydown="onKeydown"
      >
        <div
          ref="panelRef"
          class="cm-emoji-panel"
          :class="placement === 'overlay' ? 'cm-emoji-overlay' : 'cm-emoji-up'"
          role="dialog"
          :aria-modal="placement === 'overlay' ? 'true' : undefined"
          :aria-label="dialogLabel"
        >
          <div class="cm-emoji-head">
            <input
              ref="searchRef"
              v-model="query"
              type="text"
              inputmode="search"
              class="cm-emoji-search"
              placeholder="Search emoji…"
              autocomplete="off"
              aria-label="Search emoji"
              @keydown.enter.prevent="onSearchEnter"
            />
            <button
              type="button"
              class="cm-emoji-close"
              aria-label="Close emoji picker"
              @click="close(true)"
            >
              ✕
            </button>
          </div>

          <div v-if="!isSearching" class="cm-emoji-tabs" role="tablist" aria-label="Emoji categories">
            <button
              v-if="recent.length"
              type="button"
              role="tab"
              class="cm-emoji-tab"
              :class="{ on: activeCat === TAB_RECENT }"
              :aria-selected="activeCat === TAB_RECENT"
              aria-label="Recently used"
              title="Recently used"
              @click="activeCat = TAB_RECENT"
            >
              🕒
            </button>
            <button
              type="button"
              role="tab"
              class="cm-emoji-tab"
              :class="{ on: activeCat === TAB_ANIMATED }"
              :aria-selected="activeCat === TAB_ANIMATED"
              aria-label="Animated"
              title="Animated emoji"
              @click="activeCat = TAB_ANIMATED"
            >
              ✨
            </button>
            <button
              v-if="customItems.length"
              type="button"
              role="tab"
              class="cm-emoji-tab cm-emoji-tab-custom"
              :class="{ on: activeCat === TAB_CUSTOM }"
              :aria-selected="activeCat === TAB_CUSTOM"
              aria-label="Server emoji"
              title="Server emoji"
              @click="activeCat = TAB_CUSTOM"
            >
              <svg viewBox="0 0 20 20" width="20" height="20" aria-hidden="true">
                <path d="M3.5 10.6V5a1.5 1.5 0 0 1 1.5-1.5h5.6a1.5 1.5 0 0 1 1.06.44l5.4 5.4a1.5 1.5 0 0 1 0 2.12l-5.6 5.6a1.5 1.5 0 0 1-2.12 0l-5.4-5.4a1.5 1.5 0 0 1-.44-1.06Z" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round" />
                <circle cx="7.3" cy="7.3" r="1.25" fill="currentColor" />
              </svg>
            </button>
            <button
              v-for="cat in EMOJI_CATEGORIES"
              :key="cat.id"
              type="button"
              role="tab"
              class="cm-emoji-tab"
              :class="{ on: activeCat === cat.id }"
              :aria-selected="activeCat === cat.id"
              :aria-label="cat.name"
              :title="cat.name"
              @click="activeCat = cat.id"
            >
              {{ cat.icon }}
            </button>
          </div>

          <div ref="bodyRef" class="cm-emoji-body">
            <template v-if="showCustomTab">
              <div class="cm-emoji-section-label">
                Server ({{ customItems.length }})
              </div>
              <div class="cm-emoji-grid">
                <button
                  v-for="ce in customItems"
                  :key="'c-' + ce.id"
                  type="button"
                  class="cm-emoji-cell"
                  :aria-label="`:${ce.name}:`"
                  :title="`:${ce.name}:`"
                  @click="chooseEmoji(mode === 'react' ? `custom:${ce.id}` : `:${ce.name}: `, false)"
                >
                  <img
                    :src="customEmojiUrl(ce, useStillEmoji)"
                    :alt="`:${ce.name}:`"
                    width="32"
                    height="32"
                    loading="lazy"
                    decoding="async"
                    referrerpolicy="no-referrer"
                  />
                </button>
              </div>
            </template>

            <template v-else-if="showAnimatedTab">
              <div class="cm-emoji-section-label">
                Animated ({{ ANIMATED_EMOJI.length }})
              </div>
              <div class="cm-emoji-grid cm-emoji-animated-grid">
                <button
                  v-for="entry in ANIMATED_EMOJI"
                  :key="'a-' + entry.slug"
                  type="button"
                  class="cm-emoji-cell"
                  :class="{ on: activeEmoji === entry.emoji }"
                  :aria-label="entry.name"
                  :title="entry.name"
                  @click="chooseEmoji(entry.emoji)"
                >
                  <AnimatedEmoji :emoji="entry.emoji" :size="32" :alt="entry.name" :lazy-animate="true" />
                </button>
              </div>
            </template>

            <template v-else-if="isSearching">
              <template v-if="customSearchResults.length">
                <div class="cm-emoji-section-label">Server ({{ customSearchResults.length }})</div>
                <div class="cm-emoji-grid">
                  <button
                    v-for="ce in customSearchResults"
                    :key="'sc-' + ce.id"
                    type="button"
                    class="cm-emoji-cell"
                    :aria-label="`:${ce.name}:`"
                    :title="`:${ce.name}:`"
                    @click="chooseEmoji(mode === 'react' ? `custom:${ce.id}` : `:${ce.name}: `, false)"
                  >
                    <img
                      :src="customEmojiUrl(ce, useStillEmoji)"
                      :alt="`:${ce.name}:`"
                      width="32"
                      height="32"
                      loading="lazy"
                      decoding="async"
                      referrerpolicy="no-referrer"
                    />
                  </button>
                </div>
              </template>

              <template v-if="animatedSearchResults.length">
                <div class="cm-emoji-section-label">Animated ({{ animatedSearchResults.length }})</div>
                <div class="cm-emoji-grid cm-emoji-animated-grid">
                  <button
                    v-for="entry in animatedSearchResults"
                    :key="'sa-' + entry.slug"
                    type="button"
                    class="cm-emoji-cell"
                    :class="{ on: activeEmoji === entry.emoji }"
                    :aria-label="entry.name"
                    :title="entry.name"
                    @click="chooseEmoji(entry.emoji)"
                  >
                    <AnimatedEmoji :emoji="entry.emoji" :size="32" :alt="entry.name" :lazy-animate="true" />
                  </button>
                </div>
              </template>

              <template v-if="unicodeSearchResults.length">
                <div class="cm-emoji-section-label">Results ({{ unicodeSearchResults.length }})</div>
                <div class="cm-emoji-grid">
                  <button
                    v-for="entry in unicodeSearchResults"
                    :key="entry.emoji"
                    type="button"
                    class="cm-emoji-cell"
                    :class="{ on: activeEmoji === entry.emoji }"
                    :aria-label="entry.name"
                    :title="entry.name"
                    @click="chooseEmoji(entry.emoji)"
                  >
                    {{ entry.emoji }}
                  </button>
                </div>
              </template>

              <p v-if="!emojiReady && !emojiLoadError" class="cm-emoji-empty">Loading emoji…</p>
              <div v-else-if="emojiLoadError && !totalSearchHits" class="cm-emoji-empty">
                <p>Could not load emoji list.</p>
                <button type="button" class="cm-emoji-reload" @click="reloadPage">Reload the page</button>
              </div>
              <p v-else-if="!totalSearchHits" class="cm-emoji-empty">No matching emoji.</p>
            </template>

            <p v-else-if="!emojiReady && !emojiLoadError" class="cm-emoji-empty">Loading emoji…</p>
            <div v-else-if="emojiLoadError" class="cm-emoji-empty">
              <p>Could not load emoji list.</p>
              <button type="button" class="cm-emoji-reload" @click="reloadPage">Reload the page</button>
            </div>

            <template v-else-if="showOnlyRecent">
              <div class="cm-emoji-section-label">Recently used</div>
              <div class="cm-emoji-grid">
                <button
                  v-for="entry in recent"
                  :key="'r-' + entry.emoji"
                  type="button"
                  class="cm-emoji-cell"
                  :class="{ on: activeEmoji === entry.emoji }"
                  :aria-label="entry.name"
                  :title="entry.name"
                  @click="chooseEmoji(entry.emoji)"
                >
                  {{ entry.emoji }}
                </button>
              </div>
            </template>

            <template v-else>
              <template v-if="showRecentSection">
                <div class="cm-emoji-section-label">Recently used</div>
                <div class="cm-emoji-grid cm-emoji-recent">
                  <button
                    v-for="entry in recent"
                    :key="'t-' + entry.emoji"
                    type="button"
                    class="cm-emoji-cell"
                    :class="{ on: activeEmoji === entry.emoji }"
                    :aria-label="entry.name"
                    :title="entry.name"
                    @click="chooseEmoji(entry.emoji)"
                  >
                    {{ entry.emoji }}
                  </button>
                </div>
              </template>

              <div class="cm-emoji-section-label">{{ activeCategoryMeta.name }}</div>
              <div class="cm-emoji-grid">
                <button
                  v-for="entry in activeCategoryItems"
                  :key="entry.emoji"
                  type="button"
                  class="cm-emoji-cell"
                  :class="{ on: activeEmoji === entry.emoji }"
                  :aria-label="entry.name"
                  :title="entry.name"
                  @click="chooseEmoji(entry.emoji)"
                >
                  {{ entry.emoji }}
                </button>
              </div>
            </template>
          </div>

          <div class="cm-emoji-foot">
            <button
              v-if="showClear && activeEmoji"
              type="button"
              class="cm-emoji-clear"
              @click="chooseClear"
            >
              {{ clearLabel }}
            </button>
            <button
              type="button"
              class="cm-emoji-motion-btn"
              :aria-pressed="useStillEmoji"
              :disabled="osReducedMotion"
              :title="osReducedMotion ? 'System reduced motion is enabled' : 'Switch animated emoji movement off or on'"
              @click="toggleMotion"
            >
              {{ osReducedMotion ? 'Still (system)' : (userMotionOff ? 'Motion: Off' : 'Motion: On') }}
            </button>
            <span class="cm-emoji-attr">Unicode 16.0 · Original · Fluent MIT</span>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>

<style scoped>
.cm-emoji-wrap {
  position: static;
  display: inline-flex;
  align-items: center;
}
.cm-emoji-anchor {
  display: contents;
}
.cm-emoji-btn {
  flex: none;
  min-width: var(--ship-touch-min, 44px);
  min-height: var(--ship-touch-min, 44px);
  padding: 0 8px;
  border-radius: var(--ship-radius-sm, 6px);
  border: var(--ship-border-subtle, 1px solid rgba(255, 255, 255, 0.2));
  background: var(--ship-navy-card, #172338);
  color: var(--ship-text-primary, #f4f7fb);
  font-size: 19px;
  line-height: 1;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}
.cm-emoji-btn:hover {
  background: var(--ship-navy-hover, #20314e);
  border-color: var(--ship-gold-border-hi, #f7dc94);
}
.cm-emoji-panel {
  display: flex;
  flex-direction: column;
  background: var(--ship-navy-header, #10192b);
  border: var(--ship-border, 1.5px solid #d4a853);
  border-radius: var(--ship-radius-md, 10px);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.5);
  overflow: hidden;
  color: var(--ship-text-primary, #f4f7fb);
}
.cm-emoji-up {
  position: absolute;
  left: 8px;
  right: 8px;
  bottom: calc(100% + 8px);
  max-width: 380px;
  max-height: min(56dvh, 420px);
  z-index: 45;
}
@media (max-height: 540px) {
  .cm-emoji-up {
    position: fixed;
    left: 8px;
    right: 8px;
    top: 8px;
    bottom: auto;
    margin: 0 auto;
    max-height: calc(100dvh - 16px);
  }
  .cm-emoji-overlay {
    max-height: calc(100dvh - 16px);
  }
  .cm-emoji-head {
    padding: 6px 8px;
  }
  .cm-emoji-tabs {
    flex-wrap: nowrap;
    overflow-x: auto;
    padding: 2px 6px;
  }
  .cm-emoji-body {
    min-height: 0;
  }
  .cm-emoji-section-label,
  .cm-emoji-foot {
    display: none;
  }
}
.cm-emoji-backdrop {
  position: fixed;
  inset: 0;
  z-index: 80;
  background: rgba(6, 12, 24, 0.65);
  display: flex;
  align-items: flex-end;
  justify-content: center;
  padding: 12px 8px;
}
.cm-emoji-overlay {
  width: 100%;
  max-width: 380px;
  max-height: min(74dvh, 440px);
}
@media (min-width: 600px) {
  .cm-emoji-backdrop {
    align-items: center;
  }
}
.cm-emoji-head {
  flex: none;
  display: flex;
  gap: 6px;
  padding: 8px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.12);
}
.cm-emoji-search {
  flex: 1;
  min-width: 0;
  min-height: 44px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.22);
  background: var(--ship-navy-deep, #0b1526);
  color: var(--ship-text-primary, #f4f7fb);
  font-size: 16px;
}
.cm-emoji-search:focus {
  outline: none;
  border-color: var(--ship-gold-border-hi, #f7dc94);
}
.cm-emoji-close {
  flex: none;
  min-width: 44px;
  min-height: 44px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.22);
  background: transparent;
  color: var(--ship-text-primary, #f4f7fb);
  font-size: 16px;
  cursor: pointer;
}
.cm-emoji-close:hover {
  border-color: var(--ship-gold-border-hi, #f7dc94);
}
.cm-emoji-tabs {
  flex: none;
  display: flex;
  gap: 2px;
  padding: 4px 6px;
  overflow-x: auto;
  border-bottom: 1px solid rgba(255, 255, 255, 0.1);
  scrollbar-width: thin;
}
.cm-emoji-tab {
  flex: 0 0 44px;
  min-width: 44px;
  min-height: 44px;
  padding: 0;
  border: 1px solid transparent;
  border-radius: 6px;
  background: transparent;
  font-size: 19px;
  line-height: 1;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}
.cm-emoji-tab:hover {
  background: var(--ship-navy-hover, rgba(24, 42, 72, 0.96));
}
.cm-emoji-tab-custom {
  color: var(--ship-gold-bright, #f0c96b);
}
.cm-emoji-tab.on {
  border-color: var(--ship-gold-border-hi, #f7dc94);
  background: rgba(229, 185, 92, 0.22);
}
.cm-emoji-body {
  flex: 1;
  min-height: 96px;
  overflow-y: auto;
  padding: 6px 8px 10px;
}
.cm-emoji-section-label {
  font-size: 11px;
  font-weight: 800;
  letter-spacing: 0.06em;
  text-transform: uppercase;
  color: var(--ship-gold, #d4a853);
  margin: 6px 2px 4px;
}
.cm-emoji-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(44px, 1fr));
  gap: 2px;
}
.cm-emoji-recent {
  margin-bottom: 8px;
}
.cm-emoji-cell {
  min-width: 44px;
  min-height: 44px;
  padding: 0;
  border: 1px solid transparent;
  border-radius: 8px;
  background: transparent;
  font-size: 24px;
  line-height: 1;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
}
.cm-emoji-cell:hover {
  background: var(--ship-navy-hover, rgba(24, 42, 72, 0.96));
  border-color: rgba(247, 220, 148, 0.5);
}
.cm-emoji-cell.on {
  border-color: var(--ship-gold-border-hi, #f7dc94);
  background: rgba(229, 185, 92, 0.24);
}
.cm-emoji-empty {
  margin: 20px 8px;
  text-align: center;
  font-size: 14px;
  color: var(--ship-text-secondary, #c6d4e6);
}
.cm-emoji-empty p {
  margin: 0 0 10px;
}
.cm-emoji-reload {
  min-height: 44px;
  padding: 0 14px;
  border-radius: 6px;
  border: 1px solid var(--ship-gold, #d4a853);
  background: var(--ship-navy-card, #122139);
  color: var(--ship-gold-bright, #f0c96b);
  font-size: 14px;
  font-weight: 700;
  cursor: pointer;
}
.cm-emoji-reload:hover {
  background: var(--ship-navy-hover, rgba(24, 42, 72, 0.96));
}
.cm-emoji-foot {
  flex: none;
  padding: 6px 10px;
  border-top: 1px solid rgba(255, 255, 255, 0.1);
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 8px;
}
.cm-emoji-clear {
  min-height: 44px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid rgba(248, 113, 113, 0.45);
  background: transparent;
  color: #fecaca;
  font-size: 12px;
  font-weight: 700;
  cursor: pointer;
}
.cm-emoji-motion-btn {
  min-height: 44px;
  padding: 0 8px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.2);
  background: var(--ship-navy-card, #122139);
  color: var(--ship-text-secondary, #c6d4e6);
  font-size: 11px;
  font-weight: 700;
  cursor: pointer;
}
.cm-emoji-motion-btn[aria-pressed='true'] {
  border-color: var(--ship-gold, #d4a853);
  color: var(--ship-gold-bright, #f0c96b);
}
.cm-emoji-motion-btn:disabled {
  opacity: 0.75;
  cursor: default;
}
.cm-emoji-attr {
  margin-left: auto;
  font-size: 11px;
  color: var(--ship-text-muted, #9aaec7);
}
</style>
