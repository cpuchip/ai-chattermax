<script setup lang="ts">
import { computed } from 'vue'
import { state } from '../../store'
import { callState, isInCall, joinCall } from '../../lib/callSession'

const props = withDefaults(defineProps<{
  roomId: string
  roomName: string
  variant?: 'header' | 'banner' | 'menu'
}>(), {
  variant: 'header',
})

const emit = defineEmits<{
  (e: 'chosen'): void
}>()

const roomCall = computed(() => state.roomCalls[props.roomId] ?? null)
const participants = computed(() => roomCall.value?.participants ?? [])
const inThisCall = computed(() => isInCall() && callState.roomId === props.roomId)
const isFull = computed(() => !inThisCall.value && participants.value.length >= (roomCall.value?.maxParticipants ?? 4))

const namesLine = computed(() => {
  const names = participants.value.map((p) => p.displayName || 'Someone')
  if (names.length === 0) return ''
  if (names.length === 1) return `${names[0]} is in a call.`
  if (names.length === 2) return `${names[0]} and ${names[1]} are in a call.`
  return `${names.slice(0, -1).join(', ')}, and ${names[names.length - 1]} are in a call.`
})

function onTapCall() {
  emit('chosen')
  if (inThisCall.value) return
  void joinCall(props.roomId, props.roomName)
}
</script>

<template>
  <template v-if="state.callsEnabled && roomId">
    <button
      v-if="variant === 'header'"
      type="button"
      class="cm-btn xs cm-call-btn"
      :class="{ active: inThisCall, live: !inThisCall && participants.length > 0 }"
      :disabled="isFull || inThisCall"
      data-testid="room-call-btn"
      :title="isFull ? 'The call is full (4)' : (inThisCall ? 'In this call' : 'Start or join call')"
      @click="onTapCall"
    >
      {{ inThisCall ? 'In call' : (isFull ? 'Call full (4)' : (participants.length > 0 ? `Join call (${participants.length})` : 'Call')) }}
    </button>

    <button
      v-else-if="variant === 'menu'"
      type="button"
      class="cm-ch-menu-item"
      role="menuitem"
      :disabled="isFull || inThisCall"
      @click="onTapCall"
    >
      📞 {{ inThisCall ? 'In call' : (isFull ? 'The call is full (4)' : (participants.length > 0 ? `Join call (${participants.length})` : 'Call')) }}
    </button>

    <div
      v-else-if="variant === 'banner' && participants.length > 0 && !inThisCall"
      class="cm-call-join-banner"
      role="status"
      aria-live="polite"
      data-testid="call-join-banner"
    >
      <span class="cm-call-join-text">{{ namesLine }}</span>
      <span v-if="isFull" class="cm-call-full-tag">The call is full (4)</span>
      <button
        v-else
        type="button"
        class="cm-btn xs cm-call-join-btn"
        data-testid="call-banner-join"
        @click="onTapCall"
      >Join</button>
    </div>
  </template>
</template>
