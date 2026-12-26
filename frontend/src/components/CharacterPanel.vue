<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useCharacterPanel } from '../composables/useCharacterPanel'
import type { DndCharacter } from '../api'

// DH-4: the /char sheet panel — movable bridge panel pointed at a dnd-tools
// character. View by default; Edit unlocks the fields the table actually
// touches mid-session (HP, AC, speed, abilities, conditions, notes).

const { state, close, save, setEditing } = useCharacterPanel()

const panel = ref<HTMLElement | null>(null)
const pos = ref<{ left: number; top: number } | null>(null)

watch(
  () => state.visible,
  (visible) => {
    if (!visible || pos.value) return
    pos.value = { left: Math.max(16, window.innerWidth - 440 - 36), top: 80 }
  },
)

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

const ABILITIES = ['str', 'dex', 'con', 'int', 'wis', 'cha']
const mod = (score: number) => {
  const m = Math.floor((score - 10) / 2)
  return m >= 0 ? `+${m}` : `${m}`
}

const c = computed(() => state.character)

// Edit buffer — only the fields we let the panel change.
const edit = reactive({
  hp_current: 0, hp_max: 0, ac: 10, speed: 30,
  alignment: '', notes: '', conditions: '',
  abilities: {} as Record<string, number>,
})
watch(
  () => state.editing,
  (on) => {
    if (!on || !c.value) return
    edit.hp_current = c.value.hp_current
    edit.hp_max = c.value.hp_max
    edit.ac = c.value.ac
    edit.speed = c.value.speed
    edit.alignment = c.value.alignment
    edit.notes = c.value.notes
    edit.conditions = (c.value.conditions ?? []).join(', ')
    edit.abilities = { ...c.value.abilities }
  },
)

function submit() {
  const patch: Partial<DndCharacter> = {
    hp_current: Number(edit.hp_current), hp_max: Number(edit.hp_max),
    ac: Number(edit.ac), speed: Number(edit.speed),
    alignment: edit.alignment, notes: edit.notes,
    conditions: edit.conditions.split(',').map((s) => s.trim()).filter(Boolean),
    abilities: Object.fromEntries(Object.entries(edit.abilities).map(([k, v]) => [k, Number(v)])),
  }
  save(patch)
}

const slotLevels = computed(() =>
  Object.entries(c.value?.spell_slots ?? {}).sort(([a], [b]) => Number(a) - Number(b)),
)
</script>

<template>
  <div
    v-if="state.visible"
    ref="panel"
    class="char-panel"
    :style="pos ? { left: pos.left + 'px', top: pos.top + 'px' } : undefined"
  >
    <div class="cp-head" @mousedown="startDrag">
      <span class="cp-grip" aria-hidden="true">≡</span>
      <span class="cp-title">
        {{ c ? c.name : 'Character' }}
        <span v-if="c" class="cp-sub">{{ [c.species, c.class && `${c.class} ${c.level}`].filter(Boolean).join(' · ') }}</span>
      </span>
      <button v-if="c && !state.editing" type="button" class="cp-btn" @click="setEditing(true)" title="Edit sheet" aria-label="Edit sheet">✎</button>
      <button v-if="state.editing" type="button" class="cp-btn" @click="setEditing(false)" title="Cancel" aria-label="Cancel edit">↩</button>
      <button type="button" class="cp-btn" @click="close" title="Close" aria-label="Close character panel">✕</button>
    </div>

    <div class="cp-body">
      <p v-if="state.loading" class="cp-dim">loading sheet…</p>
      <p v-else-if="state.error" class="cp-error" role="alert">{{ state.error }}</p>

      <template v-else-if="c && !state.editing">
        <div class="cp-vitals">
          <span class="cp-hp" :class="{ low: c.hp_current * 3 <= c.hp_max }">❤ {{ c.hp_current }}/{{ c.hp_max }}</span>
          <span>🛡 AC {{ c.ac }}</span>
          <span>👟 {{ c.speed }} ft</span>
          <span>✨ XP {{ c.xp }}</span>
        </div>
        <div v-if="c.conditions?.length" class="cp-conditions">
          <span v-for="cond in c.conditions" :key="cond" class="cp-chip">{{ cond }}</span>
        </div>

        <div class="cp-abilities">
          <div v-for="a in ABILITIES" :key="a" class="cp-ab">
            <div class="cp-ab-key">{{ a.toUpperCase() }}</div>
            <div class="cp-ab-score">{{ c.abilities?.[a] ?? 10 }}</div>
            <div class="cp-ab-mod">{{ mod(c.abilities?.[a] ?? 10) }}</div>
          </div>
        </div>

        <div v-if="c.skills?.length" class="cp-row"><b>Skills:</b> {{ c.skills.join(', ').replaceAll('_', ' ') }}</div>
        <div v-if="c.saves?.length" class="cp-row"><b>Saves:</b> {{ c.saves.map((s) => s.toUpperCase()).join(', ') }}</div>

        <template v-if="c.attacks?.length">
          <div class="cp-sect">Attacks</div>
          <div v-for="a in c.attacks" :key="a.name" class="cp-row">
            ⚔️ <b>{{ a.name }}</b> — {{ a.damage }}<template v-if="a.damage_type"> {{ a.damage_type }}</template>
            <span v-if="a.range" class="cp-dim"> (range {{ a.range }})</span>
          </div>
        </template>

        <template v-if="c.spells?.length || slotLevels.length">
          <div class="cp-sect">Spells</div>
          <div v-if="slotLevels.length" class="cp-row cp-dim">
            Slots: <span v-for="[lvl, n] in slotLevels" :key="lvl" class="cp-chip">L{{ lvl }} ×{{ n }}</span>
          </div>
          <div v-for="sp in c.spells" :key="sp.name" class="cp-row">
            ✨ {{ sp.name }} <span class="cp-dim">{{ sp.level > 0 ? `L${sp.level}` : 'cantrip' }}</span>
          </div>
        </template>

        <template v-if="c.inventory?.length">
          <div class="cp-sect">Inventory</div>
          <div v-for="it in c.inventory" :key="it.name" class="cp-row">
            {{ it.name }}<span v-if="it.qty > 1"> ×{{ it.qty }}</span>
            <span v-if="it.notes" class="cp-dim"> — {{ it.notes }}</span>
          </div>
        </template>

        <template v-if="c.features?.length">
          <div class="cp-sect">Features</div>
          <div class="cp-row">{{ c.features.join('; ') }}</div>
        </template>

        <template v-if="c.notes">
          <div class="cp-sect">Notes</div>
          <div class="cp-row cp-notes">{{ c.notes }}</div>
        </template>

        <div class="cp-row cp-dim cp-meta">{{ c.campaign }} · played by {{ c.player || '—' }}</div>
      </template>

      <template v-else-if="c && state.editing">
        <div class="cp-editgrid">
          <label>HP <input v-model.number="edit.hp_current" type="number" /></label>
          <label>Max <input v-model.number="edit.hp_max" type="number" /></label>
          <label>AC <input v-model.number="edit.ac" type="number" /></label>
          <label>Speed <input v-model.number="edit.speed" type="number" /></label>
        </div>
        <div class="cp-abilities">
          <div v-for="a in ABILITIES" :key="a" class="cp-ab">
            <div class="cp-ab-key">{{ a.toUpperCase() }}</div>
            <input v-model.number="edit.abilities[a]" type="number" class="cp-ab-edit" />
          </div>
        </div>
        <label class="cp-editrow">Alignment <input v-model="edit.alignment" /></label>
        <label class="cp-editrow">Conditions <input v-model="edit.conditions" placeholder="poisoned, prone" /></label>
        <label class="cp-editrow">Notes <textarea v-model="edit.notes" rows="4" /></label>
        <p v-if="state.error" class="cp-error" role="alert">{{ state.error }}</p>
        <div class="cp-actions">
          <button type="button" class="cp-save" @click="submit">Save</button>
          <button type="button" class="cp-cancel" @click="setEditing(false)">Cancel</button>
        </div>
      </template>
    </div>
  </div>
</template>

<style scoped>
.char-panel {
  position: fixed; z-index: 60; width: 440px; max-width: calc(100vw - 16px);
  max-height: min(76vh, 660px); display: flex; flex-direction: column;
  background: var(--ship-navy-surface); border: var(--ship-border);
  border-radius: var(--ship-radius-lg); box-shadow: var(--ship-shadow);
  color: var(--ship-text-primary); font-size: var(--ship-text-base); overflow: hidden;
}
.cp-head {
  display: flex; align-items: center; gap: 8px; padding: 6px 10px 6px 14px; min-height: 54px;
  background: var(--ship-navy-header); border-bottom: 1px solid rgba(212, 168, 83, 0.42);
  color: var(--ship-gold-bright); cursor: grab; user-select: none; font-weight: 800;
}
.cp-grip { color: var(--ship-gold); font-size: 18px; }
.cp-title { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: var(--ship-text-title); }
.cp-sub { font-weight: 600; color: var(--ship-teal-light); margin-left: 6px; font-size: var(--ship-text-base); }
.cp-btn {
  background: var(--ship-navy-card); border: var(--ship-border-subtle); border-radius: var(--ship-radius-sm);
  min-width: var(--ship-touch-min); min-height: var(--ship-touch-min); cursor: pointer;
  color: var(--ship-text-primary); font-size: 16px; font-weight: 800;
}
.cp-btn:hover { background: var(--ship-navy-hover); border-color: var(--ship-gold-border-hi); }
.cp-body { overflow-y: auto; padding: 14px 16px 16px; }
.cp-vitals { display: flex; gap: 14px; flex-wrap: wrap; font-weight: 700; margin-bottom: 8px; color: var(--ship-text-primary); }
.cp-hp.low { color: var(--ship-danger); }
.cp-conditions { margin-bottom: 8px; }
.cp-chip {
  display: inline-block; background: rgba(56, 178, 172, 0.16); border: 1px solid rgba(94, 234, 212, 0.45);
  color: var(--ship-teal-light); border-radius: 999px; padding: 2px 10px; margin: 0 4px 4px 0; font-size: var(--ship-text-base);
}
.cp-abilities { display: grid; grid-template-columns: repeat(6, 1fr); gap: 6px; margin: 10px 0; }
.cp-ab { text-align: center; background: var(--ship-navy-card); border: var(--ship-border-hair); border-radius: var(--ship-radius-sm); padding: 6px 2px; }
.cp-ab-key { font-size: 12px; font-weight: 800; color: var(--ship-gold); }
.cp-ab-score { font-weight: 800; font-size: 16px; color: var(--ship-text-primary); }
.cp-ab-mod { font-size: 13px; color: var(--ship-teal-light); font-weight: 700; }
.cp-ab-edit {
  width: 100%; min-height: 36px; text-align: center; background: var(--ship-navy-deep);
  border: var(--ship-border-subtle); border-radius: 6px; color: var(--ship-text-primary); padding: 4px 0; font: inherit;
}
.cp-sect {
  margin: 12px 0 4px; font-size: var(--ship-text-base); font-weight: 800; letter-spacing: 0.06em;
  text-transform: uppercase; color: var(--ship-gold-bright); border-bottom: var(--ship-border-hair); padding-bottom: 2px;
}
.cp-row { margin: 4px 0; line-height: 1.45; }
.cp-dim { color: var(--ship-text-secondary); }
.cp-notes { white-space: pre-wrap; }
.cp-meta { margin-top: 12px; font-size: 13px; color: var(--ship-text-muted); }
.cp-error { color: var(--ship-danger); font-weight: 600; }
.cp-editgrid { display: grid; grid-template-columns: repeat(4, 1fr); gap: 8px; margin-bottom: 6px; }
.cp-editgrid label, .cp-editrow {
  display: flex; flex-direction: column; gap: 4px; font-size: var(--ship-text-base); font-weight: 700; color: var(--ship-gold-bright);
}
.cp-editrow { margin: 8px 0; }
.cp-editgrid input, .cp-editrow input, .cp-editrow textarea {
  min-height: var(--ship-touch-min); background: var(--ship-navy-deep); border: var(--ship-border-subtle);
  border-radius: var(--ship-radius-sm); color: var(--ship-text-primary); padding: 8px 10px; font: inherit; font-weight: 400;
}
.cp-actions { display: flex; gap: 10px; margin-top: 12px; }
.cp-save {
  min-height: var(--ship-touch-min); background: var(--ship-gold-fill); color: var(--ship-text-on-gold);
  border: 1.5px solid var(--ship-gold-border-hi); border-radius: var(--ship-radius-sm);
  padding: 8px 18px; font-weight: 800; text-transform: uppercase; letter-spacing: 0.04em; cursor: pointer;
}
.cp-save:hover { background: var(--ship-gold-bright); }
.cp-cancel {
  min-height: var(--ship-touch-min); background: var(--ship-teal-fill); color: var(--ship-text-primary);
  border: 1.5px solid var(--ship-teal-light); border-radius: var(--ship-radius-sm);
  padding: 8px 16px; font-weight: 700; cursor: pointer;
}
.cp-cancel:hover { background: #238390; }
@media (max-width: 640px) {
  .char-panel { left: 8px !important; right: 8px; width: auto; }
  .cp-head { cursor: default; }
}
</style>
