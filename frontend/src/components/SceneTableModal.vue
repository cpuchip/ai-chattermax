<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { state, actions } from '../store'
import type { ApiError, Room, SceneStickyNote, SceneTableDetail } from '../api'

const props = defineProps<{
  room: Room
  tableId: string
  tableLabel: string
  isPhone: boolean
}>()

const emit = defineEmits<{
  (e: 'close'): void
}>()

const tableKey = computed(() => `${props.room.id}:${props.tableId}`)
const detail = computed<SceneTableDetail | null>(() => state.sceneTables[tableKey.value] ?? null)
const loading = computed(() => Boolean(state.sceneTableLoading[tableKey.value]))

const showHistory = ref(false)
const showAddPicker = ref(false)
const busy = ref(false)
const errMsg = ref('')
const infoMsg = ref('')

// Sticky note composer state
const noteText = ref('')
const quoteMode = ref(false)
const quoteMessageId = ref('')

// Inline edit state for a note
const editingNoteId = ref('')
const editingText = ref('')
const editingVersion = ref(0)

// Available items from this channel to place on the table by reference (never copied)
const roomPictures = computed(() => {
  const msgs = state.messages[props.room.id] ?? []
  const out: Array<{ id: string; title: string; url: string }> = []
  const seen = new Set<string>()
  for (let i = msgs.length - 1; i >= 0; i--) {
    const m = msgs[i]
    if (m.deletedAt || !m.attachments) continue
    for (const a of m.attachments) {
      if (a.kind !== 'image' || a.removedAt || seen.has(a.id)) continue
      seen.add(a.id)
      out.push({ id: a.id, title: a.name || 'Picture', url: a.url || `/api/files/${a.id}` })
    }
  }
  return out
})

const roomQuestions = computed(() => (state.cards[props.room.id] ?? []).slice())
const roomTasks = computed(() => (state.tasks[props.room.id] ?? []).filter((t) => !t.deleted))

const activeRefKeys = computed(() => {
  const set = new Set<string>()
  for (const it of detail.value?.items ?? []) {
    set.add(`${it.refKind}:${it.refId}`)
  }
  return set
})

const quotableMessages = computed(() => {
  const msgs = state.messages[props.room.id] ?? []
  return msgs
    .filter((m) => !m.deletedAt && !m.systemNotice && m.senderKind !== 'system' && m.body.trim().length > 0)
    .slice(-30)
    .reverse()
})

const historyCount = computed(() => {
  const h = detail.value?.history
  if (!h) return 0
  return h.items.length + h.notes.length
})

function changedByOther(n: SceneStickyNote): boolean {
  if (!n.editedAt || !n.editedByName) return false
  if (n.editedById) {
    return n.editedByKind !== n.saidByKind || n.editedById !== n.saidById
  }
  return n.editedByName !== n.saidByName
}

function formatShortTime(iso?: string): string {
  if (!iso) return ''
  try {
    return new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  } catch {
    return iso
  }
}

async function refresh() {
  errMsg.value = ''
  try {
    await actions.loadSceneTable(props.room.id, props.tableId)
  } catch (err) {
    errMsg.value = (err as Error).message || 'Could not load table'
  }
}

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    emit('close')
  }
}

onMounted(() => {
  window.addEventListener('keydown', onKeydown)
  void refresh()
})

onUnmounted(() => {
  window.removeEventListener('keydown', onKeydown)
})

watch(() => [props.room.id, props.tableId], () => {
  showHistory.value = false
  showAddPicker.value = false
  editingNoteId.value = ''
  noteText.value = ''
  quoteMode.value = false
  quoteMessageId.value = ''
  errMsg.value = ''
  infoMsg.value = ''
  void refresh()
})

async function addItem(refKind: 'picture' | 'question' | 'task', refId: string) {
  if (busy.value) return
  busy.value = true
  errMsg.value = ''
  infoMsg.value = ''
  try {
    await actions.addSceneTableItem(props.room.id, props.tableId, refKind, refId)
    infoMsg.value = 'Placed on table.'
    showAddPicker.value = false
  } catch (err) {
    errMsg.value = (err as ApiError).message || 'Could not place on table'
  } finally {
    busy.value = false
  }
}

async function takeOffItem(itemId: string) {
  if (busy.value) return
  busy.value = true
  errMsg.value = ''
  infoMsg.value = ''
  try {
    await actions.removeSceneTableItem(props.room.id, props.tableId, itemId)
    infoMsg.value = 'Taken off table (kept in history).'
  } catch (err) {
    errMsg.value = (err as ApiError).message || 'Could not take item off'
  } finally {
    busy.value = false
  }
}

async function submitNote() {
  const txt = noteText.value.trim()
  if (!txt || busy.value) return
  errMsg.value = ''
  infoMsg.value = ''

  const body: { text: string; saidByKind?: 'human' | 'persona'; saidById?: string; sourceMessage?: string } = {
    text: txt,
  }
  if (quoteMode.value) {
    const src = quotableMessages.value.find((m) => m.id === quoteMessageId.value)
    if (!src) {
      errMsg.value = 'Pick a message in this channel when attributing a note to someone else.'
      return
    }
    body.saidByKind = src.senderKind === 'persona' ? 'persona' : 'human'
    body.saidById = src.senderId
    body.sourceMessage = src.id
  }

  busy.value = true
  try {
    await actions.createSceneStickyNote(props.room.id, props.tableId, body)
    noteText.value = ''
    quoteMode.value = false
    quoteMessageId.value = ''
    infoMsg.value = 'Sticky note added.'
  } catch (err) {
    errMsg.value = (err as ApiError).message || 'Could not add sticky note'
  } finally {
    busy.value = false
  }
}

async function confirmNote(n: SceneStickyNote) {
  if (busy.value) return
  busy.value = true
  errMsg.value = ''
  infoMsg.value = ''
  try {
    await actions.confirmSceneStickyNote(props.room.id, props.tableId, n.id, n.version)
    infoMsg.value = 'Note confirmed.'
  } catch (err) {
    const apiErr = err as ApiError
    if (apiErr.status === 409) {
      errMsg.value = 'This note changed while you were looking. Review the updated text and tap Confirm again.'
    } else {
      errMsg.value = apiErr.message || 'Could not confirm note'
    }
  } finally {
    busy.value = false
  }
}

function startEdit(n: SceneStickyNote) {
  editingNoteId.value = n.id
  editingText.value = n.text
  editingVersion.value = n.version
  errMsg.value = ''
  infoMsg.value = ''
}

function cancelEdit() {
  editingNoteId.value = ''
  editingText.value = ''
  editingVersion.value = 0
}

async function saveEdit(n: SceneStickyNote) {
  const txt = editingText.value.trim()
  if (!txt || busy.value) return
  busy.value = true
  errMsg.value = ''
  infoMsg.value = ''
  try {
    await actions.updateSceneStickyNote(props.room.id, props.tableId, n.id, txt, editingVersion.value)
    cancelEdit()
    infoMsg.value = 'Note updated.'
  } catch (err) {
    const apiErr = err as ApiError
    if (apiErr.status === 409) {
      errMsg.value = 'This note changed meanwhile. Review the new text before saving again.'
      cancelEdit()
    } else {
      errMsg.value = apiErr.message || 'Could not update note'
    }
  } finally {
    busy.value = false
  }
}

async function takeOffNote(noteId: string) {
  if (busy.value) return
  busy.value = true
  errMsg.value = ''
  infoMsg.value = ''
  try {
    await actions.removeSceneStickyNote(props.room.id, props.tableId, noteId)
    if (editingNoteId.value === noteId) cancelEdit()
    infoMsg.value = 'Note taken off (kept in history).'
  } catch (err) {
    errMsg.value = (err as ApiError).message || 'Could not take note off'
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div
    class="cm-table-backdrop"
    :class="{ 'is-phone': isPhone }"
    data-testid="scene-table-modal"
    @click.self="emit('close')"
  >
    <div
      class="cm-table-sheet"
      :class="{ 'is-phone': isPhone }"
      role="dialog"
      aria-modal="true"
      :aria-label="`${tableLabel} table`"
    >
      <header class="cm-table-head">
        <div class="cm-table-head-title">
          <h3>{{ detail?.table.name || tableLabel }}</h3>
          <span v-if="detail" class="cm-table-counts">
            {{ detail.items.length }} {{ detail.items.length === 1 ? 'item' : 'items' }} ·
            {{ detail.notes.length }} {{ detail.notes.length === 1 ? 'note' : 'notes' }}
          </span>
        </div>
        <div class="cm-table-head-acts">
          <button
            type="button"
            class="cm-scene-btn"
            data-testid="table-history-toggle"
            @click="showHistory = !showHistory"
          >{{ showHistory ? 'Back to table' : `History (${historyCount})` }}</button>
          <button
            type="button"
            class="cm-scene-btn"
            data-testid="table-close-btn"
            @click="emit('close')"
          >Close</button>
        </div>
      </header>

      <div v-if="errMsg || infoMsg" class="cm-table-banners" role="status" aria-live="polite">
        <p v-if="errMsg" class="cm-scene-alert danger" role="alert" data-testid="table-error">{{ errMsg }}</p>
        <p v-if="infoMsg" class="cm-scene-alert" data-testid="table-info">{{ infoMsg }}</p>
      </div>

      <div v-if="loading && !detail" class="cm-table-loading">Loading table…</div>

      <div v-else-if="showHistory" class="cm-table-body" data-testid="table-history-view">
        <section class="cm-table-sec">
          <h4>Taken-off items ({{ detail?.history.items.length ?? 0 }})</h4>
          <p v-if="!detail?.history.items.length" class="cm-scene-muted">No items have been taken off this table.</p>
          <ul v-else class="cm-table-list">
            <li v-for="it in detail!.history.items" :key="it.id" class="cm-table-card is-history">
              <div class="cm-table-card-main">
                <span class="cm-table-badge">{{ it.refKind }}</span>
                <strong>{{ it.missing ? (it.missingText || 'No longer there') : (it.title || it.refId) }}</strong>
              </div>
              <div class="cm-table-meta">
                Placed by {{ it.addedByName }} · taken off by {{ it.removedByName || 'someone' }} at {{ formatShortTime(it.removedAt) }}
              </div>
            </li>
          </ul>
        </section>

        <section class="cm-table-sec">
          <h4>Taken-off sticky notes ({{ detail?.history.notes.length ?? 0 }})</h4>
          <p v-if="!detail?.history.notes.length" class="cm-scene-muted">No sticky notes have been taken off this table.</p>
          <ul v-else class="cm-table-list">
            <li v-for="n in detail!.history.notes" :key="n.id" class="cm-table-card is-history">
              <p class="cm-sticky-text">{{ n.text }}</p>
              <div class="cm-table-meta">
                <template v-if="changedByOther(n)">
                  First said by {{ n.saidByName }} · changed by {{ n.editedByName }}
                </template>
                <template v-else>
                  Written by {{ n.writtenByName }}
                </template>
                · taken off by {{ n.removedByName || 'someone' }} at {{ formatShortTime(n.removedAt) }}
              </div>
              <div v-if="n.sourceStatus === 'edited'" class="cm-sticky-src-warn" data-testid="sticky-src-status">
                Source message was edited<template v-if="n.sourceExcerpt">: “{{ n.sourceExcerpt }}”</template>
              </div>
              <div v-else-if="n.sourceStatus === 'deleted'" class="cm-sticky-src-warn danger" data-testid="sticky-src-status">
                Source message was deleted
              </div>
              <div v-else-if="n.sourceStatus === 'ok' && n.sourceExcerpt" class="cm-sticky-src-ok" data-testid="sticky-src-status">
                Source: “{{ n.sourceExcerpt }}”
              </div>
            </li>
          </ul>
        </section>
      </div>

      <div v-else class="cm-table-body">
        <!-- Things on this table (by reference) -->
        <section class="cm-table-sec">
          <div class="cm-table-sec-head">
            <h4>On this table ({{ detail?.items.length ?? 0 }})</h4>
            <button
              type="button"
              class="cm-scene-btn"
              data-testid="table-add-item-toggle"
              :disabled="busy"
              @click="showAddPicker = !showAddPicker"
            >{{ showAddPicker ? 'Cancel' : 'Put on table' }}</button>
          </div>

          <div v-if="showAddPicker" class="cm-table-picker" data-testid="table-add-picker">
            <p class="cm-scene-muted">Pick a picture, question, or task already in #{{ room.name }} (referenced, never copied):</p>

            <div v-if="roomPictures.length" class="cm-table-pick-group">
              <span class="cm-table-pick-label">Pictures</span>
              <div class="cm-table-pick-btns">
                <button
                  v-for="pic in roomPictures"
                  :key="'p-' + pic.id"
                  type="button"
                  class="cm-scene-list-btn"
                  :data-testid="'pick-picture-' + pic.id"
                  :disabled="busy || activeRefKeys.has('picture:' + pic.id)"
                  @click="addItem('picture', pic.id)"
                >
                  <span>{{ pic.title }}</span>
                  <small v-if="activeRefKeys.has('picture:' + pic.id)">On table</small>
                </button>
              </div>
            </div>

            <div v-if="roomQuestions.length" class="cm-table-pick-group">
              <span class="cm-table-pick-label">Questions</span>
              <div class="cm-table-pick-btns">
                <button
                  v-for="c in roomQuestions"
                  :key="'q-' + c.id"
                  type="button"
                  class="cm-scene-list-btn"
                  :data-testid="'pick-question-' + c.id"
                  :disabled="busy || activeRefKeys.has('question:' + c.id)"
                  @click="addItem('question', c.id)"
                >
                  <span>{{ c.title }}</span>
                  <small>{{ activeRefKeys.has('question:' + c.id) ? 'On table' : c.state }}</small>
                </button>
              </div>
            </div>

            <div v-if="roomTasks.length" class="cm-table-pick-group">
              <span class="cm-table-pick-label">Tasks</span>
              <div class="cm-table-pick-btns">
                <button
                  v-for="t in roomTasks"
                  :key="'t-' + t.id"
                  type="button"
                  class="cm-scene-list-btn"
                  :data-testid="'pick-task-' + t.id"
                  :disabled="busy || activeRefKeys.has('task:' + t.id)"
                  @click="addItem('task', t.id)"
                >
                  <span>{{ t.title }}</span>
                  <small>{{ activeRefKeys.has('task:' + t.id) ? 'On table' : t.state }}</small>
                </button>
              </div>
            </div>

            <p v-if="!roomPictures.length && !roomQuestions.length && !roomTasks.length" class="cm-scene-muted">
              No pictures, questions, or tasks in #{{ room.name }} yet.
            </p>
          </div>

          <p v-if="!detail?.items.length" class="cm-scene-muted">Nothing laid on this table yet.</p>
          <ul v-else class="cm-table-list">
            <li
              v-for="it in detail!.items"
              :key="it.id"
              class="cm-table-card"
              :class="{ 'is-missing': it.missing }"
              :data-testid="'table-item-' + it.id"
            >
              <div class="cm-table-card-row">
                <div class="cm-table-card-main">
                  <span class="cm-table-badge">{{ it.refKind }}</span>
                  <template v-if="it.missing">
                    <span class="cm-table-missing">{{ it.missingText || 'No longer there' }}</span>
                  </template>
                  <template v-else>
                    <img v-if="it.refKind === 'picture' && it.fileUrl" :src="it.fileUrl" :alt="it.title || 'Picture'" class="cm-table-thumb" />
                    <strong>{{ it.title || it.refId }}</strong>
                    <span v-if="it.refKind === 'picture' && it.pictureNoteCount" class="cm-table-sub">
                      {{ it.pictureNoteCount }} {{ it.pictureNoteCount === 1 ? 'note' : 'notes' }}
                    </span>
                    <span v-if="it.cardState" class="cm-table-sub">{{ it.cardState }}</span>
                    <span v-if="it.taskState" class="cm-table-sub">{{ it.taskState }}</span>
                    <span v-if="it.stuckReason" class="cm-table-sub danger">Stuck: {{ it.stuckReason }}</span>
                  </template>
                </div>
                <button
                  type="button"
                  class="cm-scene-btn"
                  :data-testid="'table-item-remove-' + it.id"
                  :disabled="busy"
                  @click="takeOffItem(it.id)"
                >Take off</button>
              </div>
              <div class="cm-table-meta">Laid down by {{ it.addedByName }} · {{ formatShortTime(it.addedAt) }}</div>
            </li>
          </ul>
        </section>

        <!-- Sticky notes -->
        <section class="cm-table-sec">
          <h4>Sticky notes ({{ detail?.notes.length ?? 0 }})</h4>

          <form class="cm-sticky-form" @submit.prevent="submitNote">
            <textarea
              v-model="noteText"
              class="cm-sticky-ta"
              rows="2"
              maxlength="500"
              placeholder="Write a sticky note (wakes nobody)…"
              aria-label="Write a sticky note"
              data-testid="sticky-note-input"
            />
            <div class="cm-sticky-form-row">
              <label class="cm-sticky-quote-toggle">
                <input v-model="quoteMode" type="checkbox" data-testid="sticky-quote-toggle" />
                <span>Said by someone else</span>
              </label>
              <button
                type="submit"
                class="cm-scene-btn primary"
                data-testid="sticky-note-submit"
                :disabled="busy || !noteText.trim()"
              >Add note</button>
            </div>
            <div v-if="quoteMode" class="cm-sticky-quote-pick">
              <select v-model="quoteMessageId" class="cm-sticky-select" aria-label="Source message" data-testid="sticky-source-select">
                <option value="">Choose a message in #{{ room.name }}…</option>
                <option v-for="m in quotableMessages" :key="m.id" :value="m.id">
                  {{ m.sender }}: {{ m.body.slice(0, 80) }}
                </option>
              </select>
            </div>
          </form>

          <p v-if="!detail?.notes.length" class="cm-scene-muted">No sticky notes on this table yet.</p>
          <ul v-else class="cm-table-list">
            <li
              v-for="n in detail!.notes"
              :key="n.id"
              class="cm-sticky-card"
              :class="{ 'is-faint': n.state === 'faint', 'is-firm': n.state === 'firm' }"
              :data-testid="'sticky-note-' + n.id"
            >
              <div class="cm-sticky-head">
                <span class="cm-sticky-state" :class="n.state">
                  {{ n.state === 'faint' ? 'Faint · tap Confirm to make firm' : 'Firm' }}
                </span>
                <span v-if="n.editedAt" class="cm-sticky-changed" data-testid="sticky-changed-badge">
                  {{ n.editedByName ? `changed by ${n.editedByName}` : 'changed' }}
                </span>
              </div>

              <div v-if="editingNoteId === n.id" class="cm-sticky-edit">
                <textarea
                  v-model="editingText"
                  class="cm-sticky-ta"
                  rows="2"
                  maxlength="500"
                  aria-label="Edit sticky note"
                  data-testid="sticky-edit-input"
                />
                <div class="cm-sticky-acts">
                  <button type="button" class="cm-scene-btn" data-testid="sticky-edit-cancel" :disabled="busy" @click="cancelEdit">Cancel</button>
                  <button type="button" class="cm-scene-btn primary" data-testid="sticky-edit-save" :disabled="busy || !editingText.trim()" @click="saveEdit(n)">Save</button>
                </div>
              </div>
              <p v-else class="cm-sticky-text">{{ n.text }}</p>

              <div class="cm-table-meta">
                <template v-if="changedByOther(n)">
                  First said by <strong>{{ n.saidByName }}</strong>
                  <template v-if="n.saidById !== n.writtenById"> · written by {{ n.writtenByName }}</template>
                  · changed by <strong>{{ n.editedByName }}</strong>
                </template>
                <template v-else-if="n.saidById !== n.writtenById">
                  Said by <strong>{{ n.saidByName }}</strong> · written by {{ n.writtenByName }}
                </template>
                <template v-else>
                  By <strong>{{ n.writtenByName }}</strong>
                </template>
                <template v-if="n.state === 'firm' && n.tappedBy"> · confirmed by {{ n.tappedBy }}</template>
                · {{ formatShortTime(n.at) }}
              </div>

              <div v-if="n.sourceStatus === 'edited'" class="cm-sticky-src-warn" data-testid="sticky-src-status">
                Source message was edited<template v-if="n.sourceExcerpt">: “{{ n.sourceExcerpt }}”</template>
              </div>
              <div v-else-if="n.sourceStatus === 'deleted'" class="cm-sticky-src-warn danger" data-testid="sticky-src-status">
                Source message was deleted
              </div>
              <div v-else-if="n.sourceStatus === 'ok' && n.sourceExcerpt" class="cm-sticky-src-ok" data-testid="sticky-src-status">
                Source: “{{ n.sourceExcerpt }}”
              </div>

              <div v-if="editingNoteId !== n.id" class="cm-sticky-acts">
                <button
                  v-if="n.state === 'faint'"
                  type="button"
                  class="cm-scene-btn primary"
                  :data-testid="'sticky-confirm-' + n.id"
                  :disabled="busy"
                  @click="confirmNote(n)"
                >Confirm</button>
                <button
                  type="button"
                  class="cm-scene-btn"
                  :data-testid="'sticky-edit-' + n.id"
                  :disabled="busy"
                  @click="startEdit(n)"
                >Edit</button>
                <button
                  type="button"
                  class="cm-scene-btn"
                  :data-testid="'sticky-remove-' + n.id"
                  :disabled="busy"
                  @click="takeOffNote(n.id)"
                >Take off</button>
              </div>
            </li>
          </ul>
        </section>
      </div>
    </div>
  </div>
</template>
