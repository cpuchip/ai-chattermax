<script setup lang="ts">
import { ref, computed, watch, onMounted, onUnmounted, nextTick } from 'vue'
import { state, actions } from '../store'

interface SwitchItem {
  kind: 'room' | 'dm'
  id: string
  label: string
  icon: string
  sub: string
}

const filter = ref('')
const activeIdx = ref(0)
const inputRef = ref<HTMLInputElement | null>(null)

const allItems = computed<SwitchItem[]>(() => {
  const out: SwitchItem[] = []
  for (const r of state.rooms) {
    out.push({
      kind: 'room',
      id: r.id,
      label: r.name,
      icon: r.visibility === 'private' ? '🔒' : '#',
      sub: r.visibility === 'private' ? 'Locked channel' : 'Channel',
    })
  }
  for (const d of state.dms) {
    out.push({
      kind: 'dm',
      id: d.id,
      label: d.otherName,
      icon: d.otherKind === 'persona' ? '◆' : '@',
      sub: d.otherKind === 'persona' ? 'Direct message (agent)' : 'Direct message',
    })
  }
  return out
})

const items = computed<SwitchItem[]>(() => {
  const q = filter.value.trim().toLowerCase()
  if (!q) return allItems.value
  return allItems.value.filter((it) => it.label.toLowerCase().includes(q) || it.sub.toLowerCase().includes(q))
})

watch(items, () => {
  activeIdx.value = 0
})

function close() {
  actions.closeSwitcher()
}

function pick(it: SwitchItem | undefined) {
  if (!it) return
  actions.closeSwitcher()
  if (it.kind === 'room') actions.selectRoom(it.id)
  else actions.selectDM(it.id)
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    close()
    return
  }
  if (!items.value.length) return
  if (e.key === 'ArrowDown') {
    e.preventDefault()
    activeIdx.value = (activeIdx.value + 1) % items.value.length
  } else if (e.key === 'ArrowUp') {
    e.preventDefault()
    activeIdx.value = (activeIdx.value - 1 + items.value.length) % items.value.length
  } else if (e.key === 'Enter') {
    e.preventDefault()
    pick(items.value[activeIdx.value] ?? items.value[0])
  }
}

function onWinKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    close()
  }
}

onMounted(() => {
  window.addEventListener('keydown', onWinKeydown, true)
  void nextTick(() => inputRef.value?.focus())
})
onUnmounted(() => {
  window.removeEventListener('keydown', onWinKeydown, true)
})
</script>

<template>
  <div class="cm-modal-back cm-switcher-bg" role="dialog" aria-modal="true" aria-label="Jump to channel" @click.self="close" @keydown="onKeydown">
    <div class="cm-modal cm-switcher-modal">
      <div class="cm-modal-head">
        <span>Jump to channel</span>
        <button type="button" class="cm-notice-dismiss" aria-label="Close switcher" @click="close">✕</button>
      </div>
      <input
        ref="inputRef"
        v-model="filter"
        type="search"
        class="cm-field cm-switcher-input"
        placeholder="Type a channel or person name..."
        aria-label="Filter channels"
        autocomplete="off"
      />
      <div class="cm-switcher-list" role="listbox" aria-label="Matching channels">
        <button
          v-for="(it, idx) in items"
          :key="`${it.kind}:${it.id}`"
          type="button"
          class="cm-switcher-item"
          :class="{ active: idx === activeIdx }"
          role="option"
          :aria-selected="idx === activeIdx"
          @mouseenter="activeIdx = idx"
          @click="pick(it)"
        >
          <span class="ico">{{ it.icon }}</span>
          <span class="cm-switcher-lbl">{{ it.label }}</span>
          <span class="pmeta">{{ it.sub }}</span>
        </button>
        <p v-if="!items.length" class="cm-hint" style="padding:10px 4px">No matching channels.</p>
      </div>
    </div>
  </div>
</template>
