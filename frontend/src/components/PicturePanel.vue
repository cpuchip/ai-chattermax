<script setup lang="ts">
import { ref, computed, watch, nextTick, onMounted, onUnmounted } from 'vue'
import { state, actions } from '../store'

const pic = computed(() => state.activePicture)
const notes = computed(() => {
  const id = pic.value?.attachment.id
  return id ? (state.pictureNotes[id] ?? []) : []
})
const removed = computed(() => Boolean(pic.value?.attachment.removedAt))

const draftSpot = ref<{ xPct: number; yPct: number } | null>(null)
const draftBody = ref('')
const posting = ref(false)
const postError = ref('')
const selectedNoteId = ref(pic.value?.selectNoteId || '')
const noteInputRef = ref<HTMLTextAreaElement | null>(null)

watch(
  () => [pic.value?.attachment.id, pic.value?.selectNoteId] as const,
  ([attId, sel], [prevAttId]) => {
    if (attId !== prevAttId) {
      draftSpot.value = null
      draftBody.value = ''
      postError.value = ''
    }
    selectedNoteId.value = sel || ''
  },
)

watch(removed, (isRemoved) => {
  if (isRemoved) {
    draftSpot.value = null
    draftBody.value = ''
  }
})

function clampPct(v: number): number {
  return Math.round(Math.min(100, Math.max(0, v)) * 10) / 10
}

function onImageClick(e: MouseEvent) {
  if (!pic.value || removed.value) return
  const img = e.currentTarget as HTMLImageElement | null
  if (!img) return
  const rect = img.getBoundingClientRect()
  if (rect.width <= 0 || rect.height <= 0) return
  const xPct = clampPct(((e.clientX - rect.left) / rect.width) * 100)
  const yPct = clampPct(((e.clientY - rect.top) / rect.height) * 100)
  draftSpot.value = { xPct, yPct }
  postError.value = ''
  nextTick(() => noteInputRef.value?.focus())
}

function cancelDraft() {
  draftSpot.value = null
  draftBody.value = ''
  postError.value = ''
}

async function submitNote() {
  if (!pic.value || !draftSpot.value || posting.value || removed.value) return
  const body = draftBody.value.trim()
  if (!body) return
  posting.value = true
  postError.value = ''
  try {
    const created = await actions.addPictureNote(
      pic.value.roomId,
      pic.value.attachment.id,
      draftSpot.value.xPct,
      draftSpot.value.yPct,
      body,
    )
    selectedNoteId.value = created.id
    draftSpot.value = null
    draftBody.value = ''
  } catch (e: unknown) {
    postError.value = e instanceof Error ? e.message : 'Could not save note.'
  } finally {
    posting.value = false
  }
}

function onNoteKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    cancelDraft()
    return
  }
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
    e.preventDefault()
    void submitNote()
  }
}

function onDocKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && pic.value) {
    if (draftSpot.value) {
      cancelDraft()
    } else {
      actions.closePicture()
    }
  }
}

function jumpToMessage(messageId: string) {
  if (window.innerWidth < 1024) actions.closePicture()
  nextTick(() => {
    const el = document.querySelector(`[data-msg-id="${CSS.escape(messageId)}"]`) as HTMLElement | null
    if (!el) return
    el.scrollIntoView({ behavior: 'smooth', block: 'center' })
    el.classList.add('cm-flash')
    setTimeout(() => el.classList.remove('cm-flash'), 1200)
  })
}

onMounted(() => document.addEventListener('keydown', onDocKeydown))
onUnmounted(() => document.removeEventListener('keydown', onDocKeydown))
</script>

<template>
  <aside
    v-if="pic"
    class="cm-pic-panel"
    role="region"
    :aria-label="pic.attachment.name || 'Picture'"
  >
    <header class="cm-pic-head">
      <div class="cm-pic-title-wrap">
        <div class="cm-pic-title">{{ removed ? 'Picture' : (pic.attachment.name || 'Picture') }}</div>
        <div v-if="!removed && pic.sender" class="cm-pic-sub">Made by {{ pic.sender }}</div>
      </div>
      <div class="cm-pic-head-acts">
        <a
          v-if="!removed && pic.attachment.url"
          class="cm-pic-quiet"
          :href="pic.attachment.url"
          :download="pic.attachment.name || 'picture'"
          rel="noopener noreferrer"
        >Save</a>
        <button type="button" class="cm-pic-quiet cm-pic-close" aria-label="Close picture" @click="actions.closePicture()">✕</button>
      </div>
    </header>

    <div class="cm-pic-body">
      <div v-if="removed" class="cm-pic-removed">
        File removed
      </div>
      <template v-else>
        <p class="cm-pic-hint">Tap a spot on the picture to leave a note.</p>
        <div class="cm-pic-canvas">
          <div class="cm-pic-stage">
            <img
              class="cm-pic-img"
              :class="{ 'with-draft': !!draftSpot }"
              :src="pic.attachment.url"
              :alt="pic.attachment.name || 'Channel picture'"
              @click="onImageClick"
            />
            <button
              v-for="n in notes"
              :key="n.id"
              type="button"
              class="cm-pic-pin"
              :class="{ active: selectedNoteId === n.id }"
              :style="{ left: `${n.xPct}%`, top: `${n.yPct}%` }"
              :aria-label="`Note ${n.spotNum} by ${n.authorName}`"
              :title="`${n.authorName}: ${n.body}`"
              @click.stop="selectedNoteId = n.id"
            >{{ n.spotNum }}</button>
            <span
              v-if="draftSpot"
              class="cm-pic-pin draft"
              :style="{ left: `${draftSpot.xPct}%`, top: `${draftSpot.yPct}%` }"
              aria-hidden="true"
            >+</span>
          </div>
        </div>

        <form v-if="draftSpot" class="cm-pic-note-form" @submit.prevent="submitNote">
          <textarea
            ref="noteInputRef"
            v-model="draftBody"
            class="cm-pic-note-input"
            rows="2"
            maxlength="1000"
            placeholder="Note at this spot… (also posts as a reply in chat)"
            @keydown="onNoteKeydown"
          />
          <div v-if="postError" class="cm-pic-err" role="alert">{{ postError }}</div>
          <div class="cm-pic-form-acts">
            <button type="button" class="cm-pic-quiet" :disabled="posting" @click="cancelDraft">Cancel</button>
            <button type="submit" class="cm-send cm-pic-submit" :disabled="posting || !draftBody.trim()">
              {{ posting ? 'Posting…' : 'Post note' }}
            </button>
          </div>
        </form>
      </template>

      <div class="cm-pic-notes">
        <div class="cm-pic-notes-head">Notes ({{ notes.length }})</div>
        <p v-if="!notes.length" class="cm-pic-notes-empty">No notes on this picture yet.</p>
        <div
          v-for="n in notes"
          :key="n.id"
          class="cm-pic-note-row"
          :class="{ active: selectedNoteId === n.id }"
          @click="selectedNoteId = n.id"
        >
          <span class="cm-pic-note-num">{{ n.spotNum }}</span>
          <div class="cm-pic-note-main">
            <div class="cm-pic-note-meta">
              <span class="cm-pic-note-who">{{ n.authorName }}</span>
              <button
                v-if="n.messageId"
                type="button"
                class="cm-pic-jump"
                @click.stop="jumpToMessage(n.messageId)"
              >{{ n.messageNum ? `#${n.messageNum}` : 'In chat' }}</button>
            </div>
            <div class="cm-pic-note-text">{{ n.body }}</div>
          </div>
        </div>
      </div>
    </div>
  </aside>
</template>

<style scoped>
.cm-pic-panel {
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  background: var(--ship-panel, #0d1626);
  border: 1px solid rgba(212, 168, 83, 0.45);
  border-radius: 14px;
  overflow: hidden;
}
@media (max-width: 1023px) {
  .cm-pic-panel {
    position: fixed;
    inset: 0;
    width: auto;
    border-radius: 0;
    border: none;
    z-index: 60;
    box-shadow: 0 18px 48px rgba(0, 0, 0, 0.55);
  }
}
.cm-pic-head {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 12px 14px;
  border-bottom: 1px solid rgba(212, 168, 83, 0.22);
  background: rgba(8, 14, 26, 0.72);
}
.cm-pic-title-wrap {
  flex: 1 1 auto;
  min-width: 0;
}
.cm-pic-title {
  font-weight: 700;
  font-size: 14px;
  color: var(--ship-text, #f1f5f9);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cm-pic-sub {
  font-size: 12px;
  color: var(--ship-text-muted, #94a3b8);
}
.cm-pic-head-acts {
  display: flex;
  align-items: center;
  gap: 6px;
  flex: none;
}
.cm-pic-quiet {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 32px;
  padding: 4px 10px;
  border-radius: 8px;
  border: 1px solid rgba(148, 163, 184, 0.32);
  background: rgba(15, 23, 42, 0.55);
  color: var(--ship-text-muted, #cbd5e1);
  font: inherit;
  font-size: 12px;
  font-weight: 600;
  text-decoration: none;
  cursor: pointer;
}
.cm-pic-quiet:hover:not(:disabled) {
  border-color: rgba(212, 168, 83, 0.55);
  color: var(--ship-text, #f8fafc);
  background: rgba(30, 41, 59, 0.75);
}
.cm-pic-quiet:disabled {
  opacity: 0.5;
  cursor: default;
}
.cm-pic-close {
  width: 32px;
  padding: 0;
}
@media (max-width: 1023px) {
  .cm-pic-quiet {
    min-height: 44px;
    padding: 6px 14px;
  }
  .cm-pic-close {
    min-width: 44px;
    min-height: 44px;
    width: 44px;
  }
  .cm-pic-jump {
    min-width: 44px;
    min-height: 44px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 0 8px;
  }
}
.cm-pic-body {
  flex: 1 1 auto;
  overflow-y: auto;
  padding: 12px 14px 16px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}
.cm-pic-hint {
  margin: 0;
  font-size: 12px;
  color: var(--ship-text-muted, #94a3b8);
}
.cm-pic-removed {
  padding: 28px 16px;
  text-align: center;
  color: var(--ship-text-muted, #94a3b8);
  border: 1px dashed rgba(148, 163, 184, 0.3);
  border-radius: 10px;
}
.cm-pic-canvas {
  display: flex;
  justify-content: center;
  background: rgba(4, 8, 16, 0.65);
  border: 1px solid rgba(148, 163, 184, 0.22);
  border-radius: 10px;
  padding: 8px;
}
.cm-pic-stage {
  position: relative;
  display: inline-block;
  max-width: 100%;
  line-height: 0;
}
.cm-pic-img {
  display: block;
  max-width: 100%;
  max-height: 46vh;
  width: auto;
  height: auto;
  border-radius: 6px;
  cursor: crosshair;
  user-select: none;
}
@media (max-width: 1023px) {
  .cm-pic-img {
    max-height: 70vh;
  }
  .cm-pic-img.with-draft {
    max-height: 42vh;
  }
}
.cm-pic-pin {
  position: absolute;
  transform: translate(-50%, -50%);
  width: 26px;
  height: 26px;
  border-radius: 999px;
  border: 2px solid #0b1220;
  background: var(--ship-gold, #d4a853);
  color: #0b1220;
  font-size: 12px;
  font-weight: 800;
  line-height: 1;
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  box-shadow: 0 2px 8px rgba(0, 0, 0, 0.55);
  padding: 0;
}
.cm-pic-pin.active {
  background: var(--ship-teal-light, #5eead4);
  transform: translate(-50%, -50%) scale(1.15);
}
.cm-pic-pin.draft {
  background: #38bdf8;
  color: #0b1220;
  pointer-events: none;
}
.cm-pic-note-form {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px;
  border-radius: 10px;
  background: rgba(15, 23, 42, 0.78);
  border: 1px solid rgba(56, 189, 248, 0.45);
}
.cm-pic-note-input {
  width: 100%;
  box-sizing: border-box;
  resize: vertical;
  min-height: 52px;
  padding: 8px 10px;
  border-radius: 8px;
  border: 1px solid rgba(148, 163, 184, 0.35);
  background: rgba(8, 14, 26, 0.9);
  color: var(--ship-text, #f1f5f9);
  font: inherit;
  font-size: 16px;
}
.cm-pic-err {
  font-size: 12px;
  color: #fca5a5;
}
.cm-pic-form-acts {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
.cm-pic-submit {
  padding: 6px 14px;
  font-size: 13px;
  min-height: 34px;
}
.cm-pic-notes {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.cm-pic-notes-head {
  font-size: 12px;
  font-weight: 700;
  letter-spacing: 0.04em;
  text-transform: uppercase;
  color: var(--ship-gold-light, #f0c96b);
}
.cm-pic-notes-empty {
  margin: 0;
  font-size: 13px;
  color: var(--ship-text-muted, #94a3b8);
}
.cm-pic-note-row {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 8px 10px;
  border-radius: 10px;
  background: rgba(15, 23, 42, 0.55);
  border: 1px solid rgba(148, 163, 184, 0.18);
  cursor: pointer;
}
.cm-pic-note-row.active {
  border-color: rgba(94, 234, 212, 0.55);
  background: rgba(20, 40, 56, 0.72);
}
.cm-pic-note-num {
  flex: none;
  width: 22px;
  height: 22px;
  border-radius: 999px;
  background: var(--ship-gold, #d4a853);
  color: #0b1220;
  font-size: 12px;
  font-weight: 800;
  display: flex;
  align-items: center;
  justify-content: center;
}
.cm-pic-note-main {
  flex: 1 1 auto;
  min-width: 0;
}
.cm-pic-note-meta {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 2px;
}
.cm-pic-note-who {
  font-size: 12px;
  font-weight: 700;
  color: var(--ship-text, #f1f5f9);
}
.cm-pic-jump {
  margin-left: auto;
  background: none;
  border: none;
  color: var(--ship-teal-light, #5eead4);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
  padding: 0 4px;
}
.cm-pic-note-text {
  font-size: 13px;
  line-height: 1.4;
  color: var(--ship-text, #e2e8f0);
  white-space: pre-wrap;
  word-break: break-word;
}
</style>
