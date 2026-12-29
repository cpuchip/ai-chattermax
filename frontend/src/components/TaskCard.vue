<script setup lang="ts">
import { computed, nextTick, onUnmounted, reactive, ref, watch } from 'vue'
import { makeIdempotencyKey, type TaskCriterion, type TaskHandinAnswer, type TaskView, type User } from '../api'
import { actions, state } from '../store'

const props = defineProps<{
  task: TaskView
  me: User | null
  sourceNum?: number
  highlight?: boolean
}>()

const emit = defineEmits<{
  'jump-source': [messageId: string]
}>()

type ActiveForm = '' | 'promise' | 'handback' | 'stuck' | 'goal' | 'handin'

const isFlipped = ref(false)
const flipStage = ref<'idle' | 'out' | 'in'>('idle')
let flipTimerOut: ReturnType<typeof setTimeout> | undefined
let flipTimerIn: ReturnType<typeof setTimeout> | undefined

const activeForm = ref<ActiveForm>('')
const busy = ref(false)
const actionError = ref('')
const expandedCriteria = reactive<Record<string, boolean>>({})
const showAllHistory = ref(false)

// Inline form fields
const promiseText = ref('')
const handbackNote = ref('')
const stuckText = ref('')
const goalOutcome = ref('')
const goalOutOfScope = ref('')
const goalCriteria = ref<{ name: string; text: string; personDecides: boolean }[]>([])
const handinSummary = ref('')
const handinAnswers = ref<Record<string, { answer: string; evidence: string }>>({})
let handinAttemptKey = ''
let handbackAttemptKey = ''
let passAttemptScope = ''
let passAttemptKey = ''

onUnmounted(() => {
  if (flipTimerOut) clearTimeout(flipTimerOut)
  if (flipTimerIn) clearTimeout(flipTimerIn)
})

function prefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

function toggleFlip() {
  if (prefersReducedMotion()) {
    isFlipped.value = !isFlipped.value
    flipStage.value = 'idle'
    return
  }
  if (flipTimerOut) clearTimeout(flipTimerOut)
  if (flipTimerIn) clearTimeout(flipTimerIn)
  flipStage.value = 'out'
  flipTimerOut = setTimeout(() => {
    isFlipped.value = !isFlipped.value
    flipStage.value = 'in'
    flipTimerIn = setTimeout(() => {
      flipStage.value = 'idle'
    }, 140)
  }, 130)
}

function onSurfaceClick(e: MouseEvent) {
  const target = e.target as HTMLElement | null
  if (!target) return
  if (target.closest('button, input, textarea, select, label, a, .cm-task-form')) return
  toggleFlip()
}

// Person-only gate: cookie-signed-in human viewer.
const isPerson = computed(() => Boolean(props.me && props.me.id))

const isRoomAdmin = computed(() => {
  const uid = props.me?.id
  if (!uid) return false
  const sv = actions.currentServer?.()
  if (sv && sv.ownerUserId === uid) return true
  const reg = (state.registry ?? []).find((m) => m.userId === uid)
  return reg?.role === 'owner' || reg?.role === 'admin'
})

const isTaskCreator = computed(() => {
  if (!props.me?.id || !props.task.createdBy) return false
  return props.task.createdBy.kind === 'user' && props.task.createdBy.id === props.me.id
})

const isBuilder = computed(() => {
  if (!props.me?.id) return false
  return (props.task.builders ?? []).some((b) => b.kind === 'user' && b.id === props.me!.id)
})

const isPromiser = computed(() => {
  if (!props.me?.id || !props.task.promise) return false
  return props.task.promise.by.kind === 'user' && props.task.promise.by.id === props.me.id
})

const hasActiveGoal = computed(() => {
  const g = props.task.goal
  return Boolean(g && !g.redacted && (g.criteria?.length ?? 0) > 0)
})

const isGoalAuthor = computed(() => {
  if (!props.me?.id || !hasActiveGoal.value || !props.task.goal) return false
  return props.task.goal.writtenBy.kind === 'user' && props.task.goal.writtenBy.id === props.me.id
})

const hasCurrentHandin = computed(() => {
  const h = props.task.handin
  return Boolean(hasActiveGoal.value && h && h.goalVersion === props.task.goalVersion)
})

const needsCheck = computed(() => {
  if (props.task.state === 'finished' || props.task.state === 'stuck') return false
  if (!hasCurrentHandin.value) return false
  return props.task.waitingFor === 'check' || props.task.waitingFor === 'person_check'
})

// Turn predicates: every button is shown ONLY to a signed-in person whose turn it is.
const canWriteGoal = computed(() => {
  return isPerson.value && props.task.state !== 'finished' && !hasActiveGoal.value && !isBuilder.value
})

const canPromise = computed(() => {
  return (
    isPerson.value &&
    props.task.state === 'waiting' &&
    !props.task.promise &&
    !hasCurrentHandin.value &&
    !isGoalAuthor.value
  )
})

const canEditGoal = computed(() => {
  return isPerson.value && hasActiveGoal.value && !isBuilder.value && props.task.state !== 'finished'
})

const canRemoveGoal = computed(() => {
  return isPerson.value && hasActiveGoal.value && (isGoalAuthor.value || isRoomAdmin.value)
})

const canRemoveTask = computed(() => {
  return isPerson.value && (isTaskCreator.value || isRoomAdmin.value)
})

const canHandIn = computed(() => {
  return (
    isPerson.value &&
    isPromiser.value &&
    hasActiveGoal.value &&
    props.task.state !== 'finished' &&
    props.task.state !== 'stuck' &&
    !needsCheck.value
  )
})

const canMarkStuck = computed(() => {
  return isPerson.value && isPromiser.value && props.task.state !== 'finished' && props.task.state !== 'stuck' && !needsCheck.value
})

const canReleasePromise = computed(() => {
  return isPerson.value && isPromiser.value && props.task.state !== 'finished' && !needsCheck.value
})

const canUnstick = computed(() => {
  return isPerson.value && props.task.state === 'stuck'
})

const canCheck = computed(() => {
  return isPerson.value && needsCheck.value && !isBuilder.value
})

const hasMyTurnAction = computed(() => {
  return (
    canCheck.value ||
    canHandIn.value ||
    canUnstick.value ||
    canWriteGoal.value ||
    canPromise.value ||
    canMarkStuck.value ||
    canReleasePromise.value
  )
})

const stateLabel = computed(() => {
  switch (props.task.state) {
    case 'in_progress': return 'In progress'
    case 'stuck': return 'Stuck'
    case 'finished': return 'Finished'
    default: return 'Waiting'
  }
})

const stateClass = computed(() => {
  switch (props.task.state) {
    case 'in_progress': return 'progress'
    case 'stuck': return 'stuck'
    case 'finished': return 'finished'
    default: return needsCheck.value ? 'check' : 'waiting'
  }
})

const openCriteria = computed<TaskCriterion[]>(() => {
  return (props.task.goal?.criteria ?? []).filter((c) => !c.passed)
})

const canPassOnFront = computed(() => {
  return canCheck.value && openCriteria.value.length === 1
})

function nextUnpassedCriterion(): TaskCriterion | undefined {
  const list = openCriteria.value
  const humanFirst = list.find((c) => c.personDecides)
  return humanFirst ?? list[0]
}

// Plain-language next line: never shows internal short criterion names.
// When more than one rule is open, say how many so the front never hides rules behind a single Pass button.
const nextLine = computed(() => {
  if (props.task.state === 'finished') return 'Finished'
  if (props.task.state === 'stuck') {
    const why = props.task.stuckReason?.trim()
    if (why) return `Stuck: ${why}`
    return props.task.waitingSummary || 'Stuck'
  }
  if (!hasActiveGoal.value) {
    return canWriteGoal.value ? 'Waiting for you to write the goal' : 'Waiting for a goal'
  }
  if (needsCheck.value) {
    const open = openCriteria.value
    const crit = nextUnpassedCriterion()
    const goalAuthor = props.task.goal?.writtenBy
    const authorIsBuilder = Boolean(
      goalAuthor && (props.task.builders ?? []).some((b) => b.kind === goalAuthor.kind && b.id === goalAuthor.id),
    )
    if (open.length > 1) {
      if (canCheck.value) return `Waiting for you: ${open.length} things to check`
      if (goalAuthor?.name && !authorIsBuilder) return `Waiting for ${goalAuthor.name}: ${open.length} things to check`
      return `${open.length} things to check`
    }
    if (canCheck.value) {
      return crit ? `Waiting for you: ${crit.text}` : 'Waiting for your check'
    }
    if (goalAuthor?.name && !authorIsBuilder) {
      return crit ? `Waiting for ${goalAuthor.name}: ${crit.text}` : `Waiting for ${goalAuthor.name} to check`
    }
    return crit ? `Waiting for a check: ${crit.text}` : 'Waiting for a second pair of eyes'
  }
  const rawSummary = (props.task.waitingSummary || '').trim()
  if (/^handed back/i.test(rawSummary)) {
    if (isPromiser.value) return 'Handed back to you for changes'
    return rawSummary
  }
  if (props.task.promise) {
    if (isPromiser.value) return 'Your turn to work on this'
    return `Being made by ${props.task.promise.by.name}`
  }
  if (props.task.asked?.name) {
    return `${props.task.asked.name} was asked. Anybody can still take it.`
  }
  const faceLine = (props.task.face?.line || '').trim()
  if (/^asked\s+/i.test(faceLine)) {
    return `${faceLine.replace(/^asked\s+/i, '')} was asked. Anybody can still take it.`
  }
  return 'Waiting for somebody to take it'
})

const goalMetaLine = computed(() => {
  const g = props.task.goal
  if (!g) return ''
  const who = g.writtenBy?.name || ''
  if (g.version === 2) return who ? `goal changed once · ${who}` : 'goal changed once'
  if (g.version > 2) return who ? `goal changed ${g.version - 1} times · ${who}` : `goal changed ${g.version - 1} times`
  return who
})

const handinMetaLine = computed(() => {
  const h = props.task.handin
  if (!h) return ''
  const who = h.by?.name || ''
  let base = who ? `Handed in by ${who}` : 'Handed in'
  if (h.version === 2) base = who ? `Handed in again by ${who}` : 'Handed in again'
  else if (h.version > 2) base = who ? `Handed in ${h.version} times · ${who}` : `Handed in ${h.version} times`
  if (h.goalVersion !== props.task.goalVersion) {
    return `${base} (before the goal changed)`
  }
  return base
})

const faceThumbUrl = computed(() => {
  const id = props.task.face?.attachmentId?.trim()
  if (!id) return ''
  return `/api/files/${encodeURIComponent(id)}/thumb`
})

const showFaceLine = computed(() => {
  const line = (props.task.face?.line || '').trim()
  if (!line) return false
  // Avoid repeating "Asked Bob" when nextLine already says "Waiting for Bob to take it".
  if (!props.task.promise && /^asked\s+/i.test(line)) return false
  return true
})

const currentAnswersByCriterion = computed(() => {
  const map = new Map<string, TaskHandinAnswer>()
  const h = props.task.handin
  if (!h || h.goalVersion !== props.task.goalVersion) return map
  for (const a of h.answers ?? []) {
    if (a.criterionId) map.set(a.criterionId, a)
    if (a.criterionName) map.set(`name:${a.criterionName.toLowerCase()}`, a)
  }
  return map
})

function answerFor(c: TaskCriterion): TaskHandinAnswer | undefined {
  return (
    currentAnswersByCriterion.value.get(c.id) ??
    currentAnswersByCriterion.value.get(`name:${c.name.toLowerCase()}`)
  )
}

function critKey(c: TaskCriterion): string {
  return c.id || c.name
}

function toggleCriterionMore(c: TaskCriterion) {
  const k = critKey(c)
  expandedCriteria[k] = !expandedCriteria[k]
}

// Keep safety disclosures (same-owner, stale) or handed-back notes visible without duplicating plain yes rows.
const notableChecks = computed(() => {
  return (props.task.checks ?? []).filter(
    (ck) => Boolean(ck.sameOwnerNotice || ck.staleNotice || (ck.verdict === 'handed_back' && ck.note)),
  )
})

const historyTotal = computed(() => {
  return Math.max(props.task.backTotal ?? 0, props.task.back?.length ?? 0)
})

const visibleHistory = computed(() => {
  const all = props.task.back ?? []
  if (showAllHistory.value || all.length <= 2) return all
  return all.slice(-2)
})

async function toggleAllHistory() {
  showAllHistory.value = !showAllHistory.value
  if (showAllHistory.value && (props.task.back?.length ?? 0) < historyTotal.value) {
    try {
      await actions.refreshTask(props.task.id)
    } catch {
      // Keep the broadcast tail visible if the refresh fails.
    }
  }
}

function visibleCriteriaToPass(fromFront: boolean): string[] {
  const open = openCriteria.value
  if (fromFront) {
    return open.length === 1 ? [open[0].name] : []
  }
  return open.map((c) => c.name)
}

function fmtTime(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
}

function eventLabel(ev: string): string {
  switch (ev) {
    case 'created': return 'started this task'
    case 'goal_set': return 'wrote the goal'
    case 'goal_redacted': return 'removed a goal'
    case 'face_updated': return 'updated the front'
    case 'promised': return 'took this on'
    case 'promise_released': return 'let go of this'
    case 'promise_orphan_released': return 'freed this task'
    case 'stuck': return 'marked stuck'
    case 'unstuck': return 'cleared stuck'
    case 'handed_in': return 'handed it in'
    case 'checked_passed': return 'said yes'
    case 'handed_back': return 'handed it back'
    case 'finished': return 'finished'
    case 'link_added': return 'added a link'
    case 'link_removed': return 'removed a link'
    case 'removed': return 'removed this task'
    default: return ev.replace(/_/g, ' ')
  }
}

watch(
  () => [props.task.state, props.task.goalVersion] as const,
  ([st, gv], [, prevGv]) => {
    if (st === 'finished') {
      activeForm.value = ''
    } else if (activeForm.value === 'handin' && gv !== prevGv) {
      activeForm.value = ''
    }
  },
)

function closeForm() {
  activeForm.value = ''
  actionError.value = ''
  handinAttemptKey = ''
  handbackAttemptKey = ''
}

function openPromiseForm() {
  actionError.value = ''
  promiseText.value = 'Taking this on'
  activeForm.value = 'promise'
}

function openHandbackForm() {
  actionError.value = ''
  handbackNote.value = ''
  handbackAttemptKey = makeIdempotencyKey()
  activeForm.value = 'handback'
  nextTick(() => {
    const el = document.getElementById(`thb-${props.task.id}`)
    el?.scrollIntoView?.({ behavior: prefersReducedMotion() ? 'auto' : 'smooth', block: 'nearest' })
  })
}

function openStuckForm() {
  actionError.value = ''
  stuckText.value = ''
  activeForm.value = 'stuck'
}

function openGoalForm(prefillExisting = false) {
  actionError.value = ''
  if (prefillExisting && props.task.goal && !props.task.goal.redacted) {
    goalOutcome.value = props.task.goal.outcome || ''
    goalOutOfScope.value = props.task.goal.outOfScope || ''
    goalCriteria.value = (props.task.goal.criteria ?? []).map((c) => ({
      name: c.name,
      text: c.text,
      personDecides: c.personDecides,
    }))
    if (!goalCriteria.value.length) {
      goalCriteria.value = [{ name: 'worked', text: '', personDecides: true }]
    }
  } else {
    goalOutcome.value = ''
    goalOutOfScope.value = ''
    goalCriteria.value = [{ name: 'worked', text: '', personDecides: true }]
  }
  activeForm.value = 'goal'
}

function nextFreeRuleName(): string {
  const used = new Set(goalCriteria.value.map((c) => c.name.trim().toLowerCase()))
  let n = 1
  while (used.has(`rule-${n}`)) n++
  return `rule-${n}`
}

function addGoalCriterionRow() {
  if (goalCriteria.value.length >= 3) return
  goalCriteria.value.push({
    name: nextFreeRuleName(),
    text: '',
    personDecides: true,
  })
}

function removeGoalCriterionRow(idx: number) {
  if (goalCriteria.value.length <= 1) return
  goalCriteria.value.splice(idx, 1)
}

function openHandinForm() {
  actionError.value = ''
  handinSummary.value = ''
  const next: Record<string, { answer: string; evidence: string }> = {}
  for (const c of props.task.goal?.criteria ?? []) {
    const prev = answerFor(c)
    next[c.name] = {
      answer: prev?.answer ?? '',
      evidence: prev?.evidence ?? '',
    }
  }
  handinAnswers.value = next
  handinAttemptKey = makeIdempotencyKey()
  activeForm.value = 'handin'
}

async function submitPromise() {
  const txt = promiseText.value.trim()
  if (!txt || busy.value) return
  busy.value = true
  actionError.value = ''
  try {
    await actions.promiseTask(props.task.id, txt)
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function doReleasePromise() {
  if (busy.value) return
  busy.value = true
  actionError.value = ''
  try {
    await actions.releaseTaskPromise(props.task.id)
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function submitStuck() {
  const reason = stuckText.value.trim()
  if (!reason || busy.value) return
  busy.value = true
  actionError.value = ''
  try {
    await actions.setTaskStuck(props.task.id, true, reason)
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function doUnstick() {
  if (busy.value) return
  busy.value = true
  actionError.value = ''
  try {
    await actions.setTaskStuck(props.task.id, false)
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function submitGoal() {
  const outcome = goalOutcome.value.trim()
  if (!outcome || busy.value) return
  const usedNames = new Set<string>()
  const cleaned: { name: string; text: string; personDecides: boolean }[] = []
  for (let idx = 0; idx < goalCriteria.value.length; idx++) {
    const c = goalCriteria.value[idx]
    const text = c.text.trim() || (idx === 0 ? outcome : '')
    if (!text) continue
    let name = c.name.trim() || `rule-${idx + 1}`
    if (usedNames.has(name.toLowerCase())) {
      let n = 1
      while (usedNames.has(`rule-${n}`)) n++
      name = `rule-${n}`
    }
    usedNames.add(name.toLowerCase())
    cleaned.push({ name, text, personDecides: c.personDecides })
  }
  if (!cleaned.length) {
    actionError.value = 'Write at least one thing that must still be true.'
    return
  }
  busy.value = true
  actionError.value = ''
  try {
    await actions.setTaskGoal(props.task.id, {
      outcome,
      outOfScope: goalOutOfScope.value.trim() || undefined,
      criteria: cleaned,
    })
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function doRemoveGoal() {
  if (busy.value || !props.task.goal || props.task.goal.redacted) return
  if (typeof window !== 'undefined' && typeof window.confirm === 'function') {
    if (!window.confirm('Remove this goal and clear its text?')) return
  }
  busy.value = true
  actionError.value = ''
  try {
    await actions.redactTaskGoal(props.task.id, props.task.goal.version, 'removed')
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function doRemoveTask() {
  if (busy.value || !canRemoveTask.value) return
  if (typeof window !== 'undefined' && typeof window.confirm === 'function') {
    if (!window.confirm('Remove this task and clear its text? This cannot be undone.')) return
  }
  busy.value = true
  actionError.value = ''
  try {
    await actions.deleteTask(props.task.id)
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function submitHandin() {
  if (busy.value) return
  const criteria = props.task.goal?.criteria ?? []
  const answers = criteria.map((c) => ({
    criterion: c.name,
    answer: (handinAnswers.value[c.name]?.answer ?? '').trim(),
    evidence: (handinAnswers.value[c.name]?.evidence ?? '').trim(),
  }))
  const missing = answers.find((a) => !a.answer || !a.evidence)
  if (missing) {
    actionError.value = 'Fill in both an answer and how you checked for every rule.'
    return
  }
  busy.value = true
  actionError.value = ''
  if (!handinAttemptKey) handinAttemptKey = makeIdempotencyKey()
  try {
    await actions.submitTaskHandin(
      props.task.id,
      {
        summary: handinSummary.value.trim() || undefined,
        answers,
      },
      handinAttemptKey,
    )
    handinAttemptKey = ''
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function doPass(fromFront = false) {
  if (busy.value || !canCheck.value) return
  const criteria = visibleCriteriaToPass(fromFront)
  if (!criteria.length) return
  const scope = `${props.task.id}:${props.task.rev}:${props.task.handinVersion}:${criteria.join(',')}`
  if (passAttemptScope !== scope || !passAttemptKey) {
    passAttemptScope = scope
    passAttemptKey = makeIdempotencyKey()
  }
  busy.value = true
  actionError.value = ''
  try {
    await actions.checkTask(
      props.task.id,
      {
        goalVersion: props.task.goalVersion,
        handinVersion: props.task.handinVersion,
        rev: props.task.rev,
        verdict: 'passed',
        criteria,
      },
      passAttemptKey,
    )
    passAttemptKey = ''
    passAttemptScope = ''
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function submitHandback() {
  const note = handbackNote.value.trim()
  if (!note || busy.value || !canCheck.value) return
  if (!handbackAttemptKey) handbackAttemptKey = makeIdempotencyKey()
  busy.value = true
  actionError.value = ''
  try {
    await actions.checkTask(
      props.task.id,
      {
        goalVersion: props.task.goalVersion,
        handinVersion: props.task.handinVersion,
        rev: props.task.rev,
        verdict: 'handed_back',
        note,
      },
      handbackAttemptKey,
    )
    handbackAttemptKey = ''
    activeForm.value = ''
  } catch (e) {
    actionError.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <article
    class="cm-task-card"
    :class="[
      `state-${stateClass}`,
      { flipped: isFlipped, 'flip-out': flipStage === 'out', 'flip-in': flipStage === 'in', highlight: props.highlight },
    ]"
    :data-task-id="task.id"
    :aria-label="`Task: ${task.title}`"
    @click="onSurfaceClick"
  >
    <!-- FRONT SIDE -->
    <div v-if="!isFlipped" class="cm-task-face cm-task-front">
      <div class="cm-task-head">
        <div class="cm-task-title-wrap">
          <span class="cm-task-kind">Task</span>
          <span class="cm-task-state" :class="stateClass">{{ stateLabel }}</span>
          <span v-if="task.use === 'resting' && task.state !== 'finished'" class="cm-task-rest">Resting</span>
        </div>
        <button
          type="button"
          class="cm-task-flip-btn"
          :aria-expanded="false"
          @click.stop="toggleFlip"
        >
          Turn over
        </button>
      </div>

      <h3 class="cm-task-title">{{ task.title }}</h3>

      <div v-if="faceThumbUrl || showFaceLine" class="cm-task-face-extra">
        <img v-if="faceThumbUrl" :src="faceThumbUrl" alt="" class="cm-task-face-img" loading="lazy" />
        <p v-if="showFaceLine" class="cm-task-face-line">{{ task.face!.line }}</p>
      </div>

      <p class="cm-task-next">{{ nextLine }}</p>

      <div v-if="hasMyTurnAction && !activeForm" class="cm-task-actions" @click.stop>
        <template v-if="canCheck">
          <template v-if="canPassOnFront">
            <button type="button" class="cm-btn xs cm-task-act-primary" :disabled="busy" @click="doPass(true)">
              Pass
            </button>
            <button type="button" class="cm-btn xs alt cm-task-act-btn" :disabled="busy" @click="openHandbackForm">
              Hand back
            </button>
          </template>
          <button v-else type="button" class="cm-btn xs cm-task-act-primary" :disabled="busy" @click="toggleFlip">
            Check rules
          </button>
        </template>
        <template v-else-if="canHandIn">
          <button type="button" class="cm-btn xs cm-task-act-primary" :disabled="busy" @click="openHandinForm">
            Hand in
          </button>
          <button v-if="canMarkStuck" type="button" class="cm-btn xs alt cm-task-act-btn" :disabled="busy" @click="openStuckForm">
            Stuck
          </button>
          <button v-if="canReleasePromise" type="button" class="cm-btn xs danger cm-task-act-btn" :disabled="busy" @click="doReleasePromise">
            Let go
          </button>
        </template>
        <template v-else-if="canUnstick">
          <button type="button" class="cm-btn xs cm-task-act-primary" :disabled="busy" @click="doUnstick">
            Unstick
          </button>
        </template>
        <template v-else>
          <button v-if="canWriteGoal" type="button" class="cm-btn xs cm-task-act-primary" :disabled="busy" @click="openGoalForm()">
            Write goal
          </button>
          <button v-if="canPromise" type="button" class="cm-btn xs cm-task-act-primary" :class="{ alt: canWriteGoal }" :disabled="busy" @click="openPromiseForm">
            I'll take it
          </button>
          <button v-if="canMarkStuck" type="button" class="cm-btn xs alt cm-task-act-btn" :disabled="busy" @click="openStuckForm">
            Stuck
          </button>
          <button v-if="canReleasePromise" type="button" class="cm-btn xs danger cm-task-act-btn" :disabled="busy" @click="doReleasePromise">
            Let go
          </button>
        </template>
      </div>

      <div class="cm-task-foot">
        <span class="cm-task-tap-hint">Tap to see goal, checks, and history</span>
      </div>
    </div>

    <!-- BACK SIDE -->
    <div v-else class="cm-task-face cm-task-back">
      <div class="cm-task-head">
        <div class="cm-task-title-wrap">
          <span class="cm-task-kind">Back</span>
          <span class="cm-task-state" :class="stateClass">{{ stateLabel }}</span>
        </div>
        <button
          type="button"
          class="cm-task-flip-btn"
          :aria-expanded="true"
          @click.stop="toggleFlip"
        >
          Front
        </button>
      </div>

      <h3 class="cm-task-title">{{ task.title }}</h3>

      <!-- 1. Goal -->
      <section class="cm-task-sec" aria-label="Goal">
        <h4 class="cm-task-sec-h">
          Goal
          <span v-if="goalMetaLine" class="cm-task-sec-meta">{{ goalMetaLine }}</span>
        </h4>
        <template v-if="task.goal">
          <p v-if="task.goal.redacted" class="cm-task-muted">
            Goal was removed by {{ task.goal.redactedBy?.name || 'an author' }}.
          </p>
          <template v-else>
            <p class="cm-task-text">{{ task.goal.outcome }}</p>
            <p v-if="task.goal.outOfScope" class="cm-task-sub">
              <strong>Not part of this:</strong> {{ task.goal.outOfScope }}
            </p>
          </template>
        </template>
        <p v-else class="cm-task-muted">No goal written yet.</p>
        <div v-if="(canEditGoal || canRemoveGoal) && !activeForm" class="cm-task-actions" @click.stop>
          <button v-if="canEditGoal" type="button" class="cm-btn xs alt cm-task-act-btn" :disabled="busy" @click="openGoalForm(true)">
            Change goal
          </button>
          <button v-if="canRemoveGoal" type="button" class="cm-btn xs danger cm-task-act-btn" :disabled="busy" @click="doRemoveGoal">
            Remove goal
          </button>
        </div>
      </section>

      <!-- 2. What must still be true, compact 1-line answer + More -->
      <section class="cm-task-sec" aria-label="What must still be true">
        <h4 class="cm-task-sec-h">
          What must still be true
          <span v-if="handinMetaLine" class="cm-task-sec-meta">{{ handinMetaLine }}</span>
        </h4>

        <p v-if="task.handin?.summary" class="cm-task-sub">{{ task.handin.summary }}</p>

        <ul v-if="hasActiveGoal && task.goal" class="cm-task-crit-list">
          <li v-for="c in task.goal.criteria" :key="critKey(c)" class="cm-task-crit" :class="{ passed: c.passed }">
            <div class="cm-task-crit-top">
              <p class="cm-task-crit-text">{{ c.text }}</p>
              <span v-if="c.passed" class="cm-task-pill pass">Passed</span>
              <span v-else-if="c.personDecides" class="cm-task-pill human">A person decides</span>
            </div>
            <div v-if="answerFor(c)" class="cm-task-answer">
              <div class="cm-task-ans-compact">
                <p class="cm-task-ans-line" :class="{ clamped: !expandedCriteria[critKey(c)] }">
                  {{ answerFor(c)!.answer }}
                </p>
                <button
                  type="button"
                  class="cm-task-more-btn"
                  :aria-expanded="Boolean(expandedCriteria[critKey(c)])"
                  @click.stop="toggleCriterionMore(c)"
                >
                  {{ expandedCriteria[critKey(c)] ? 'Less' : 'More' }}
                </button>
              </div>
              <p v-if="expandedCriteria[critKey(c)]" class="cm-task-ans-check">
                <strong>How I checked:</strong> {{ answerFor(c)!.evidence }}
              </p>
            </div>
            <p v-else class="cm-task-muted">No answer handed in yet.</p>
          </li>
        </ul>
        <p v-else class="cm-task-muted">Rules appear once a goal is written.</p>

        <!-- Safety disclosures or hand-back notes -->
        <ul v-if="notableChecks.length" class="cm-task-checks">
          <li v-for="ck in notableChecks" :key="ck.id" class="cm-task-check-row" :class="{ stale: ck.stale }">
            <span class="cm-task-pill" :class="ck.verdict === 'passed' ? 'pass' : 'back'">
              {{ ck.verdict === 'passed' ? 'Said yes' : 'Handed back' }}
            </span>
            <span class="cm-task-check-who">{{ ck.by.name }}</span>
            <span v-if="ck.sameOwnerNotice" class="cm-task-pill warn">{{ ck.sameOwnerNotice }}</span>
            <span v-if="ck.staleNotice" class="cm-task-pill stale">{{ ck.staleNotice }}</span>
            <p v-if="ck.note && ck.verdict === 'handed_back'" class="cm-task-check-note">{{ ck.note }}</p>
          </li>
        </ul>

        <p v-if="needsCheck && isBuilder" class="cm-task-muted">
          You built this, so a second pair of eyes checks it.
        </p>
      </section>

      <!-- Person check actions stay reachable without scrolling past everything -->
      <div v-if="canCheck && !activeForm" class="cm-task-actions cm-task-check-bar" @click.stop>
        <button type="button" class="cm-btn xs cm-task-act-primary" :disabled="busy" @click="doPass(false)">
          Pass
        </button>
        <button type="button" class="cm-btn xs alt cm-task-act-btn" :disabled="busy" @click="openHandbackForm">
          Hand back
        </button>
      </div>

      <!-- 3. Promise (one line) -->
      <section class="cm-task-sec" aria-label="Promise">
        <h4 class="cm-task-sec-h">Promise</h4>
        <p v-if="task.promise" class="cm-task-promise-line">
          <strong>{{ task.promise.by.name }}</strong>: {{ task.promise.text }}
        </p>
        <p v-else class="cm-task-muted">Open. Nobody has taken this yet.</p>
      </section>

      <!-- 4. Links -->
      <section v-if="task.links?.length" class="cm-task-sec" aria-label="Links">
        <h4 class="cm-task-sec-h">Linked</h4>
        <ul class="cm-task-history">
          <li v-for="lk in task.links" :key="lk.id">
            <span class="cm-task-ev-who">{{ lk.relation }}</span>
            <span class="cm-task-ev-txt">{{ lk.targetTitle || lk.targetId }}</span>
          </li>
        </ul>
      </section>

      <!-- 5. History (folded to last 2, "All N" opens) -->
      <section class="cm-task-sec" aria-label="History">
        <div class="cm-task-sec-head-row">
          <h4 class="cm-task-sec-h">History</h4>
          <button
            v-if="historyTotal > 2"
            type="button"
            class="cm-task-more-btn"
            :aria-expanded="showAllHistory"
            @click.stop="toggleAllHistory"
          >
            {{ showAllHistory ? 'Show less' : `All ${historyTotal}` }}
          </button>
        </div>
        <ol v-if="visibleHistory.length" class="cm-task-history">
          <li v-for="ev in visibleHistory" :key="ev.id">
            <span class="cm-task-ev-who">{{ ev.actor.name }}</span>
            <span class="cm-task-ev-txt">{{ eventLabel(ev.event) }}</span>
            <span v-if="ev.reason" class="cm-task-ev-reason">{{ ev.reason }}</span>
            <span class="cm-task-when">{{ fmtTime(ev.createdAt) }}</span>
          </li>
        </ol>
        <p v-else class="cm-task-muted">No history yet.</p>
      </section>

      <p v-if="task.disclaimer" class="cm-task-disclaimer">{{ task.disclaimer }}</p>
      <div v-if="(task.sourceMessageId && sourceNum) || canRemoveTask" class="cm-task-foot">
        <button
          v-if="task.sourceMessageId && sourceNum"
          type="button"
          class="cm-task-src-btn"
          @click.stop="emit('jump-source', task.sourceMessageId!)"
        >
          From #{{ sourceNum }}
        </button>
        <button
          v-if="canRemoveTask"
          type="button"
          class="cm-btn xs danger cm-task-act-btn"
          :disabled="busy"
          @click.stop="doRemoveTask"
        >
          Remove task
        </button>
      </div>
    </div>

    <!-- INLINE ACTION FORMS (shared across front and back) -->
    <p v-if="actionError" class="cm-task-err" role="alert">{{ actionError }}</p>

    <form v-if="activeForm === 'promise'" class="cm-task-form" @click.stop @submit.prevent="submitPromise">
      <label class="cm-task-flabel" :for="`tp-${task.id}`">What you promise to do</label>
      <input
        :id="`tp-${task.id}`"
        v-model="promiseText"
        type="text"
        class="cm-field cm-task-input"
        maxlength="240"
        required
      />
      <div class="cm-task-form-acts">
        <button type="submit" class="cm-btn xs" :disabled="busy || !promiseText.trim()">
          {{ busy ? 'Saving...' : 'Promise' }}
        </button>
        <button type="button" class="cm-btn xs alt" :disabled="busy" @click="closeForm">Cancel</button>
      </div>
    </form>

    <form v-else-if="activeForm === 'handback'" class="cm-task-form" @click.stop @submit.prevent="submitHandback">
      <label class="cm-task-flabel" :for="`thb-${task.id}`">Why are you handing this back?</label>
      <textarea
        :id="`thb-${task.id}`"
        v-model="handbackNote"
        class="cm-field cm-task-input"
        rows="2"
        maxlength="2000"
        placeholder="One plain note on what still needs work"
        required
      />
      <div class="cm-task-form-acts">
        <button type="submit" class="cm-btn xs danger" :disabled="busy || !handbackNote.trim()">
          {{ busy ? 'Sending...' : 'Send back' }}
        </button>
        <button type="button" class="cm-btn xs alt" :disabled="busy" @click="closeForm">Cancel</button>
      </div>
    </form>

    <form v-else-if="activeForm === 'stuck'" class="cm-task-form" @click.stop @submit.prevent="submitStuck">
      <label class="cm-task-flabel" :for="`tst-${task.id}`">What is blocking this?</label>
      <input
        :id="`tst-${task.id}`"
        v-model="stuckText"
        type="text"
        class="cm-field cm-task-input"
        placeholder="One plain sentence saying why"
        maxlength="240"
        required
      />
      <div class="cm-task-form-acts">
        <button type="submit" class="cm-btn xs danger" :disabled="busy || !stuckText.trim()">
          {{ busy ? 'Saving...' : 'Mark stuck' }}
        </button>
        <button type="button" class="cm-btn xs alt" :disabled="busy" @click="closeForm">Cancel</button>
      </div>
    </form>

    <form v-else-if="activeForm === 'goal'" class="cm-task-form" @click.stop @submit.prevent="submitGoal">
      <label class="cm-task-flabel" :for="`tg-out-${task.id}`">How do we know it worked?</label>
      <textarea
        :id="`tg-out-${task.id}`"
        v-model="goalOutcome"
        class="cm-field cm-task-input"
        rows="2"
        maxlength="2000"
        placeholder="One sentence describing the result"
        required
      />
      <div class="cm-task-flabel">What must still be true</div>
      <div v-for="(c, idx) in goalCriteria" :key="idx" class="cm-task-crit-edit">
        <input
          v-model="c.text"
          type="text"
          class="cm-field cm-task-input"
          maxlength="2000"
          :placeholder="idx === 0 ? 'Leave blank to use the sentence above' : 'Another check'"
        />
        <div class="cm-task-crit-edit-row">
          <label class="cm-task-check-opt">
            <input v-model="c.personDecides" type="checkbox" />
            <span>A person decides</span>
          </label>
          <button
            v-if="goalCriteria.length > 1"
            type="button"
            class="cm-task-src-btn"
            @click="removeGoalCriterionRow(idx)"
          >
            Remove
          </button>
        </div>
      </div>
      <button
        v-if="goalCriteria.length < 3"
        type="button"
        class="cm-task-src-btn"
        @click="addGoalCriterionRow"
      >
        + Add another rule
      </button>
      <div class="cm-task-form-acts">
        <button type="submit" class="cm-btn xs" :disabled="busy || !goalOutcome.trim()">
          {{ busy ? 'Saving...' : 'Save goal' }}
        </button>
        <button type="button" class="cm-btn xs alt" :disabled="busy" @click="closeForm">Cancel</button>
      </div>
    </form>

    <form v-else-if="activeForm === 'handin'" class="cm-task-form" @click.stop @submit.prevent="submitHandin">
      <div class="cm-task-flabel">Hand in against each rule</div>
      <div v-for="c in task.goal?.criteria ?? []" :key="critKey(c)" class="cm-task-crit-edit">
        <div class="cm-task-crit-edit-h">{{ c.text }}</div>
        <template v-if="handinAnswers[c.name]">
          <input
            v-model="handinAnswers[c.name].answer"
            type="text"
            class="cm-field cm-task-input"
            placeholder="Answer"
            required
          />
          <input
            v-model="handinAnswers[c.name].evidence"
            type="text"
            class="cm-field cm-task-input"
            placeholder="How I checked (what I saw or tested)"
            required
          />
        </template>
      </div>
      <label class="cm-task-flabel" :for="`thi-sum-${task.id}`">Short note (optional)</label>
      <input
        :id="`thi-sum-${task.id}`"
        v-model="handinSummary"
        type="text"
        class="cm-field cm-task-input"
        placeholder="Anything the checker should know"
      />
      <div class="cm-task-form-acts">
        <button type="submit" class="cm-btn xs" :disabled="busy">
          {{ busy ? 'Handing in...' : 'Submit hand-in' }}
        </button>
        <button type="button" class="cm-btn xs alt" :disabled="busy" @click="closeForm">Cancel</button>
      </div>
    </form>
  </article>
</template>
