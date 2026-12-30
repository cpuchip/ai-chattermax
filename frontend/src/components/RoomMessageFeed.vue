<script setup lang="ts">
import type { Attachment, CardView, CustomEmoji, Message, PictureSpotRef, TaskView, User } from '../api'
import type { ResolvedGif } from '../lib/giphy'
import type { StandaloneEmojiToken } from '../lib/customEmoji'
import { safeAvatarUrl } from '../lib/avatar'
import QuestionCard from './QuestionCard.vue'
import RoomMessageRow from './RoomMessageRow.vue'
import TaskCard from './TaskCard.vue'

export type RoomFeedItem =
  | {
      kind: 'message'
      key: string
      message: Message
      grouped: boolean
      callsMe: boolean
      dayLabel?: string
      attachedTasks: TaskView[]
    }
  | { kind: 'task'; key: string; task: TaskView }
  | { kind: 'card'; key: string; card: CardView }

const props = defineProps<{
  feedItems: RoomFeedItem[]
  hasAnyItems: boolean
  hasOlder?: boolean
  loadingOlder?: boolean
  messageNumById: Map<string, number>
  firstUnreadId: string
  highlightTaskId: string
  dm: boolean
  me: User | null
  isServerOwner: boolean
  pinnedIdSet: Set<string>
  editingMsgId: string
  editDraft: string
  editSaving: boolean
  editError: string
  editConflict?: { latestBody: string; latestEditedAt: string } | null
  showEditChecking: boolean
  copiedLinkMsgId: string
  pickerFor: string
  menuFor: string
  expanded: Record<string, boolean>
  brokenAvatars: Record<string, boolean>
  failedJumboUrls: Record<string, boolean>
  useStillEmoji: boolean
  customEmojiVersion: number
  customEmojiIdMap: Map<string, CustomEmoji>
  giphyKey: string
  giphyRating: string
  tapToLoadGifs: boolean
  resolvedGifs: Record<string, ResolvedGif>
  unsentIds: Record<string, boolean>
  palette: string[]
  renderBody: (m: Message, callsMe: boolean) => string
  parseJumbo: (body: string | undefined) => StandaloneEmojiToken[] | null
}>()

const emit = defineEmits<{
  (e: 'load-older'): void
  (e: 'room-card-updated', card?: CardView): void
  (e: 'tap-message', ev: MouseEvent, m: Message): void
  (e: 'open-sheet', m: Message): void
  (e: 'open-about-card', card: { id: string; title: string }): void
  (e: 'scroll-to-msg', id: string): void
  (e: 'open-picture-spot', spot: PictureSpotRef): void
  (e: 'open-picture', m: Message, att: Attachment): void
  (e: 'update-edit-draft', value: string): void
  (e: 'edit-keydown', ev: KeyboardEvent, m: Message): void
  (e: 'save-edit', m: Message): void
  (e: 'save-edit-anyway', m: Message): void
  (e: 'keep-newer-edit'): void
  (e: 'cancel-edit'): void
  (e: 'body-click', ev: MouseEvent): void
  (e: 'toggle-fold', id: string): void
  (e: 'remove-attachment', id: string): void
  (e: 'media-load'): void
  (e: 'put-back-unsent', id: string): void
  (e: 'toggle-reaction', msgId: string, emoji: string, customName?: string): void
  (e: 'mark-failed-custom-url', url: string): void
  (e: 'open-thread', m: Message): void
  (e: 'start-reply', m: Message): void
  (e: 'toggle-picker', msgId: string): void
  (e: 'toggle-more-menu', msgId: string): void
  (e: 'pick-reaction', msgId: string, emoji: string): void
  (e: 'open-full-reaction-picker', msgId: string): void
  (e: 'open-make-task', m: Message): void
  (e: 'start-edit', m: Message): void
  (e: 'toggle-pin', m: Message): void
  (e: 'copy-link', m: Message): void
  (e: 'delete-message', m: Message): void
  (e: 'avatar-error', url: string): void
}>()

function isMineMsg(m: Message): boolean {
  return Boolean(props.me && m.senderId === props.me.id)
}

function canEditMsg(m: Message): boolean {
  return Boolean(
    props.me &&
    !m.id.startsWith('local-') &&
    !m.deletedAt &&
    m.senderKind !== 'system' &&
    m.senderId === props.me.id,
  )
}

function canDeleteMsg(m: Message): boolean {
  if (!props.me || m.id.startsWith('local-') || m.deletedAt) return false
  if (m.senderId === props.me.id && m.senderKind !== 'system') return true
  return !props.dm && props.isServerOwner
}

function canRemoveAttMsg(m: Message): boolean {
  return isMineMsg(m) || props.isServerOwner
}

function isAvatarBroken(m: Message): boolean {
  const url = safeAvatarUrl(m.senderAvatar)
  return Boolean(url && props.brokenAvatars[url])
}

function taskHighlightFor(tasks: TaskView[]): string {
  if (!props.highlightTaskId || !tasks.length) return ''
  return tasks.some((t) => t.id === props.highlightTaskId) ? props.highlightTaskId : ''
}

function onCardUpdated(card?: CardView) { emit('room-card-updated', card) }
function onTapMessage(ev: MouseEvent, m: Message) { emit('tap-message', ev, m) }
function onOpenSheet(m: Message) { emit('open-sheet', m) }
function onOpenAboutCard(card: { id: string; title: string }) { emit('open-about-card', card) }
function onScrollToMsg(id: string) { emit('scroll-to-msg', id) }
function onOpenPictureSpot(spot: PictureSpotRef) { emit('open-picture-spot', spot) }
function onOpenPicture(m: Message, att: Attachment) { emit('open-picture', m, att) }
function onUpdateEditDraft(value: string) { emit('update-edit-draft', value) }
function onEditKeydown(ev: KeyboardEvent, m: Message) { emit('edit-keydown', ev, m) }
function onSaveEdit(m: Message) { emit('save-edit', m) }
function onSaveEditAnyway(m: Message) { emit('save-edit-anyway', m) }
function onKeepNewerEdit() { emit('keep-newer-edit') }
function onCancelEdit() { emit('cancel-edit') }
function onBodyClick(ev: MouseEvent) { emit('body-click', ev) }
function onToggleFold(id: string) { emit('toggle-fold', id) }
function onRemoveAttachment(id: string) { emit('remove-attachment', id) }
function onMediaLoad() { emit('media-load') }
function onPutBackUnsent(id: string) { emit('put-back-unsent', id) }
function onToggleReaction(msgId: string, emoji: string, customName?: string) { emit('toggle-reaction', msgId, emoji, customName) }
function onMarkFailedCustomUrl(url: string) { emit('mark-failed-custom-url', url) }
function onOpenThread(m: Message) { emit('open-thread', m) }
function onStartReply(m: Message) { emit('start-reply', m) }
function onTogglePicker(msgId: string) { emit('toggle-picker', msgId) }
function onToggleMoreMenu(msgId: string) { emit('toggle-more-menu', msgId) }
function onPickReaction(msgId: string, emoji: string) { emit('pick-reaction', msgId, emoji) }
function onOpenFullReactionPicker(msgId: string) { emit('open-full-reaction-picker', msgId) }
function onOpenMakeTask(m: Message) { emit('open-make-task', m) }
function onStartEdit(m: Message) { emit('start-edit', m) }
function onTogglePin(m: Message) { emit('toggle-pin', m) }
function onCopyLink(m: Message) { emit('copy-link', m) }
function onDeleteMessage(m: Message) { emit('delete-message', m) }
function onAvatarError(url: string) { emit('avatar-error', url) }
</script>

<template>
  <div v-if="hasOlder" class="cm-load-older-bar">
    <button
      type="button"
      class="cm-load-older-btn"
      :class="{ loading: loadingOlder }"
      :aria-disabled="loadingOlder || undefined"
      @click="!loadingOlder && emit('load-older')"
    >{{ loadingOlder ? 'Loading earlier messages…' : 'Load earlier messages' }}</button>
  </div>
  <p v-if="!hasAnyItems" class="cm-empty">No transmissions yet. Say hello.</p>
  <template v-for="item in feedItems" :key="item.key">
    <div v-if="item.kind === 'task'" class="cm-task-slot">
      <TaskCard
        :task="item.task"
        :me="me"
        :highlight="highlightTaskId === item.task.id"
        :source-num="item.task.sourceMessageId ? messageNumById.get(item.task.sourceMessageId) : undefined"
        @jump-source="onScrollToMsg"
      />
    </div>
    <div v-else-if="item.kind === 'card'" class="cm-card-slot" :data-card-id="item.card.id">
      <div class="cm-room-qcard-box">
        <div v-if="item.card.title" class="cm-room-qcard-title">{{ item.card.title }}</div>
        <QuestionCard
          class="cm-room-qcard"
          :card="item.card"
          :me="me"
          direct-input
          @updated="onCardUpdated"
        />
      </div>
    </div>
    <RoomMessageRow
      v-else
      :message="item.message"
      :grouped="item.grouped"
      :calls-me="item.callsMe"
      :day-label="item.dayLabel"
      :is-mine="isMineMsg(item.message)"
      :is-first-unread="firstUnreadId === item.message.id"
      :is-pinned="!dm && pinnedIdSet.has(item.message.id)"
      :is-editing="editingMsgId === item.message.id"
      :edit-draft="editingMsgId === item.message.id ? editDraft : ''"
      :edit-saving="editingMsgId === item.message.id ? editSaving : false"
      :edit-error="editingMsgId === item.message.id ? editError : ''"
      :edit-conflict="editingMsgId === item.message.id ? (editConflict ?? null) : null"
      :show-edit-checking="editingMsgId === item.message.id ? showEditChecking : false"
      :is-expanded="Boolean(expanded[item.message.id])"
      :is-picker-open="pickerFor === item.message.id"
      :is-menu-open="menuFor === item.message.id"
      :is-copied="copiedLinkMsgId === item.message.id"
      :is-unsent="Boolean(unsentIds[item.message.id])"
      :avatar-broken="isAvatarBroken(item.message)"
      :dm="dm"
      :me="me"
      :can-edit="canEditMsg(item.message)"
      :can-delete="canDeleteMsg(item.message)"
      :can-remove-att="canRemoveAttMsg(item.message)"
      :use-still-emoji="useStillEmoji"
      :custom-emoji-version="customEmojiVersion"
      :custom-emoji-id-map="customEmojiIdMap"
      :failed-jumbo-urls="failedJumboUrls"
      :giphy-key="giphyKey"
      :giphy-rating="giphyRating"
      :tap-to-load-gifs="tapToLoadGifs"
      :resolved-gifs="resolvedGifs"
      :palette="palette"
      :attached-tasks="item.attachedTasks"
      :highlight-task-id="taskHighlightFor(item.attachedTasks)"
      :render-body="renderBody"
      :parse-jumbo="parseJumbo"
      @tap-message="onTapMessage"
      @open-sheet="onOpenSheet"
      @open-about-card="onOpenAboutCard"
      @scroll-to-msg="onScrollToMsg"
      @open-picture-spot="onOpenPictureSpot"
      @open-picture="onOpenPicture"
      @update-edit-draft="onUpdateEditDraft"
      @edit-keydown="onEditKeydown"
      @save-edit="onSaveEdit"
      @save-edit-anyway="onSaveEditAnyway"
      @keep-newer-edit="onKeepNewerEdit"
      @cancel-edit="onCancelEdit"
      @body-click="onBodyClick"
      @toggle-fold="onToggleFold"
      @remove-attachment="onRemoveAttachment"
      @media-load="onMediaLoad"
      @put-back-unsent="onPutBackUnsent"
      @toggle-reaction="onToggleReaction"
      @mark-failed-custom-url="onMarkFailedCustomUrl"
      @open-thread="onOpenThread"
      @start-reply="onStartReply"
      @toggle-picker="onTogglePicker"
      @toggle-more-menu="onToggleMoreMenu"
      @pick-reaction="onPickReaction"
      @open-full-reaction-picker="onOpenFullReactionPicker"
      @open-make-task="onOpenMakeTask"
      @start-edit="onStartEdit"
      @toggle-pin="onTogglePin"
      @copy-link="onCopyLink"
      @delete-message="onDeleteMessage"
      @avatar-error="onAvatarError"
    />
  </template>
</template>
