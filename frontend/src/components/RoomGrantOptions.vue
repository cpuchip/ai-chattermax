<script setup lang="ts">
import { computed } from 'vue'
import type { WriteMode } from '../api'

export interface RoomGrantChoice {
  writeMode: WriteMode
  respondPolicy: string // '' means same as agent's own setting
}

const props = withDefaults(defineProps<{
  modelValue: RoomGrantChoice
  disabled?: boolean
}>(), {
  disabled: false,
})

const emit = defineEmits<{
  'update:modelValue': [value: RoomGrantChoice]
}>()

const summary = computed(() => {
  const modeLabel = props.modelValue.writeMode === 'read'
    ? 'Read only'
    : props.modelValue.writeMode === 'react'
      ? 'Read and react'
      : 'Read and write'
  const policyLabels: Record<string, string> = {
    '': 'Same as agent',
    mentioned: 'Only when named',
    all: 'Every message',
    judgment: 'Its own judgment',
    passive: 'Passive',
  }
  const policyLabel = policyLabels[props.modelValue.respondPolicy] ?? 'Same as agent'
  return `${modeLabel} · ${policyLabel}`
})

function setWriteMode(mode: WriteMode) {
  emit('update:modelValue', { ...props.modelValue, writeMode: mode })
}

function setRespondPolicy(policy: string) {
  emit('update:modelValue', { ...props.modelValue, respondPolicy: policy })
}
</script>

<template>
  <details class="cm-grant-opts">
    <summary class="cm-grant-summary">{{ summary }}</summary>
    <div class="cm-grant-grid">
      <label class="cm-grant-field">
        <span class="cm-grant-lbl">May</span>
        <select
          class="cm-select cm-grant-sel"
          :value="modelValue.writeMode"
          :disabled="disabled"
          @change="setWriteMode(($event.target as HTMLSelectElement).value as WriteMode)"
        >
          <option value="write">Read and write</option>
          <option value="react">Read and react</option>
          <option value="read">Read only</option>
        </select>
      </label>
      <label class="cm-grant-field">
        <span class="cm-grant-lbl">Responds to</span>
        <select
          class="cm-select cm-grant-sel"
          :value="modelValue.respondPolicy"
          :disabled="disabled"
          @change="setRespondPolicy(($event.target as HTMLSelectElement).value)"
        >
          <option value="">Same as agent</option>
          <option value="mentioned">Only when named</option>
          <option value="all">Every message</option>
          <option value="judgment">Its own judgment</option>
          <option value="passive">Passive</option>
        </select>
      </label>
    </div>
  </details>
</template>

<style scoped>
.cm-grant-opts {
  margin-top: 4px;
  font-size: 12px;
}
.cm-grant-summary {
  cursor: pointer;
  color: var(--ship-muted);
  user-select: none;
  padding: 2px 0;
}
.cm-grant-grid {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 6px;
}
.cm-grant-field {
  display: flex;
  flex-direction: column;
  gap: 2px;
  flex: 1 1 140px;
}
.cm-grant-lbl {
  font-size: 11px;
  color: var(--ship-muted);
}
.cm-grant-sel {
  font-size: 12px;
  padding: 4px 8px;
  min-height: 36px;
}
</style>
