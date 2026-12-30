<script setup lang="ts">
// Pure answering panel for the Bridge and future round room.
// Makes no network calls of its own: takes one item and emits user taps/submits.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { CardView, Room, TaskView, User } from '../api'
import type { BridgeItem } from '../lib/bridge'
import { clearCardDraft, loadCardDraft, saveCardDraft } from '../lib/drafts'
import { renderMarkdown } from '../lib/markdown'
import QuestionCard from './QuestionCard.vue'
import TaskCard from './TaskCard.vue'
import BridgeCardTalk from './BridgeCardTalk.vue'

const props = withDefaults(defineProps<{
  item: BridgeItem
  me: User | null
  generalRoom: Room | null
  canReplyList: boolean
  remainingCount?: number
  busy?: boolean
  error?: string
  task?: TaskView | null
  taskLoading?: boolean
  taskError?: string
  listSentNote?: string
  listDraftSyncSeq?: number
  keptUnsentReply?: string
  showKeyHints?: boolean
  showTitle?: boolean
  autoFocus?: boolean
  hideBodyWhenWorking?: boolean
}>(), {
  showKeyHints: true,
  showTitle: true,
  autoFocus: false,
})

const emit = defineEmits<{
  answer: [payload: { card: CardView; choice: string; note: string; done?: () => void }]
  undo: [payload: { card: CardView }]
  later: [item: BridgeItem]
  'send-list': [payload: { item: BridgeItem; text: string; done?: () => void }]
  next: []
  close: []
  'see-in-chat': [item: BridgeItem]
  'jump-source': [messageId: string]
  'dismiss-unsent-reply': [itemId: string]
}>()

const rootEl = ref<HTMLElement | null>(null)
const questionCardRef = ref<InstanceType<typeof QuestionCard> | null>(null)
const pickedIndex = ref(-1)
const listReplyText = ref('')
const allowKeyboardSubmit = ref(false)
let readyTimer: ReturnType<typeof setTimeout> | undefined
let hydratingListDraft = false

function listDraftKey(): string {
  return props.item.id ? `list:${props.item.id}` : ''
}

function hydrateListDraft() {
  hydratingListDraft = true
  try {
    const uid = props.me?.id ?? ''
    const key = listDraftKey()
    if (!uid || !key || props.item.card || props.item.taskId) {
      listReplyText.value = ''
      return
    }
    listReplyText.value = loadCardDraft(uid, key)
  } finally {
    hydratingListDraft = false
  }
}

const ownerLabel = computed(() => props.item.owner || props.item.ownerSlug || 'the owner')
const listBodyHtml = computed(() => (props.item.text ? renderMarkdown(props.item.text) : ''))
const canSeeInChat = computed(() =>
  Boolean(props.item.openItem || (props.canReplyList && props.item.ownerSlug && props.item.ownerRoomId)),
)
const chatRoomLabel = computed(() => {
  if (props.item.roomName) return `#${props.item.roomName}`
  if (props.generalRoom?.name) return `#${props.generalRoom.name}`
  return 'the chat'
})
const siteHost = computed(() => {
  if (!props.item.link) return ''
  try {
    return new URL(props.item.link).host
  } catch {
    return ''
  }
})

function armFocus() {
  pickedIndex.value = -1
  hydrateListDraft()
  allowKeyboardSubmit.value = false
  if (readyTimer) clearTimeout(readyTimer)
  readyTimer = setTimeout(() => {
    allowKeyboardSubmit.value = true
    if (props.autoFocus) {
      void nextTick(() => {
        focusFirst()
      })
    }
  }, 0)
}

function focusFirst() {
  const active = document.activeElement
  if (active && rootEl.value?.contains(active)) return
  if (active instanceof HTMLInputElement || active instanceof HTMLTextAreaElement) return
  if (props.item.card) {
    questionCardRef.value?.focusFirstAction()
    return
  }
  const input = rootEl.value?.querySelector<HTMLElement>('.cm-bridge-reply-input')
  input?.focus()
}

onMounted(armFocus)
watch([() => props.item.id, () => props.me?.id], armFocus)
watch(() => props.listDraftSyncSeq, () => {
  hydrateListDraft()
})
watch(listReplyText, (val) => {
  if (hydratingListDraft) return
  const uid = props.me?.id ?? ''
  const key = listDraftKey()
  if (!uid || !key || props.item.card || props.item.taskId) return
  saveCardDraft(uid, key, val)
}, { flush: 'sync' })
onBeforeUnmount(() => {
  if (readyTimer) clearTimeout(readyTimer)
})

function onPanelKeydown(e: KeyboardEvent) {
  if (e.defaultPrevented) return
  const target = e.target as HTMLElement | null

  if (e.key === 'Escape') {
    e.preventDefault()
    e.stopPropagation()
    emit('close')
    return
  }

  if (!props.item.card) return
  const tag = target?.tagName
  const inTextField = tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || Boolean(target?.isContentEditable)
  if (inTextField) return

  if (e.key >= '1' && e.key <= '4') {
    const idx = Number(e.key) - 1
    if (idx < (props.item.card.choices?.length ?? 0)) {
      e.preventDefault()
      pickedIndex.value = idx
      questionCardRef.value?.focusChoice(idx)
    }
    return
  }

  if (e.key === 'Enter') {
    if (!allowKeyboardSubmit.value) {
      e.preventDefault()
      return
    }
    if (pickedIndex.value >= 0) {
      e.preventDefault()
      questionCardRef.value?.submitPickedOrWords(pickedIndex.value)
    }
  }
}

function onSubmitListReply() {
  const txt = listReplyText.value.trim()
  if (!txt || !props.canReplyList || props.busy) return
  const uid = props.me?.id ?? ''
  const key = listDraftKey()
  emit('send-list', {
    item: props.item,
    text: txt,
    done: () => {
      if (uid && key) clearCardDraft(uid, key)
      hydratingListDraft = true
      try { listReplyText.value = '' } finally { hydratingListDraft = false }
    },
  })
}

defineExpose({ focusFirst, onPanelKeydown })
</script>

<template>
  <div ref="rootEl" class="cm-bridge-answer-panel" @keydown="onPanelKeydown">
    <h3 v-if="showTitle !== false && !item.taskId" class="cm-bridge-pop-title">{{ item.title }}</h3>

    <!-- Case A: Real question card (same QuestionCard used in room and Waits for me) -->
    <template v-if="item.card">
      <QuestionCard
        ref="questionCardRef"
        :card="item.card"
        :me="me"
        direct-input
        emit-only
        :picked-index="pickedIndex"
        :show-key-hints="showKeyHints !== false"
        :external-busy="busy"
        :external-error="error"
        @answer="(p) => emit('answer', p)"
        @undo="(p) => emit('undo', p)"
        @later="() => emit('later', item)"
      />
    </template>

    <!-- Case B: Real task (same TaskCard used in room and Waits for me) -->
    <template v-else-if="item.taskId">
      <p v-if="taskLoading && !task" class="cm-bridge-pop-sub">Loading task…</p>
      <p v-else-if="taskError" class="cm-err" role="alert">{{ taskError }}</p>
      <TaskCard
        v-else-if="task"
        :task="task"
        :me="me"
        @jump-source="(mid) => emit('jump-source', mid)"
      />
      <p v-else class="cm-bridge-pop-sub">{{ item.text || 'Task details are not available right now.' }}</p>
    </template>

    <!-- Case C: Shared-list entry without a card (sends to #General; never claims "answered") -->
    <template v-else>
      <p v-if="item.level === 'roadblock'" class="cm-bridge-pop-stop">
        <strong>Stopped:</strong> {{ item.stopped || "The card doesn't say." }}
      </p>
      <div
        v-if="item.text && !hideBodyWhenWorking"
        class="cm-bridge-pop-body cm-bridge-text cm-md"
        v-html="listBodyHtml"
      />
      <p v-else-if="hideBodyWhenWorking" class="cm-bridge-pop-sub">Working on this card now.</p>
      <p v-if="item.shortened" class="cm-hint">This text was shortened.</p>

      <form v-if="canReplyList && generalRoom" class="cm-bridge-reply-form" @submit.prevent="onSubmitListReply">
        <div class="cm-bridge-reply-row">
          <input
            v-model="listReplyText"
            type="text"
            class="cm-bridge-reply-input"
            :placeholder="`Write to ${ownerLabel}…`"
            :aria-label="`Write to ${ownerLabel}`"
            :disabled="busy"
          />
          <button type="submit" class="cm-btn sm cm-bridge-send-answer" :disabled="busy || !listReplyText.trim()">Send</button>
          <button type="button" class="cm-qcard-quiet cm-qcard-later" :disabled="busy" @click="emit('later', item)">Later</button>
        </div>
        <p class="cm-bridge-reply-note" role="status">
          {{ listSentNote || `Goes to ${ownerLabel} in #${generalRoom.name}` }}
        </p>
        <div v-if="keptUnsentReply" class="cm-bridge-reply-kept" role="status">
          <span class="cm-bridge-reply-kept-txt">{{ keptUnsentReply }}</span>
          <button
            type="button"
            class="cm-btn xs alt"
            @click="emit('dismiss-unsent-reply', item.id)"
          >Discard</button>
        </div>
      </form>
    </template>

    <BridgeCardTalk
      :item="item"
      :general-room="generalRoom"
    />

    <div v-if="canSeeInChat || siteHost" class="cm-bridge-answer-foot">
      <button
        v-if="canSeeInChat"
        type="button"
        class="cm-link cm-bridge-see-chat cm-bridge-answer"
        @click="emit('see-in-chat', item)"
      >See it in the chat<template v-if="item.openItem"> ({{ chatRoomLabel }})</template></button>
      <a
        v-if="siteHost"
        class="cm-bridge-agent-link"
        :href="item.link"
        target="_blank"
        rel="noopener noreferrer"
      >For agents: the task on {{ siteHost }}</a>
    </div>
  </div>
</template>
