<script setup lang="ts">
import { computed } from 'vue'
import { state } from '../store'
import {
  voiceState,
  approveAndDownloadVoiceModel,
  dismissVoiceConsent,
  applySuggestion,
  clearSuggestions,
  sendCountdownNow,
  stopCountdown,
  retryVoiceTranscription,
  dismissVoiceError,
} from '../lib/voiceSession'

const props = defineProps<{
  channelId: string
  threadRootId?: string
  cardKey?: string
}>()

const matchesScope = computed(() => {
  const tr = props.threadRootId || ''
  const ck = props.cardKey || ''
  return (
    voiceState.targetChannelId === props.channelId &&
    voiceState.targetThreadRootId === tr &&
    voiceState.targetCardKey === ck
  )
})

const showConsent = computed(() => voiceState.needsConsent && matchesScope.value)
const showStatus = computed(() =>
  matchesScope.value &&
  (voiceState.phase === 'opening' || voiceState.phase === 'listening' || voiceState.phase === 'trailing' || voiceState.phase === 'transcribing'),
)
const showError = computed(() =>
  matchesScope.value &&
  Boolean(voiceState.errorText) &&
  (voiceState.phase === 'error' || (voiceState.canRetry && voiceState.phase === 'idle')),
)
const showNotice = computed(() =>
  matchesScope.value &&
  Boolean(voiceState.noticeText) &&
  (voiceState.phase === 'idle' || voiceState.phase === 'error'),
)
const showSuggestions = computed(() =>
  voiceState.suggestions.length > 0 &&
  voiceState.suggestionsChannelId === props.channelId &&
  voiceState.suggestionsThreadRootId === (props.threadRootId || '') &&
  voiceState.suggestionsCardKey === (props.cardKey || ''),
)
const showCountdown = computed(() =>
  voiceState.countdownActive &&
  voiceState.countdownChannelId === props.channelId &&
  voiceState.countdownThreadRootId === (props.threadRootId || '') &&
  voiceState.countdownCardKey === (props.cardKey || ''),
)
const countdownSec = computed(() => Math.max(1, Math.ceil(voiceState.countdownRemainingMs / 1000)))
const downloadLabel = computed(() => {
  if (!voiceState.downloadingModel) return 'Download and enable'
  if (voiceState.downloadLoadedMB > 0) {
    const total = voiceState.downloadTotalMB || state.voiceDownloadMB || 70
    const shown = Math.min(total, Math.round(voiceState.downloadLoadedMB))
    return `Downloading… ${shown} / ${total} MB`
  }
  return 'Downloading…'
})
</script>

<template>
  <div v-if="showConsent" class="cm-voice-card" role="dialog" aria-label="Download voice model">
    <div class="cm-voice-card-txt">
      <strong>Enable hold to talk</strong>
      <p>
        Downloads about {{ state.voiceDownloadMB || 70 }} MB once from this server so speech is transcribed in your browser.
        The recording stays in your browser.
      </p>
      <p v-if="voiceState.consentError" class="cm-voice-err" role="alert">{{ voiceState.consentError }}</p>
    </div>
    <div class="cm-voice-card-acts">
      <button type="button" class="cm-voice-act primary" :disabled="voiceState.downloadingModel" @click="approveAndDownloadVoiceModel">
        {{ downloadLabel }}
      </button>
      <button type="button" class="cm-voice-act" :disabled="voiceState.downloadingModel" @click="dismissVoiceConsent">
        Cancel
      </button>
    </div>
  </div>

  <div v-if="showStatus" class="cm-voice-status" :class="{ listening: voiceState.phase === 'listening' }" role="status" aria-live="polite">
    <span class="cm-voice-dot" aria-hidden="true" />
    <span>{{ voiceState.statusText }}</span>
    <span v-if="voiceState.warnSecondsLeft > 0" class="cm-voice-warn">{{ voiceState.warnSecondsLeft }}s left</span>
  </div>

  <div v-if="showNotice" class="cm-voice-status" role="status" aria-live="polite">
    <span>{{ voiceState.noticeText }}</span>
  </div>

  <div v-if="showError" class="cm-voice-card cm-voice-err-card" role="alert">
    <span>{{ voiceState.errorText }}</span>
    <div class="cm-voice-card-acts">
      <button v-if="voiceState.canRetry" type="button" class="cm-voice-act primary" @click="retryVoiceTranscription">Try again</button>
      <button type="button" class="cm-voice-act" @click="dismissVoiceError">Dismiss</button>
    </div>
  </div>

  <div v-if="showSuggestions" class="cm-voice-suggest" role="region" aria-label="Name suggestions">
    <span class="cm-voice-suggest-lbl">Did you mean:</span>
    <button
      v-for="s in voiceState.suggestions"
      :key="s.id"
      type="button"
      class="cm-voice-chip"
      @click="applySuggestion(s.id)"
    >{{ s.replacement }}</button>
    <button type="button" class="cm-voice-chip dismiss" aria-label="Keep as heard" @click="clearSuggestions">Keep as heard</button>
  </div>

  <div v-if="showCountdown" class="cm-voice-countdown" role="status" aria-live="polite">
    <span>Sending in {{ countdownSec }}s… Press Escape or any key to stop.</span>
    <div class="cm-voice-card-acts">
      <button type="button" class="cm-voice-act primary" data-voice-send-now @click="sendCountdownNow">Send now</button>
      <button type="button" class="cm-voice-act" @click="stopCountdown('button')">Stop</button>
    </div>
  </div>
</template>

<style scoped>
.cm-voice-card,
.cm-voice-status,
.cm-voice-suggest,
.cm-voice-countdown {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
  padding: 8px 12px;
  margin: 0 12px 6px;
  border-radius: 10px;
  font-size: 13px;
  background: rgba(17, 29, 49, 0.94);
  border: 1px solid rgba(212, 168, 83, 0.45);
  color: var(--ship-ink, #f4f1e8);
}
.cm-voice-card-txt p {
  margin: 4px 0 0;
  font-size: 12px;
  color: rgba(244, 241, 232, 0.85);
}
.cm-voice-card-acts {
  display: flex;
  gap: 6px;
  flex-shrink: 0;
}
.cm-voice-act {
  border: 1px solid rgba(212, 168, 83, 0.45);
  background: transparent;
  color: inherit;
  border-radius: 8px;
  min-height: 44px;
  padding: 8px 14px;
  font-size: 13px;
  cursor: pointer;
}
.cm-voice-act.primary {
  background: #d4a853;
  color: #0b1322;
  border-color: #d4a853;
  font-weight: 600;
}
.cm-voice-act:disabled {
  opacity: 0.6;
  cursor: default;
}
.cm-voice-status {
  justify-content: flex-start;
  border-color: rgba(56, 178, 172, 0.45);
}
.cm-voice-status.listening {
  border-color: #f0c96b;
  box-shadow: 0 0 0 2px rgba(240, 201, 107, 0.28);
}
.cm-voice-dot {
  width: 9px;
  height: 9px;
  border-radius: 50%;
  background: #38b2ac;
  flex-shrink: 0;
}
.cm-voice-status.listening .cm-voice-dot {
  background: #f0c96b;
}
.cm-voice-warn {
  margin-left: auto;
  font-weight: 600;
  color: #f0c96b;
}
.cm-voice-err-card,
.cm-voice-err {
  border-color: rgba(245, 101, 101, 0.6);
  color: #feb2b2;
}
.cm-voice-suggest {
  justify-content: flex-start;
}
.cm-voice-suggest-lbl {
  font-size: 12px;
  color: rgba(244, 241, 232, 0.8);
}
.cm-voice-chip {
  border: 1px solid rgba(212, 168, 83, 0.55);
  background: rgba(212, 168, 83, 0.14);
  color: #f7dfa0;
  border-radius: 999px;
  padding: 3px 10px;
  font-size: 12px;
  cursor: pointer;
}
.cm-voice-chip.dismiss {
  border-color: rgba(244, 241, 232, 0.25);
  background: transparent;
  color: rgba(244, 241, 232, 0.78);
}
.cm-voice-countdown {
  border-color: #d4a853;
  background: rgba(212, 168, 83, 0.16);
}
</style>
