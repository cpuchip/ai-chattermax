<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { ApiError, CardView, User } from '../api'
import { clearCardDraft, loadCardDraft, saveCardDraft } from '../lib/drafts'
import { renderMarkdown } from '../lib/markdown'
import { actions } from '../store'

const props = defineProps<{
  card: CardView
  me: User | null
  compact?: boolean
  hideDisclaimer?: boolean
  directInput?: boolean
  emitOnly?: boolean
  pickedIndex?: number
  showKeyHints?: boolean
  externalBusy?: boolean
  externalError?: string
}>()

const emit = defineEmits<{
  updated: [card?: CardView]
  answer: [payload: { card: CardView; choice: string; note: string; done?: () => void }]
  undo: [payload: { card: CardView }]
  later: [card?: CardView]
}>()

const noteOpen = ref(false)
const noteText = ref('')
const internalBusy = ref(false)
const internalErr = ref('')
const conflict = ref<{
  freshCard: CardView
  choice: string | null
  note: string
  label: string
  kind: 'answer' | 'undo'
} | null>(null)
const nowMs = ref(Date.now())
const rootEl = ref<HTMLElement | null>(null)
const bodyEl = ref<HTMLElement | null>(null)
const bodyScrollable = ref(false)
let bodyRO: ResizeObserver | null = null
let tickTimer: ReturnType<typeof setInterval> | undefined
let hydratingDraft = false

function updateBodyScrollable() {
  const el = bodyEl.value
  if (!el) {
    bodyScrollable.value = false
    return
  }
  const hasOverflow = el.scrollHeight > el.clientHeight + 2
  const moreBelow = el.scrollTop + el.clientHeight < el.scrollHeight - 2
  bodyScrollable.value = hasOverflow && moreBelow
}

const busy = computed(() => Boolean(props.externalBusy || internalBusy.value))
const err = computed(() => props.externalError || internalErr.value)

const isWaitingOnMe = computed(() => Boolean(props.me?.id && (props.card.waitingOnIds ?? []).includes(props.me.id)))
const myAnswer = computed(() => {
  if (!props.me?.id) return undefined
  return (props.card.answers ?? []).find((a) => a.byId === props.me!.id)
})

function hydrateCardDraft() {
  hydratingDraft = true
  try {
    const uid = props.me?.id ?? ''
    const cid = props.card.id
    if (!uid || !cid) {
      noteText.value = ''
      return
    }
    const saved = loadCardDraft(uid, cid)
    if (props.card.state !== 'open' || myAnswer.value) {
      const savedAnsNote = (myAnswer.value?.note ?? '').trim()
      const canStillUndo = Boolean(
        myAnswer.value &&
        !props.card.notifiedAt &&
        props.card.state !== 'withdrawn' &&
        (props.card.state === 'open' || (props.card.pendingUntil && Date.parse(props.card.pendingUntil) > Date.now())),
      )
      if (props.card.state === 'withdrawn' || !saved.trim() || saved.trim() === savedAnsNote || !canStillUndo) {
        clearCardDraft(uid, cid)
      }
      noteText.value = ''
      return
    }
    noteText.value = saved
    if (saved && !props.directInput) noteOpen.value = true
  } finally {
    hydratingDraft = false
  }
}

function clearCurrentCardDraft() {
  if (props.me?.id && props.card.id) {
    clearCardDraft(props.me.id, props.card.id)
  }
}

function syncTimer() {
  const needsTick = Boolean(props.card.pendingUntil && Date.parse(props.card.pendingUntil) > Date.now())
  if (needsTick && !tickTimer) {
    tickTimer = setInterval(() => {
      nowMs.value = Date.now()
      if (!props.card.pendingUntil || Date.parse(props.card.pendingUntil) <= nowMs.value) {
        if (tickTimer) { clearInterval(tickTimer); tickTimer = undefined }
        emit('updated')
      }
    }, 1000)
  } else if (!needsTick && tickTimer) {
    clearInterval(tickTimer)
    tickTimer = undefined
  }
}

onMounted(() => {
  syncTimer()
  hydrateCardDraft()
  void nextTick(() => {
    updateBodyScrollable()
    if (typeof ResizeObserver !== 'undefined' && bodyEl.value) {
      bodyRO = new ResizeObserver(() => updateBodyScrollable())
      bodyRO.observe(bodyEl.value)
    }
  })
})
watch(() => props.card.pendingUntil, () => { nowMs.value = Date.now(); syncTimer() })
watch([() => props.card.id, () => props.me?.id], () => {
  internalErr.value = ''
  conflict.value = null
  hydrateCardDraft()
})
watch(() => props.card.state, (st, prevSt) => {
  if (st !== 'open') {
    internalErr.value = ''
    const savedNote = (myAnswer.value?.note ?? '').trim()
    const currentNote = noteText.value.trim()
    const storedDraft = props.me?.id && props.card.id ? loadCardDraft(props.me.id, props.card.id).trim() : ''
    const effectiveNote = currentNote || storedDraft
    if (st === 'withdrawn' || !effectiveNote || effectiveNote === savedNote) {
      clearCurrentCardDraft()
    }
    hydratingDraft = true
    try { noteText.value = '' } finally { hydratingDraft = false }
    noteOpen.value = false
  } else if (prevSt && prevSt !== 'open') {
    hydrateCardDraft()
  }
})
watch(() => myAnswer.value?.at ?? '', (nextAt, prevAt) => {
  if (nextAt && nextAt !== prevAt) {
    internalErr.value = ''
    if (conflict.value) return
    const savedNote = (myAnswer.value?.note ?? '').trim()
    const currentNote = noteText.value.trim()
    const storedDraft = props.me?.id && props.card.id ? loadCardDraft(props.me.id, props.card.id).trim() : ''
    const effectiveNote = currentNote || storedDraft
    if (!effectiveNote || effectiveNote === savedNote) {
      clearCurrentCardDraft()
      hydratingDraft = true
      try { noteText.value = '' } finally { hydratingDraft = false }
      noteOpen.value = false
    }
  } else if (!nextAt && prevAt && props.card.state === 'open') {
    hydrateCardDraft()
  }
})
watch(noteText, (val) => {
  if (hydratingDraft) return
  if (!props.me?.id || !props.card.id) return
  if (props.card.state !== 'open') return
  if (myAnswer.value && !conflict.value) return
  saveCardDraft(props.me.id, props.card.id, val)
}, { flush: 'sync' })
onBeforeUnmount(() => {
  if (tickTimer) clearInterval(tickTimer)
  bodyRO?.disconnect()
  bodyRO = null
})
const undoSecondsLeft = computed(() => {
  if (!props.card.pendingUntil) return 0
  const ms = Date.parse(props.card.pendingUntil) - nowMs.value
  return ms > 0 ? Math.ceil(ms / 1000) : 0
})
const canAnswer = computed(() => isWaitingOnMe.value && !myAnswer.value && props.card.state === 'open')
const canUndo = computed(() => Boolean(myAnswer.value && !props.card.notifiedAt && props.card.state !== 'withdrawn' && (props.card.state === 'open' || undoSecondsLeft.value > 0)))
const waitingNames = computed(() => {
  if (props.card.state !== 'open') return ''
  const answeredIds = new Set((props.card.answers ?? []).map((a) => a.byId))
  return (props.card.waitingOn ?? [])
    .filter((w) => !answeredIds.has(w.id))
    .map((w) => w.name)
    .join(', ')
})
const bodyHtml = computed(() => (props.card.text ? renderMarkdown(props.card.text) : ''))
watch(bodyHtml, () => {
  void nextTick(() => updateBodyScrollable())
})

function formatAnswerTime(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
}

function formatConflictMessage(card: CardView): string {
  const ans = (card.answers ?? []).find((a) => a.byId === props.me?.id)
  if (!ans) return 'Your answer was taken back on another device.'
  const choice = ans.choice && ans.note
    ? `${ans.choice} ("${ans.note}")`
    : (ans.choice || ans.note || '')
  return choice
    ? `You already answered this on another device: ${choice}`
    : 'You already answered this on another device.'
}

function extractAnswerConflict(e: unknown): CardView | null {
  const err = e as ApiError | undefined
  if (err?.status !== 409) return null
  const data = err.data as { code?: string; card?: CardView } | undefined
  if (data?.code !== 'answer_changed' || !data.card) return null
  return data.card
}

async function submitAnswer(choice: string | null) {
  if (busy.value) return
  const trimmedNote = noteText.value.trim()
  if ((choice === null || choice === '') && !trimmedNote) {
    internalErr.value = 'Write a note first, or pick an option.'
    return
  }
  if (props.emitOnly) {
    // Keep typed words intact until the parent confirms the server accepted the answer.
    const uid = props.me?.id ?? ''
    const cid = props.card.id
    emit('answer', {
      card: props.card,
      choice: choice ?? '',
      note: trimmedNote,
      done: () => {
        if (uid && cid) clearCardDraft(uid, cid)
        hydratingDraft = true
        try { noteText.value = '' } finally { hydratingDraft = false }
        noteOpen.value = false
      },
    })
    return
  }
  internalBusy.value = true
  internalErr.value = ''
  conflict.value = null
  try {
    const seenAt = myAnswer.value?.at ?? ''
    const updated = await actions.answerCard(props.card.id, props.card.rev, choice, trimmedNote, seenAt)
    clearCurrentCardDraft()
    hydratingDraft = true
    try { noteText.value = '' } finally { hydratingDraft = false }
    noteOpen.value = false
    emit('updated', updated)
  } catch (e) {
    const freshCard = extractAnswerConflict(e)
    if (freshCard) {
      const freshMine = (freshCard.answers ?? []).find((a) => a.byId === props.me?.id)
      if (freshMine && (freshMine.choice ?? '').trim() === (choice ?? '').trim() && (freshMine.note ?? '').trim() === trimmedNote) {
        clearCurrentCardDraft()
        hydratingDraft = true
        try { noteText.value = '' } finally { hydratingDraft = false }
        noteOpen.value = false
        conflict.value = null
        internalErr.value = ''
        emit('updated', freshCard)
        return
      }
      conflict.value = {
        freshCard,
        choice,
        note: trimmedNote,
        label: formatConflictMessage(freshCard),
        kind: 'answer',
      }
      emit('updated', freshCard)
    } else {
      const liveMine = myAnswer.value
      if (liveMine && (liveMine.choice ?? '').trim() === (choice ?? '').trim() && (liveMine.note ?? '').trim() === trimmedNote) {
        clearCurrentCardDraft()
        hydratingDraft = true
        try { noteText.value = '' } finally { hydratingDraft = false }
        noteOpen.value = false
        internalErr.value = ''
        emit('updated', props.card)
        return
      }
      internalErr.value = (e as Error).message || 'Could not save answer.'
      emit('updated')
    }
  } finally {
    internalBusy.value = false
  }
}

async function confirmChangeAnswer() {
  const cur = conflict.value
  if (!cur || busy.value) return
  const freshAns = (cur.freshCard.answers ?? []).find((a) => a.byId === props.me?.id)
  internalBusy.value = true
  internalErr.value = ''
  try {
    const updated = await actions.answerCard(
      cur.freshCard.id,
      cur.freshCard.rev,
      cur.choice,
      cur.note,
      freshAns?.at ?? '',
    )
    conflict.value = null
    clearCurrentCardDraft()
    hydratingDraft = true
    try { noteText.value = '' } finally { hydratingDraft = false }
    noteOpen.value = false
    emit('updated', updated)
  } catch (e) {
    const newerCard = extractAnswerConflict(e)
    if (newerCard) {
      conflict.value = {
        ...cur,
        freshCard: newerCard,
        label: formatConflictMessage(newerCard),
      }
      emit('updated', newerCard)
    } else {
      conflict.value = null
      internalErr.value = (e as Error).message || 'Could not save answer.'
      emit('updated')
    }
  } finally {
    internalBusy.value = false
  }
}

async function undoAnswer() {
  if (busy.value) return
  if (props.emitOnly) {
    emit('undo', { card: props.card })
    return
  }
  internalBusy.value = true
  internalErr.value = ''
  conflict.value = null
  try {
    const seenAt = myAnswer.value?.at ?? ''
    const updated = await actions.undoCardAnswer(props.card.id, props.card.rev, seenAt)
    emit('updated', updated)
  } catch (e) {
    const freshCard = extractAnswerConflict(e)
    if (freshCard) {
      conflict.value = {
        freshCard,
        choice: null,
        note: '',
        label: formatConflictMessage(freshCard),
        kind: 'undo',
      }
      emit('updated', freshCard)
    } else {
      internalErr.value = (e as Error).message || 'Could not undo answer.'
      emit('updated')
    }
  } finally {
    internalBusy.value = false
  }
}

function onLater() {
  if (busy.value) return
  noteOpen.value = false
  internalErr.value = ''
  // "Later" sends nothing to the server.
  emit('later', props.card)
}

function focusFirstAction() {
  const root = rootEl.value
  if (!root) return
  const firstChoice = root.querySelector<HTMLElement>('.cm-qcard-choice')
  if (firstChoice) {
    firstChoice.focus()
    return
  }
  const wordsInput = root.querySelector<HTMLElement>('.cm-qcard-words-input')
  wordsInput?.focus()
}

function focusChoice(index: number) {
  const btns = rootEl.value?.querySelectorAll<HTMLElement>('.cm-qcard-choice')
  btns?.[index]?.focus()
}

function submitPickedOrWords(pickedIdx: number) {
  if (!canAnswer.value || busy.value) return
  const choices = props.card.choices ?? []
  if (pickedIdx >= 0 && pickedIdx < choices.length) {
    void submitAnswer(choices[pickedIdx])
    return
  }
  if (noteText.value.trim()) {
    void submitAnswer('')
  }
}

defineExpose({ focusFirstAction, focusChoice, submitPickedOrWords })
</script>

<template>
  <div ref="rootEl" class="cm-qcard" :class="{ roadblock: card.level === 'roadblock', compact }">
    <div
      v-if="card.text"
      ref="bodyEl"
      class="cm-qcard-body cm-md"
      :class="{ 'is-scrollable': bodyScrollable }"
      @scroll.passive="updateBodyScrollable"
      v-html="bodyHtml"
    />
    <div v-if="card.against" class="cm-qcard-against">
      <span class="cm-qcard-against-label">What speaks against it</span>
      <p class="cm-qcard-against-txt">{{ card.against }}</p>
    </div>
    <p v-if="card.stopped" class="cm-qcard-stopped">Stopped: {{ card.stopped }}</p>
    <div class="cm-qcard-meta">
      <span v-if="card.level === 'roadblock'" class="cm-qcard-lvl">Roadblock</span>
      <span>Asked by <strong>{{ card.owner }}</strong></span>
      <span v-if="waitingNames"> · Waiting for {{ waitingNames }}</span>
    </div>

    <div v-if="myAnswer" class="cm-qcard-answered" role="status">
      <div class="cm-qcard-ans-txt">
        Your answer:
        <strong v-if="myAnswer.choice">{{ myAnswer.choice }}</strong>
        <span v-if="myAnswer.note" class="cm-qcard-ans-note">{{ myAnswer.choice ? ` "${myAnswer.note}"` : myAnswer.note }}</span>
        <span class="cm-qcard-ans-meta">
          <template v-if="formatAnswerTime(myAnswer.at)"> · {{ formatAnswerTime(myAnswer.at) }}</template>
          <template v-if="card.owner"> · {{ card.owner }} hears this</template>
        </span>
      </div>
      <button
        v-if="canUndo"
        type="button"
        class="cm-btn xs alt cm-qcard-undo"
        :disabled="busy"
        @click="undoAnswer"
      >{{ undoSecondsLeft > 0 ? `Undo (${undoSecondsLeft}s)` : 'Undo' }}</button>
    </div>

    <div v-else-if="canAnswer" class="cm-qcard-actions">
      <div v-if="(card.choices?.length ?? 0) > 0" class="cm-qcard-btns">
        <button
          v-for="(ch, idx) in card.choices"
          :key="ch"
          type="button"
          class="cm-btn xs cm-qcard-choice"
          :class="{ picked: pickedIndex === idx }"
          :aria-pressed="pickedIndex === idx ? 'true' : undefined"
          :disabled="busy"
          @click="submitAnswer(ch)"
        >
          <kbd v-if="showKeyHints && idx < 4" class="cm-qcard-kbd">{{ idx + 1 }}</kbd>
          <span class="cm-qcard-choice-body">
            <span class="cm-qcard-choice-label">{{ ch }}</span>
            <span v-if="card.suggest && ch === card.suggest" class="cm-qcard-suggest-tag">suggested</span>
          </span>
        </button>
        <button
          v-if="!directInput"
          type="button"
          class="cm-qcard-quiet cm-qcard-later"
          :disabled="busy"
          @click="onLater"
        >Later</button>
        <button
          v-if="!directInput"
          type="button"
          class="cm-qcard-quiet cm-qcard-note-toggle"
          :aria-expanded="noteOpen"
          @click="noteOpen = !noteOpen"
        >{{ noteOpen ? 'Hide note' : 'Add note' }}</button>
      </div>

      <!-- Direct 1-line own-words input (Bridge / round room), usable alone or with a choice -->
      <form v-if="directInput" class="cm-qcard-words-row" @submit.prevent="submitPickedOrWords(pickedIndex ?? -1)">
        <input
          v-model="noteText"
          type="text"
          class="cm-field cm-qcard-words-input"
          maxlength="2000"
          :placeholder="(card.choices?.length ?? 0) > 0 ? 'Or in your own words' : 'Answer in your own words'"
          :aria-label="(card.choices?.length ?? 0) > 0 ? 'Or in your own words' : 'Answer in your own words'"
          :disabled="busy"
        />
        <div class="cm-qcard-words-actions">
          <button
            type="submit"
            class="cm-btn xs alt cm-qcard-words-send"
            :disabled="busy || (!noteText.trim() && (pickedIndex === undefined || pickedIndex < 0))"
          >Send</button>
          <button
            type="button"
            class="cm-qcard-quiet cm-qcard-later"
            :disabled="busy"
            @click="onLater"
          >Later</button>
        </div>
      </form>

      <div v-else-if="noteOpen || !(card.choices?.length)" class="cm-qcard-note-box">
        <textarea
          v-model="noteText"
          class="cm-field cm-qcard-note-input"
          rows="2"
          maxlength="2000"
          placeholder="Or in your own words"
        />
        <div class="cm-qcard-note-send-row">
          <button
            type="button"
            class="cm-btn xs alt cm-qcard-note-send cm-qcard-words-send"
            :disabled="busy || !noteText.trim()"
            @click="submitAnswer(null)"
          >Send note</button>
        </div>
      </div>
    </div>

    <div v-else-if="card.answers?.length" class="cm-qcard-other-answers">
      <div v-for="a in card.answers" :key="a.byId" class="cm-qcard-ans-txt">
        <strong>{{ a.by }}</strong>: {{ a.choice || a.note }}<span v-if="a.choice && a.note" class="cm-qcard-ans-note"> "{{ a.note }}"</span>
      </div>
    </div>

    <div v-if="conflict" class="cm-qcard-conflict" role="alert">
      <div class="cm-qcard-conflict-txt">{{ conflict.label }}</div>
      <div class="cm-qcard-conflict-actions">
        <button
          v-if="conflict.kind === 'answer'"
          type="button"
          class="cm-btn xs cm-qcard-conflict-change"
          :disabled="busy"
          @click="confirmChangeAnswer"
        >Change</button>
        <button
          type="button"
          class="cm-btn xs alt cm-qcard-conflict-keep"
          :disabled="busy"
          @click="conflict = null"
        >Keep it</button>
      </div>
    </div>

    <p v-if="err" class="cm-err cm-qcard-err" role="alert">{{ err }}</p>
    <p v-if="card.disclaimer && !hideDisclaimer" class="cm-qcard-disc">{{ card.disclaimer }}</p>
  </div>
</template>
