<script setup lang="ts">
import { ref, reactive, computed, watch, onMounted, onBeforeUnmount } from 'vue'
import { useScripturePanel } from '../composables/useScripturePanel'

// Movable bridge panel that iframes a passage live from churchofjesuschrist.org
// — no scripture text is hosted here (copyright). Opens when a chat message's
// churchofjesuschrist.org link is clicked. Draggable by its header; multiple
// references stack as switchable tabs.

const { state, close, selectTab, closeTab, minimize, expand } = useScripturePanel()

const panel = ref<HTMLElement | null>(null)
const pos = ref<{ left: number; top: number } | null>(null)
const loaded = reactive<Record<number, boolean>>({})

const activeTab = computed(
  () => state.tabs.find((t) => t.id === state.activeId) ?? null,
)

watch(
  () => state.visible,
  (visible) => {
    if (!visible || pos.value) return
    pos.value = { left: Math.max(16, window.innerWidth - 480 - 36), top: 72 }
  },
)

// --- Drag by the header ---
let dragDX = 0
let dragDY = 0

function onDragMove(e: MouseEvent) {
  if (!pos.value) return
  pos.value = {
    left: Math.min(Math.max(8, e.clientX - dragDX), window.innerWidth - 90),
    top: Math.min(Math.max(8, e.clientY - dragDY), window.innerHeight - 60),
  }
}

function onDragEnd() {
  window.removeEventListener('mousemove', onDragMove)
  window.removeEventListener('mouseup', onDragEnd)
}

function startDrag(e: MouseEvent) {
  if (!pos.value) return
  dragDX = e.clientX - pos.value.left
  dragDY = e.clientY - pos.value.top
  window.addEventListener('mousemove', onDragMove)
  window.addEventListener('mouseup', onDragEnd)
}

function clampToViewport() {
  if (!pos.value) return
  pos.value = {
    left: Math.min(Math.max(8, pos.value.left), window.innerWidth - 90),
    top: Math.min(Math.max(8, pos.value.top), window.innerHeight - 60),
  }
}

onMounted(() => window.addEventListener('resize', clampToViewport))
onBeforeUnmount(() => {
  onDragEnd()
  window.removeEventListener('resize', clampToViewport)
})
</script>

<template>
  <!-- Pill: minimized, draggable, keeps the iframe + tabs alive. -->
  <div
    v-if="state.visible && state.minimized && activeTab"
    class="scripture-pill"
    :style="pos ? { left: pos.left + 'px', top: pos.top + 'px' } : undefined"
  >
    <div class="sp-pill-grip" @mousedown="startDrag" title="Drag to move"><span aria-hidden="true">≡</span></div>
    <button class="sp-pill-body" type="button" @click="expand" :title="`Expand — ${activeTab.reference}`">
      <span class="sp-pill-label">{{ activeTab.reference }}</span>
      <span v-if="state.tabs.length > 1" class="sp-pill-count">+{{ state.tabs.length - 1 }}</span>
    </button>
    <button class="sp-pill-close" type="button" @click="close" title="Close" aria-label="Close scripture panel">✕</button>
  </div>

  <!-- Full panel. -->
  <div
    v-else-if="state.visible && activeTab"
    ref="panel"
    class="scripture-panel"
    :style="pos ? { left: pos.left + 'px', top: pos.top + 'px' } : undefined"
  >
    <div class="sp-header" @mousedown="startDrag">
      <span class="sp-ref">{{ activeTab.reference }}</span>
      <button class="sp-minimize" type="button" @click="minimize" title="Minimize to pill" aria-label="Minimize panel">–</button>
      <button class="sp-close" type="button" @click="close" aria-label="Close panel">✕</button>
    </div>

    <div v-if="state.tabs.length > 1" class="sp-tabs">
      <div
        v-for="tab in state.tabs" :key="tab.id"
        class="sp-tab" :class="{ active: tab.id === state.activeId }"
        @click="selectTab(tab.id)"
      >
        <span class="sp-tab-label">{{ tab.reference }}</span>
        <button class="sp-tab-x" type="button" :aria-label="`Close ${tab.reference}`" @click.stop="closeTab(tab.id)">✕</button>
      </div>
    </div>

    <div class="sp-body">
      <div v-for="tab in state.tabs" :key="tab.id" v-show="tab.id === state.activeId" class="sp-frame">
        <div v-if="!loaded[tab.id]" class="sp-loading">Loading from churchofjesuschrist.org…</div>
        <iframe
          :src="tab.url" class="sp-iframe" :class="{ 'sp-iframe-hidden': !loaded[tab.id] }"
          sandbox="allow-same-origin allow-scripts allow-popups" referrerpolicy="no-referrer"
          :title="tab.reference" @load="loaded[tab.id] = true"
        />
      </div>
    </div>

    <a class="sp-link" :href="activeTab.url" target="_blank" rel="noopener noreferrer">Open on churchofjesuschrist.org ↗</a>
  </div>
</template>

<style scoped>
.scripture-panel {
  position: fixed; z-index: 60; width: 480px; max-width: calc(100vw - 24px);
  height: 600px; max-height: 84vh; display: flex; flex-direction: column;
  background: var(--ship-navy-surface); border: var(--ship-border);
  border-radius: var(--ship-radius-lg); box-shadow: var(--ship-shadow); overflow: hidden;
}
.sp-header {
  display: flex; align-items: center; justify-content: space-between; gap: 8px;
  padding: 6px 10px 6px 16px; min-height: 54px;
  background: var(--ship-navy-header); border-bottom: 1px solid rgba(212, 168, 83, 0.42);
  cursor: grab; user-select: none; flex: none;
}
.sp-header:active { cursor: grabbing; }
.sp-ref {
  font-size: var(--ship-text-title); font-weight: 800; color: var(--ship-gold-bright);
  text-transform: uppercase; letter-spacing: 0.05em; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 1;
}
.sp-minimize, .sp-close {
  background: var(--ship-navy-card); color: var(--ship-text-primary);
  border: var(--ship-border-subtle); min-width: var(--ship-touch-min); min-height: var(--ship-touch-min);
  border-radius: var(--ship-radius-sm); cursor: pointer; font-size: 16px; font-weight: 800; line-height: 1; flex: none;
}
.sp-minimize:hover { background: var(--ship-teal-fill); border-color: var(--ship-teal-light); }
.sp-close:hover { background: var(--ship-gold-fill); color: var(--ship-text-on-gold); border-color: var(--ship-gold-border-hi); }

.scripture-pill {
  position: fixed; z-index: 60; display: flex; align-items: stretch; min-height: var(--ship-touch-min);
  background: var(--ship-navy-surface); border: var(--ship-border); border-radius: var(--ship-radius-md);
  box-shadow: var(--ship-shadow); overflow: hidden; user-select: none;
}
.sp-pill-grip {
  display: flex; align-items: center; justify-content: center; width: 32px;
  background: var(--ship-navy-header); border-right: var(--ship-border-hair);
  color: var(--ship-gold-bright); cursor: grab; font-size: 18px; line-height: 1;
}
.sp-pill-grip:active { cursor: grabbing; }
.sp-pill-body {
  display: flex; align-items: center; gap: 8px; padding: 0 14px; border: none; background: transparent;
  color: var(--ship-text-primary); font: inherit; font-size: var(--ship-text-base); font-weight: 700;
  text-transform: uppercase; letter-spacing: 0.04em; cursor: pointer; max-width: 240px; min-height: var(--ship-touch-min);
}
.sp-pill-body:hover { background: var(--ship-navy-hover); color: var(--ship-gold-bright); }
.sp-pill-label { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.sp-pill-count {
  flex: none; padding: 2px 8px; border-radius: 999px; background: var(--ship-gold-fill);
  color: var(--ship-text-on-gold); font-size: 12px; font-weight: 800;
}
.sp-pill-close {
  border: none; background: transparent; color: var(--ship-text-secondary);
  min-width: var(--ship-touch-min); min-height: var(--ship-touch-min); cursor: pointer;
  font-size: 15px; font-weight: 800; line-height: 1; border-left: var(--ship-border-hair);
}
.sp-pill-close:hover { background: var(--ship-gold-fill); color: var(--ship-text-on-gold); }

.sp-tabs {
  display: flex; gap: 6px; padding: 6px 8px; background: var(--ship-navy-deep);
  border-bottom: var(--ship-border-hair); overflow-x: auto; flex: none;
}
.sp-tab {
  display: flex; align-items: center; gap: 6px; min-height: 36px; padding: 4px 8px 4px 10px;
  border-radius: var(--ship-radius-sm); background: var(--ship-navy-card); border: var(--ship-border-hair);
  color: var(--ship-text-secondary); font-size: var(--ship-text-base); font-weight: 700;
  white-space: nowrap; cursor: pointer; flex: none; max-width: 200px;
}
.sp-tab:hover { background: var(--ship-navy-hover); color: var(--ship-text-primary); }
.sp-tab.active { background: var(--ship-gold-fill); color: var(--ship-text-on-gold); border-color: var(--ship-gold-border-hi); }
.sp-tab-label { overflow: hidden; text-overflow: ellipsis; }
.sp-tab-x {
  border: none; background: rgba(9, 19, 34, 0.25); color: inherit; width: 22px; height: 22px; border-radius: 50%;
  cursor: pointer; font-size: 12px; font-weight: 800; line-height: 1; padding: 0; flex: none;
}
.sp-tab-x:hover { background: var(--ship-danger-fill); color: var(--ship-text-primary); }

.sp-body { flex: 1; min-height: 0; position: relative; background: #fff; }
.sp-frame { position: absolute; inset: 0; }
.sp-loading {
  position: absolute; inset: 0; display: flex; align-items: center; justify-content: center;
  background: var(--ship-navy-deep); color: var(--ship-text-secondary);
  font-family: var(--ship-font-mono); font-size: var(--ship-text-base); letter-spacing: 0.04em;
}
.sp-iframe { width: 100%; height: 100%; border: none; }
.sp-iframe-hidden { opacity: 0; }
.sp-link {
  display: flex; align-items: center; min-height: var(--ship-touch-min); padding: 8px 16px;
  background: var(--ship-navy-header); border-top: var(--ship-border-hair);
  font-size: var(--ship-text-base); font-weight: 700; color: var(--ship-teal-light); text-decoration: none; flex: none;
}
.sp-link:hover { color: var(--ship-gold-bright); text-decoration: underline; }
@media (max-width: 640px) {
  .scripture-panel { left: 10px !important; right: 10px; top: auto !important; bottom: 10px; width: auto; height: 74vh; }
  .sp-header { cursor: default; }
}
</style>
