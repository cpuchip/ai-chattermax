<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import BridgeModal from './BridgeModal.vue'
import { actions, state } from '../store'
import { makeIdempotencyKey, type ApiError, type Message, type TaskView } from '../api'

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
const createAttemptKey = makeIdempotencyKey()
const busy = ref(false)
const err = ref('')

interface Candidate {
  value: string
  kind: 'user' | 'persona'
  id: string
  name: string
  ownerName?: string
  slug?: string
  label: string
}

function ownerNameFor(ownerUserId?: string): string {
  if (!ownerUserId) return ''
  if (state.me && state.me.id === ownerUserId) return state.me.displayName
  const reg = state.registry.find((m) => m.userId === ownerUserId)
  if (reg?.displayName) return reg.displayName
  for (const list of Object.values(state.roster)) {
    const u = list.find((entry) => entry.kind !== 'persona' && entry.id === ownerUserId)
    if (u?.name) return u.name
  }
  return ''
}

const candidates = computed(() => {
  const meId = state.me?.id ?? ''
  const personaById = new Map(state.personas.map((p) => [p.id, p]))
  const ownerByPersonaId = new Map<string, string>()
  for (const m of state.registry) {
    for (const p of m.personas ?? []) {
      if (!personaById.has(p.id)) personaById.set(p.id, p)
      if (m.displayName) ownerByPersonaId.set(p.id, m.displayName)
    }
  }
  const seen = new Set<string>()
  const raw: Omit<Candidate, 'label'>[] = []
  const add = (item: Omit<Candidate, 'label'>) => {
    const key = `${item.kind}:${item.id}`
    if (!item.id || seen.has(key)) return
    seen.add(key)
    raw.push(item)
  }

  for (const p of state.roster[props.roomId] ?? []) {
    if (meId && p.kind !== 'persona' && p.id === meId) continue
    const kind = p.kind === 'persona' ? 'persona' : 'user'
    const meta = kind === 'persona' ? personaById.get(p.id) : undefined
    add({
      value: `ask:${kind}:${p.id}`,
      kind,
      id: p.id,
      name: p.name,
      ownerName: kind === 'persona' ? (ownerByPersonaId.get(p.id) || (meta ? ownerNameFor(meta.ownerUserId) : '')) : undefined,
      slug: meta?.slug,
    })
  }
  for (const p of personaById.values()) {
    if (p.roomIds?.includes(props.roomId)) {
      add({
        value: `ask:persona:${p.id}`,
        kind: 'persona',
        id: p.id,
        name: p.displayName,
        ownerName: ownerByPersonaId.get(p.id) || ownerNameFor(p.ownerUserId),
        slug: p.slug,
      })
    }
  }
  for (const m of state.registry) {
    if (meId && m.userId === meId) continue
    add({
      value: `ask:user:${m.userId}`,
      kind: 'user',
      id: m.userId,
      name: m.displayName,
    })
  }

  // Tell agents with the same display name apart by their person (fallback: slug)
  const agentNameCounts = new Map<string, number>()
  for (const item of raw) {
    if (item.kind !== 'persona') continue
    const k = item.name.trim().toLowerCase()
    agentNameCounts.set(k, (agentNameCounts.get(k) ?? 0) + 1)
  }

  return raw.map((item): Candidate => {
    if (item.kind !== 'persona') {
      return { ...item, label: item.name }
    }
    const dup = (agentNameCounts.get(item.name.trim().toLowerCase()) ?? 0) > 1
    if (dup) {
      if (item.ownerName) {
        return { ...item, label: `${item.name} (${item.ownerName}'s agent)` }
      }
      if (item.slug) {
        return { ...item, label: `${item.name} (${item.slug})` }
      }
    }
    return { ...item, label: `${item.name} (agent)` }
  })
})

// Backend invariant: whoever writes the goal in force cannot also take the promise.
const selfGoalConflict = computed(() => whoTakes.value === 'me' && howWorked.value.trim().length > 0)
const askedCandidate = computed(() => candidates.value.find((c) => c.value === whoTakes.value))
const askedName = computed(() => askedCandidate.value?.name ?? '')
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

function formatTaskSubmitError(e: unknown, alreadyCreated: boolean): string {
  const apiErr = e as ApiError | undefined
  const raw = e instanceof Error ? e.message : String(e || '')
  const isNetworkErr =
    !apiErr?.status &&
    !apiErr?.isTimeout &&
    (e instanceof TypeError || /failed to fetch|networkerror|load failed|network request failed/i.test(raw))
  if (isNetworkErr) {
    if (alreadyCreated) {
      return "The task was saved, but the server didn't answer when taking it on. Try again when the line is back."
    }
    return "No answer from the server. We don't know yet whether the task was saved. Try again when the line is back."
  }
  return raw || 'Could not save the task. Please try again.'
}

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
      created = await actions.createTask(props.roomId, payload, createAttemptKey)
      createdTask.value = created
    }
    let finalTask = created
    if (whoTakes.value === 'me') {
      finalTask = await actions.promiseTask(created.id, 'Taking this on')
    }
    emit('created', finalTask)
    emit('close')
  } catch (e) {
    err.value = formatTaskSubmitError(e, Boolean(createdTask.value))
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
