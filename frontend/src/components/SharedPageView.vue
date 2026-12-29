<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import type { SharedLineView } from '../api'
import { actions, state } from '../store'

const page = computed(() => state.sharedPage)
const busy = ref(false)
const confirmStop = ref(false)

watch(() => page.value?.trialState, (st) => {
  if (st === 'ended') confirmStop.value = false
})

const teamFreshnessLines = computed(() => {
  const teams = page.value?.teams ?? []
  const out: string[] = []
  for (const t of teams) {
    if (t.copyAge === 'today') {
      out.push(`${t.teamName}'s copy is from today`)
    } else if (t.copyAge === 'older') {
      out.push(`${t.teamName}'s copy is older than a day`)
    }
  }
  return out
})

function withLabel(line: SharedLineView): string {
  const sender = line.teamName || 'Team'
  if (line.with === 'both') return `From ${sender} · Both teams`
  if (line.with === 'them') return `From ${sender} · With the other team`
  return sender
}

function stateLabel(st: string): string {
  switch (st) {
    case 'waiting': return 'Waiting'
    case 'working': return 'Working'
    case 'planned': return 'Planned'
    case 'done': return 'Done'
    case 'no_longer_shared': return 'No longer shared'
    default: return st
  }
}

function waitsLabel(w: string): string {
  switch (w) {
    case 'a_person': return 'Waits for: a person'
    case 'the_other_team': return 'Waits for: the other team'
    case 'a_computer': return 'Waits for: a computer'
    default: return 'Waits for: nobody'
  }
}

function askAbout(line: SharedLineView) {
  actions.openDraftInChat(`${line.title}: `)
}

async function castKeep() {
  if (busy.value) return
  confirmStop.value = false
  busy.value = true
  try {
    await actions.voteSharedTrial('keep')
  } finally {
    busy.value = false
  }
}

function requestStop() {
  confirmStop.value = true
}

function cancelStop() {
  confirmStop.value = false
}

async function confirmStopNow() {
  if (busy.value) return
  busy.value = true
  try {
    await actions.stopSharedPage()
    confirmStop.value = false
  } finally {
    busy.value = false
  }
}

function onKey(e: KeyboardEvent) {
  if (e.key !== 'Escape' || e.defaultPrevented) return
  const target = e.target as HTMLElement | null
  if (target) {
    const tag = target.tagName
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable) return
  }
  if (confirmStop.value) {
    confirmStop.value = false
    return
  }
  actions.openChat()
}

onMounted(() => {
  window.addEventListener('keydown', onKey)
  if (!state.sharedPage && state.currentServerId && !state.sharedLoading) {
    void actions.loadSharedPage()
  }
})

onUnmounted(() => {
  window.removeEventListener('keydown', onKey)
})
</script>

<template>
  <section class="cm-main cm-shared" aria-labelledby="cm-shared-heading">
    <div class="cm-shared-inner">
      <header class="cm-shared-head">
        <h1 id="cm-shared-heading" class="cm-shared-title">What we're building</h1>
        <div class="cm-shared-head-acts">
          <button
            v-if="page && page.trialState !== 'ended' && page.canDecideTrial && page.trialState !== 'review' && !confirmStop"
            type="button"
            class="cm-btn sm danger cm-shared-stop-btn"
            :disabled="busy"
            @click="requestStop"
          >Stop sharing</button>
          <button type="button" class="cm-btn sm alt cm-shared-back" @click="actions.openChat()">Back to chat</button>
        </div>
      </header>

      <p v-if="state.sharedLoading && !page" class="cm-shared-status" role="status">Loading…</p>
      <p v-else-if="state.sharedError" class="cm-err cm-shared-err" role="alert">{{ state.sharedError }}</p>

      <div v-else-if="page?.trialState === 'ended'" class="cm-shared-ended-box" role="status">
        <p class="cm-shared-ended">This trial has ended</p>
      </div>

      <template v-else-if="page">
        <div class="cm-shared-banner" role="region" aria-label="Shared page notice">
          <p class="cm-shared-notice-main">Everybody on this server can read this page.</p>
          <template v-if="teamFreshnessLines.length">
            <p v-for="(lineText, idx) in teamFreshnessLines" :key="idx" class="cm-shared-freshness">{{ lineText }}</p>
          </template>
          <p v-else class="cm-shared-freshness">No lines shared yet.</p>
          <p class="cm-shared-retention">What was read stays read. Our backups keep a copy, and there is no end date for that yet.</p>
        </div>

        <section
          v-if="page.trialState === 'review' && page.canDecideTrial"
          class="cm-shared-trial"
          aria-label="One-week trial check"
        >
          <h2 class="cm-shared-trial-h">One week is up</h2>
          <p class="cm-shared-trial-p">
            <template v-if="page.reviewUntilWeekday">Open until {{ page.reviewUntilWeekday }}. </template>
            Keep this page, or stop sharing? Both people must say keep, or the page closes and the lines are removed.
          </p>
          <p v-if="page.myVote === 'keep'" class="cm-shared-trial-status" role="status">
            You chose Keep it. Waiting for the other person.
          </p>
          <div v-if="!confirmStop" class="cm-shared-trial-acts">
            <button
              type="button"
              class="cm-btn sm cm-shared-vote-btn"
              :disabled="busy"
              :aria-pressed="page.myVote === 'keep'"
              @click="castKeep"
            >Keep it</button>
            <button
              type="button"
              class="cm-btn sm danger cm-shared-vote-btn"
              :disabled="busy"
              @click="requestStop"
            >Stop sharing</button>
          </div>
        </section>

        <section
          v-if="confirmStop && page.canDecideTrial"
          class="cm-shared-stop-confirm"
          role="alertdialog"
          aria-label="Confirm stopping shared page"
        >
          <p class="cm-shared-stop-warn">The lines go away for everybody. This can't be taken back.</p>
          <div class="cm-shared-trial-acts">
            <button
              type="button"
              class="cm-btn sm danger cm-shared-vote-btn cm-shared-confirm-go"
              :disabled="busy"
              @click="confirmStopNow"
            >Stop sharing</button>
            <button
              type="button"
              class="cm-btn sm alt cm-shared-vote-btn cm-shared-confirm-cancel"
              :disabled="busy"
              @click="cancelStop"
            >Not now</button>
          </div>
        </section>

        <p v-if="!page.lines.length" class="cm-shared-empty">Nothing is shared on this server right now.</p>

        <ol v-else class="cm-shared-list" aria-label="Shared lines">
          <li
            v-for="line in page.lines"
            :key="line.ref"
            class="cm-shared-card"
            :class="[
              `is-${line.state}`,
              { 'is-waits-person': line.waits === 'a_person' && line.state !== 'done' && line.state !== 'no_longer_shared' },
            ]"
            :data-ref="line.ref"
          >
            <div class="cm-shared-card-top">
              <h2 class="cm-shared-line-title">{{ line.title }}</h2>
              <span class="cm-shared-state">{{ stateLabel(line.state) }}</span>
            </div>

            <p class="cm-shared-meta">
              <span>{{ withLabel(line) }}</span>
              <span aria-hidden="true"> · </span>
              <span>{{ waitsLabel(line.waits) }}</span>
            </p>

            <div v-if="line.question" class="cm-shared-q">
              <p class="cm-shared-q-text">{{ line.question.text }}</p>
              <ul class="cm-shared-choices" aria-label="Choices">
                <li v-for="(ch, idx) in line.question.choices" :key="idx" class="cm-shared-choice">{{ ch }}</li>
              </ul>
              <div class="cm-shared-against">
                <h3 class="cm-shared-against-h">What speaks against it</h3>
                <p class="cm-shared-against-p">{{ line.question.against }}</p>
              </div>
              <p class="cm-shared-q-owner">{{ line.teamName }} asks this on its own board.</p>
            </div>

            <ul v-if="line.notes.length" class="cm-shared-notes" aria-label="Notes">
              <li v-for="(n, idx) in line.notes" :key="idx" class="cm-shared-note">{{ n.text }}</li>
            </ul>

            <div class="cm-shared-card-foot">
              <button
                type="button"
                class="cm-btn sm alt cm-shared-ask"
                @click="askAbout(line)"
              >Ask about it</button>
            </div>
          </li>
        </ol>
      </template>
    </div>
  </section>
</template>
