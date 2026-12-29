<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { CardView, User } from '../api'
import { actions } from '../store'

const props = defineProps<{
  card: CardView
  me: User | null
  compact?: boolean
}>()

const emit = defineEmits<{
  updated: [card?: CardView]
  later: []
}>()

const noteOpen = ref(false)
const noteText = ref('')
const busy = ref(false)
const err = ref('')
const nowMs = ref(Date.now())
let tickTimer: ReturnType<typeof setInterval> | undefined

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

onMounted(syncTimer)
watch(() => props.card.pendingUntil, () => { nowMs.value = Date.now(); syncTimer() })
onBeforeUnmount(() => { if (tickTimer) clearInterval(tickTimer) })

const isWaitingOnMe = computed(() => Boolean(props.me?.id && (props.card.waitingOnIds ?? []).includes(props.me.id)))
const myAnswer = computed(() => {
  if (!props.me?.id) return undefined
  return (props.card.answers ?? []).find((a) => a.byId === props.me!.id)
})
const undoSecondsLeft = computed(() => {
  if (!props.card.pendingUntil) return 0
  const ms = Date.parse(props.card.pendingUntil) - nowMs.value
  return ms > 0 ? Math.ceil(ms / 1000) : 0
})
const canAnswer = computed(() => isWaitingOnMe.value && !myAnswer.value && props.card.state === 'open')
const canUndo = computed(() => Boolean(myAnswer.value && !props.card.notifiedAt && props.card.state !== 'withdrawn' && (props.card.state === 'open' || undoSecondsLeft.value > 0)))
const waitingNames = computed(() => (props.card.waitingOn ?? []).map((w) => w.name).join(', '))

async function submitAnswer(choice: string | null) {
  if (busy.value) return
  if (choice === null && !noteText.value.trim()) {
    err.value = 'Write a note first, or pick an option.'
    return
  }
  busy.value = true
  err.value = ''
  try {
    const updated = await actions.answerCard(props.card.id, props.card.rev, choice, noteText.value.trim())
    noteText.value = ''
    noteOpen.value = false
    emit('updated', updated)
  } catch (e) {
    err.value = (e as Error).message || 'Could not save answer.'
    emit('updated')
  } finally {
    busy.value = false
  }
}

function deferLater() {
  noteOpen.value = false
  err.value = ''
  emit('later')
}

async function undoAnswer() {
  if (busy.value) return
  busy.value = true
  err.value = ''
  try {
    const updated = await actions.undoCardAnswer(props.card.id, props.card.rev)
    emit('updated', updated)
  } catch (e) {
    err.value = (e as Error).message || 'Could not undo answer.'
    emit('updated')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="cm-qcard" :class="{ roadblock: card.level === 'roadblock', compact }">
    <div v-if="card.text" class="cm-qcard-body">{{ card.text }}</div>
    <p v-if="card.stopped" class="cm-qcard-stopped">Stopped: {{ card.stopped }}</p>
    <div class="cm-qcard-meta">
      <span v-if="card.level === 'roadblock'" class="cm-qcard-lvl">Roadblock</span>
      <span>Asked by <strong>{{ card.owner }}</strong></span>
      <span v-if="waitingNames"> · Waiting for {{ waitingNames }}</span>
    </div>

    <div v-if="myAnswer" class="cm-qcard-answered" role="status">
      <div class="cm-qcard-ans-txt">
        Your answer: <strong>{{ myAnswer.choice }}</strong>
        <span v-if="myAnswer.note" class="cm-qcard-ans-note"> "{{ myAnswer.note }}"</span>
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
      <div class="cm-qcard-btns">
        <button
          v-for="ch in card.choices"
          :key="ch"
          type="button"
          class="cm-btn xs cm-qcard-choice"
          :disabled="busy"
          @click="submitAnswer(ch)"
        >{{ ch }}</button>
        <button
          type="button"
          class="cm-qcard-quiet"
          :disabled="busy"
          @click="deferLater"
        >Later</button>
        <button
          type="button"
          class="cm-qcard-quiet cm-qcard-note-toggle"
          :aria-expanded="noteOpen"
          @click="noteOpen = !noteOpen"
        >{{ noteOpen ? 'Hide note' : 'Add note' }}</button>
      </div>
      <div v-if="noteOpen" class="cm-qcard-note-box">
        <textarea
          v-model="noteText"
          class="cm-field cm-qcard-note-input"
          rows="2"
          maxlength="2000"
          placeholder="Optional note in your own words"
        />
        <div style="display:flex;justify-content:flex-end;margin-top:6px">
          <button
            type="button"
            class="cm-btn xs alt cm-qcard-note-send"
            :disabled="busy || !noteText.trim()"
            @click="submitAnswer(null)"
          >Send note</button>
        </div>
      </div>
    </div>

    <div v-else-if="card.answers?.length" class="cm-qcard-other-answers">
      <div v-for="a in card.answers" :key="a.byId" class="cm-qcard-ans-txt">
        <strong>{{ a.by }}</strong>: {{ a.choice }}<span v-if="a.note" class="cm-qcard-ans-note"> "{{ a.note }}"</span>
      </div>
    </div>

    <p v-if="err" class="cm-err cm-qcard-err" role="alert">{{ err }}</p>
    <p v-if="card.disclaimer" class="cm-qcard-disc">{{ card.disclaimer }}</p>
  </div>
</template>
