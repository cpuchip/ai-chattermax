<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import BridgeModal from './BridgeModal.vue'
import { actions, state } from '../store'
import type { Message, TaskView } from '../api'

const props = defineProps<{
  roomId: string
  sourceMessage: Message
}>()

const emit = defineEmits<{
  close: []
  created: [task: TaskView]
}>()

function suggestTitle(body: string): string {
  const flat = body.replace(/\s+/g, ' ').trim()
  if (!flat) return ''
  return flat.length > 90 ? `${flat.slice(0, 87).trimEnd()}...` : flat
}

const titleInputRef = ref<HTMLInputElement | null>(null)
const title = ref(suggestTitle(props.sourceMessage.body))
const howWorked = ref('')
const whoTakes = ref('') // '' = open, 'me' = I take it, 'ask:<name>' = ask room member/agent
const createdTask = ref<TaskView | null>(null)
const busy = ref(false)
const err = ref('')

interface Candidate {
  value: string
  kind: 'user' | 'persona'
  id: string
  name: string
  label: string
}

const candidates = computed(() => {
  const meId = state.me?.id ?? ''
  const seen = new Set<string>()
  const out: Candidate[] = []
  for (const p of state.roster[props.roomId] ?? []) {
    if (meId && p.id === meId) continue
    if (!seen.has(p.name)) {
      seen.add(p.name)
      out.push({
        value: `ask:${p.name}`,
        kind: p.kind === 'persona' ? 'persona' : 'user',
        id: p.id,
        name: p.name,
        label: p.kind === 'persona' ? `${p.name} (agent)` : p.name,
      })
    }
  }
  for (const p of state.personas) {
    if (p.roomIds?.includes(props.roomId) && !seen.has(p.displayName)) {
      seen.add(p.displayName)
      out.push({
        value: `ask:${p.displayName}`,
        kind: 'persona',
        id: p.id,
        name: p.displayName,
        label: `${p.displayName} (agent)`,
      })
    }
  }
  for (const m of state.registry) {
    if (meId && m.userId === meId) continue
    if (!seen.has(m.displayName)) {
      seen.add(m.displayName)
      out.push({
        value: `ask:${m.displayName}`,
        kind: 'user',
        id: m.userId,
        name: m.displayName,
        label: m.displayName,
      })
    }
  }
  return out
})

// Backend invariant: whoever writes the goal in force cannot also take the promise.
const selfGoalConflict = computed(() => whoTakes.value === 'me' && howWorked.value.trim().length > 0)
const askedCandidate = computed(() => candidates.value.find((c) => c.value === whoTakes.value))
const askedName = computed(() => (whoTakes.value.startsWith('ask:') ? whoTakes.value.slice(4) : ''))
const canSubmit = computed(() => !busy.value && title.value.trim().length > 0 && !selfGoalConflict.value)

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape') {
    e.preventDefault()
    emit('close')
  }
}

onMounted(() => {
  document.addEventListener('keydown', onKeydown)
  const el = titleInputRef.value
  if (el) {
    el.focus()
    el.setSelectionRange?.(0, 0)
    el.scrollLeft = 0
  }
})
onUnmounted(() => document.removeEventListener('keydown', onKeydown))

async function submit() {
  if (!canSubmit.value) return
  busy.value = true
  err.value = ''
  try {
    const cleanTitle = title.value.trim()
    const cleanHow = howWorked.value.trim()
    const ask = askedName.value
    const cand = askedCandidate.value
    let created = createdTask.value
    if (!created) {
      const payload = {
        title: cleanTitle,
        sourceMessageId: props.sourceMessage.id,
        reason: ask ? `Asked ${ask} to take this` : undefined,
        faceLine: ask ? `Asked ${ask}` : undefined,
        ...(cand ? { asked: { kind: cand.kind, id: cand.id } } : {}),
        goal: cleanHow
          ? {
              outcome: cleanHow,
              criteria: [{ name: 'worked', text: cleanHow, personDecides: true }],
            }
          : undefined,
      }
      created = await actions.createTask(props.roomId, payload)
      createdTask.value = created
    }
    let finalTask = created
    if (whoTakes.value === 'me') {
      finalTask = await actions.promiseTask(created.id, 'Taking this on')
    }
    emit('created', finalTask)
    emit('close')
  } catch (e) {
    err.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <BridgeModal title="Make this a task" @close="emit('close')">
    <form id="make-task-form" class="cm-mt-form" @submit.prevent="submit">
      <div class="cm-mt-field">
        <label class="cm-label" for="mt-what">1. What</label>
        <input
          id="mt-what"
          ref="titleInputRef"
          v-model="title"
          type="text"
          class="cm-field cm-task-input"
          placeholder="Short task name"
          maxlength="160"
          :disabled="Boolean(createdTask)"
          required
        />
      </div>

      <div class="cm-mt-field">
        <label class="cm-label" for="mt-how">2. How do we know it worked</label>
        <textarea
          id="mt-how"
          v-model="howWorked"
          class="cm-field cm-task-input"
          rows="2"
          maxlength="2000"
          :disabled="Boolean(createdTask)"
          placeholder="One sentence: what is true when this is done?"
        />
      </div>

      <div class="cm-mt-field">
        <label class="cm-label" for="mt-who">3. Who takes it (optional)</label>
        <select id="mt-who" v-model="whoTakes" class="cm-field cm-task-input" :disabled="Boolean(createdTask)">
          <option value="">Leave open</option>
          <option v-if="state.me" value="me">Me ({{ state.me.displayName }})</option>
          <option v-for="c in candidates" :key="c.value" :value="c.value">Ask {{ c.label }}</option>
        </select>
        <p v-if="selfGoalConflict" class="cm-mt-note warn" role="alert">
          Whoever writes the goal cannot also take the promise. Leave "Who takes it" open, or clear question 2 so somebody else writes the goal.
        </p>
        <p v-else-if="askedName" class="cm-mt-note">
          {{ askedName }} will be asked. Anybody can still take it.
        </p>
      </div>

      <p v-if="err" class="cm-err" role="alert">{{ err }}</p>
    </form>

    <template #footer>
      <button type="button" class="cm-btn sm alt" :disabled="busy" @click="emit('close')">Cancel</button>
      <button type="submit" form="make-task-form" class="cm-btn sm" :disabled="!canSubmit">
        {{ busy ? 'Making...' : 'Make task' }}
      </button>
    </template>
  </BridgeModal>
</template>
