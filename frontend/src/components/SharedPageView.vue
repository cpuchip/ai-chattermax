<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import type { SharedLineView } from '../api'
import { actions, state } from '../store'

const page = computed(() => state.sharedPage)
const voting = ref(false)

const freshnessText = computed(() => {
  const age = page.value?.copyAge ?? 'none'
  if (age === 'today') return 'Our copy is from today'
  if (age === 'older') return 'Our copy is older than a day'
  return 'No lines shared yet.'
})

function withLabel(line: SharedLineView): string {
  if (line.with === 'both') return 'Both teams'
  if (line.with === 'them') return 'Other team'
  return line.teamName || 'Team'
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

async function castVote(choice: 'keep' | 'let_go') {
  if (voting.value) return
  voting.value = true
  try {
    await actions.voteSharedTrial(choice)
  } finally {
    voting.value = false
  }
}

function onKey(e: KeyboardEvent) {
  if (e.key !== 'Escape' || e.defaultPrevented) return
  const target = e.target as HTMLElement | null
  if (target) {
    const tag = target.tagName
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable) return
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
        <button type="button" class="cm-btn sm alt cm-shared-back" @click="actions.openChat()">Back to chat</button>
      </header>

      <p v-if="state.sharedLoading && !page" class="cm-shared-status" role="status">Loading…</p>
      <p v-else-if="state.sharedError" class="cm-err cm-shared-err" role="alert">{{ state.sharedError }}</p>

      <div v-else-if="page?.trialState === 'ended'" class="cm-shared-ended-box" role="status">
        <p class="cm-shared-ended">This trial has ended</p>
      </div>

      <template v-else-if="page">
        <div class="cm-shared-banner" role="region" aria-label="Shared page notice">
          <p class="cm-shared-notice-main">Everybody on this server can read this page.</p>
          <p class="cm-shared-freshness">{{ freshnessText }}</p>
          <p class="cm-shared-retention">What was read stays read. Chat backups are kept for 30 days.</p>
        </div>

        <section v-if="page.trialState === 'review'" class="cm-shared-trial" aria-label="One-week trial check">
          <h2 class="cm-shared-trial-h">One week is up</h2>
          <p class="cm-shared-trial-p">
            Keep this page, or let it go? Both people must say keep, or the page closes and the lines are removed.
          </p>
          <p v-if="page.myVote === 'keep'" class="cm-shared-trial-status" role="status">
            You chose Keep it. Waiting for the other person.
          </p>
          <div class="cm-shared-trial-acts">
            <button
              type="button"
              class="cm-btn sm cm-shared-vote-btn"
              :disabled="voting"
              :aria-pressed="page.myVote === 'keep'"
              @click="castVote('keep')"
            >Keep it</button>
            <button
              type="button"
              class="cm-btn sm danger cm-shared-vote-btn"
              :disabled="voting"
              :aria-pressed="page.myVote === 'let_go'"
              @click="castVote('let_go')"
            >Let it go</button>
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
