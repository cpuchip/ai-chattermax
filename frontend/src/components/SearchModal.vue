<script setup lang="ts">
import { ref, reactive, computed, watch, onMounted, onUnmounted, nextTick } from 'vue'
import { state, actions } from '../store'
import { api, type SearchHit } from '../api'
import { safeAvatarUrl } from '../lib/avatar'
import { renderMarkdown } from '../lib/markdown'

const brokenAvatars = reactive<Record<string, boolean>>({})

const query = ref('')
const scope = ref<'all' | 'room'>('all')
const showFilters = ref(false)
const sender = ref('')
const afterDate = ref('')
const beforeDate = ref('')
const busy = ref(false)
const searched = ref(false)
const err = ref('')
const hits = ref<SearchHit[]>([])
const inputRef = ref<HTMLInputElement | null>(null)
let activeCtrl: AbortController | null = null

const currentRoom = computed(() => actions.currentRoom())
const canScopeRoom = computed(() => Boolean(currentRoom.value && !state.currentDMId))

watch(() => state.currentServerId, () => {
  if (activeCtrl) {
    activeCtrl.abort()
    activeCtrl = null
  }
  scope.value = 'all'
  busy.value = false
  hits.value = []
  searched.value = false
  err.value = ''
})

watch(canScopeRoom, (ok) => {
  if (!ok) scope.value = 'all'
})

function close() {
  if (activeCtrl) {
    activeCtrl.abort()
    activeCtrl = null
  }
  actions.closeSearch()
}

function clearFilters() {
  sender.value = ''
  afterDate.value = ''
  beforeDate.value = ''
  if (query.value.trim()) void runSearch()
}

async function runSearch() {
  const q = query.value.trim()
  if (!state.currentServerId) return
  if (!q) {
    hits.value = []
    searched.value = false
    err.value = ''
    return
  }
  if (activeCtrl) activeCtrl.abort()
  const ctrl = new AbortController()
  activeCtrl = ctrl
  busy.value = true
  err.value = ''
  try {
    const res = await api.searchServer(
      state.currentServerId,
      {
        q,
        roomId: scope.value === 'room' && canScopeRoom.value && currentRoom.value ? currentRoom.value.id : undefined,
        sender: sender.value.trim() || undefined,
        after: afterDate.value || undefined,
        before: beforeDate.value || undefined,
        limit: 50,
      },
      ctrl.signal,
    )
    if (activeCtrl !== ctrl) return
    hits.value = res.hits ?? []
    searched.value = true
  } catch (e) {
    if (ctrl.signal.aborted) return
    err.value = e instanceof Error ? e.message : 'Search failed.'
    hits.value = []
  } finally {
    if (activeCtrl === ctrl) {
      busy.value = false
      activeCtrl = null
    }
  }
}

async function openHit(hit: SearchHit) {
  await actions.openSearchHit(hit)
}

function fmtWhen(ts: string): string {
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
}

function initial(name: string): string {
  return (name.trim()[0] || '?').toUpperCase()
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    close()
  }
}

onMounted(() => {
  window.addEventListener('keydown', onKeydown, true)
  void nextTick(() => inputRef.value?.focus())
})
onUnmounted(() => {
  window.removeEventListener('keydown', onKeydown, true)
  if (activeCtrl) activeCtrl.abort()
})
</script>

<template>
  <div class="cm-modal-back cm-search-bg" role="dialog" aria-modal="true" aria-label="Search messages" @click.self="close">
    <div class="cm-modal cm-search-modal">
      <div class="cm-modal-head">
        <span>Search messages</span>
        <button type="button" class="cm-notice-dismiss" aria-label="Close search" @click="close">✕</button>
      </div>

      <form class="cm-search-form" @submit.prevent="runSearch">
        <div class="cm-search-row">
          <input
            ref="inputRef"
            v-model="query"
            type="search"
            class="cm-field cm-search-input"
            placeholder="Search words in your channels..."
            aria-label="Search query"
            autocomplete="off"
          />
          <button type="submit" class="cm-btn sm cm-search-go" :disabled="busy">Search</button>
        </div>

        <div class="cm-search-controls">
          <select v-model="scope" class="cm-field cm-search-scope" aria-label="Search scope" @change="query.trim() && runSearch()">
            <option value="all">All my channels</option>
            <option v-if="canScopeRoom" value="room">{{ currentRoom?.visibility === 'private' ? '🔒 ' : '#' }}{{ currentRoom?.name }}</option>
          </select>
          <button
            type="button"
            class="cm-btn sm alt cm-search-filter-btn"
            :aria-expanded="showFilters"
            @click="showFilters = !showFilters"
          >
            {{ showFilters ? 'Hide filters' : 'Filters' }}
          </button>
        </div>

        <div v-if="showFilters" class="cm-search-filters">
          <label class="cm-search-fitem">
            <span>From</span>
            <input v-model="sender" type="text" class="cm-field" placeholder="Person or agent name" />
          </label>
          <label class="cm-search-fitem">
            <span>After</span>
            <input v-model="afterDate" type="date" class="cm-field" />
          </label>
          <label class="cm-search-fitem">
            <span>Before</span>
            <input v-model="beforeDate" type="date" class="cm-field" />
          </label>
          <button type="button" class="cm-btn sm alt cm-search-clear" @click="clearFilters">Clear filters</button>
        </div>
      </form>

      <div class="cm-search-results">
        <p v-if="err" class="cm-err" role="alert">{{ err }}</p>
        <p v-else-if="busy" class="cm-hint">Searching...</p>
        <p v-else-if="searched && !hits.length" class="cm-hint">No matching messages in channels you can see.</p>
        <p v-else-if="!searched" class="cm-hint">Type words and press Search. Searches channels and threads you have access to.</p>

        <button
          v-for="hit in hits"
          :key="hit.id"
          type="button"
          class="cm-search-hit"
          @click="openHit(hit)"
        >
          <div class="cm-search-hit-top">
            <span class="cm-search-room">{{ hit.roomVisibility === 'private' ? '🔒 ' : '#' }}{{ hit.roomName }}</span>
            <span v-if="hit.threadRootId" class="cm-search-thread-tag">Thread</span>
            <span class="cm-search-when">{{ fmtWhen(hit.ts) }}</span>
          </div>
          <div class="cm-search-hit-who">
            <img
              v-if="safeAvatarUrl(hit.senderAvatar) && !brokenAvatars[safeAvatarUrl(hit.senderAvatar)]"
              :src="safeAvatarUrl(hit.senderAvatar)"
              alt=""
              class="cm-search-ava"
              @error="brokenAvatars[safeAvatarUrl(hit.senderAvatar)] = true"
            />
            <span v-else class="cm-search-ava cm-search-ava-init">{{ hit.senderKind === 'persona' ? '◆' : initial(hit.sender) }}</span>
            <span class="cm-search-sender">{{ hit.sender }}</span>
          </div>
          <div class="cm-search-snippet cm-md" v-html="renderMarkdown(hit.body)" />
        </button>
      </div>
    </div>
  </div>
</template>
