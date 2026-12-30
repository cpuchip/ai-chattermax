<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { Attachment, CustomEmoji, Message, PictureSpotRef, TaskView, User } from '../api'
import type { ResolvedGif } from '../lib/giphy'
import type { StandaloneEmojiToken } from '../lib/customEmoji'
import { customEmojiUrl, parseCustomEmojiReactionId } from '../lib/customEmoji'
import { getAnimatedEmoji } from '../lib/animatedEmoji'
import { safeAvatarUrl } from '../lib/avatar'
import { formatSystemNoticeForPerson } from '../lib/cardWire'
import AnimatedEmoji from './AnimatedEmoji.vue'
import AttachmentList from './AttachmentList.vue'
import TaskCard from './TaskCard.vue'

interface ReactionChip {
  emoji: string
  count: number
  mine: boolean
  names: string[]
  customName?: string
  customUrl?: string
  title: string
}

const props = defineProps<{
  message: Message
  grouped: boolean
  callsMe: boolean
  dayLabel?: string
  isMine: boolean
  isFirstUnread: boolean
  isPinned: boolean
  isEditing: boolean
  editDraft: string
  editSaving: boolean
  editError: string
  editConflict?: { latestBody: string; latestEditedAt: string } | null
  showEditChecking: boolean
  isExpanded: boolean
  isPickerOpen: boolean
  isMenuOpen: boolean
  isCopied: boolean
  isUnsent: boolean
  avatarBroken: boolean
  dm: boolean
  me: User | null
  canEdit: boolean
  canDelete: boolean
  canRemoveAtt: boolean
  useStillEmoji: boolean
  customEmojiVersion: number
  customEmojiIdMap: Map<string, CustomEmoji>
  failedJumboUrls: Record<string, boolean>
  giphyKey: string
  giphyRating: string
  tapToLoadGifs: boolean
  resolvedGifs: Record<string, ResolvedGif>
  palette: string[]
  attachedTasks: TaskView[]
  highlightTaskId: string
  renderBody: (m: Message, callsMe: boolean) => string
  parseJumbo: (body: string | undefined) => StandaloneEmojiToken[] | null
}>()

const emit = defineEmits<{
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

const isSystem = computed(() => Boolean(props.message.systemNotice || props.message.senderKind === 'system'))
const isLocal = computed(() => props.message.id.startsWith('local-'))
const avatarUrl = computed(() => safeAvatarUrl(props.message.senderAvatar))
const senderInitial = computed(() => props.message.sender[0]?.toUpperCase() ?? '?')
const timeLabel = computed(() => new Date(props.message.ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }))
const editedTitle = computed(() => (props.message.editedAt ? 'Edited ' + new Date(props.message.editedAt).toLocaleString() : ''))

const moreBtnRef = ref<HTMLElement | null>(null)
const morePopRef = ref<HTMLElement | null>(null)
const menuOpenUp = ref(false)

watch(
  () => props.isMenuOpen,
  (open) => {
    if (!open) {
      menuOpenUp.value = false
      return
    }
    const btn = moreBtnRef.value
    const pop = morePopRef.value
    if (!btn || !pop) return
    const feed = btn.closest('.cm-msgs, .cm-feed')
    const bounds = feed
      ? feed.getBoundingClientRect()
      : { top: 0, bottom: window.innerHeight || 768 }
    const btnRect = btn.getBoundingClientRect()
    const popH = pop.getBoundingClientRect().height || pop.offsetHeight || 200
    const spaceBelow = bounds.bottom - btnRect.bottom
    const spaceAbove = btnRect.top - bounds.top
    menuOpenUp.value = spaceBelow < popH + 8 && spaceAbove > spaceBelow
  },
  { flush: 'post', immediate: true },
)

function formatSystemNoticeBody(body: string, ts?: string): string {
  if (!body || !body.includes(' UTC')) return body
  const anchor = ts ? new Date(ts) : new Date()
  if (Number.isNaN(anchor.getTime())) return body
  return body.replace(/\b(\d{1,2}):(\d{2}) UTC\b/g, (_m, hh: string, mm: string) => {
    const h = Number(hh)
    const min = Number(mm)
    if (h < 0 || h > 23 || min < 0 || min > 59) return _m
    const d = new Date(Date.UTC(anchor.getUTCFullYear(), anchor.getUTCMonth(), anchor.getUTCDate(), h, min, 0))
    if (d.getTime() < anchor.getTime() - 60_000) d.setUTCDate(d.getUTCDate() + 1)
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  })
}

const systemNoticeText = computed(() =>
  isSystem.value ? formatSystemNoticeBody(formatSystemNoticeForPerson(props.message), props.message.ts) : '',
)

const jumboTokens = computed(() => {
  // Depend on customEmojiVersion so custom-emoji loads refresh jumbo tokens.
  void props.customEmojiVersion
  void props.useStillEmoji
  if (!props.message.body || props.message.deletedAt || isSystem.value) return null
  return props.parseJumbo(props.message.body)
})

const renderedBodyHtml = computed(() => {
  void props.customEmojiVersion
  void props.useStillEmoji
  if (!props.message.body || props.message.deletedAt || isSystem.value || jumboTokens.value) return ''
  return props.renderBody(props.message, props.callsMe)
})

const isLong = computed(() => {
  const b = props.message.body
  if (!b) return false
  return b.length > 700 || b.split('\n').length > 10
})

const lines = computed(() => (props.message.body ? props.message.body.split('\n').length : 0))
const isLongAgent = computed(() => props.message.senderKind === 'persona' && (props.message.body?.length ?? 0) > 120)

const reactionChips = computed<ReactionChip[]>(() => {
  void props.customEmojiVersion
  const by = new Map<string, ReactionChip>()
  for (const r of props.message.reactions ?? []) {
    const cid = parseCustomEmojiReactionId(r.emoji)
    let customName: string | undefined
    let customUrl: string | undefined
    if (cid) {
      if (props.dm) continue
      const entry = props.customEmojiIdMap.get(cid)
      if (!entry) continue
      const url = customEmojiUrl(entry, props.useStillEmoji)
      if (!url) continue
      customName = entry.name
      customUrl = url
    }
    const c = by.get(r.emoji) ?? {
      emoji: r.emoji,
      count: 0,
      mine: false,
      names: [],
      customName,
      customUrl,
      title: '',
    }
    c.count++
    c.names.push(r.reactor)
    if (props.me && r.reactorId === props.me.id) c.mine = true
    by.set(r.emoji, c)
  }
  for (const c of by.values()) {
    c.title = c.customName ? `:${c.customName}: — ${c.names.join(', ')}` : c.names.join(', ')
  }
  return [...by.values()]
})

function onAvatarError() {
  if (avatarUrl.value) emit('avatar-error', avatarUrl.value)
}

function onEditInput(ev: Event) {
  emit('update-edit-draft', (ev.target as HTMLTextAreaElement).value)
}

function onOpenPicture(att: Attachment) {
  emit('open-picture', props.message, att)
}

function onOpenSpot() {
  if (props.message.pictureSpot) emit('open-picture-spot', props.message.pictureSpot)
}

function onJumpSource(id: string) {
  emit('scroll-to-msg', id)
}

function onRemoveAtt(id: string) {
  emit('remove-attachment', id)
}

function onMediaLoad() {
  emit('media-load')
}
</script>

<template>
  <div v-if="dayLabel" class="cm-day-line" role="separator"><span>{{ dayLabel }}</span></div>
  <div v-if="isFirstUnread" class="cm-unread-line" role="separator"><span>New messages</span></div>
  <div v-if="isSystem" :data-msg-id="message.id" class="cm-sysline" role="status">
    <span class="cm-sysline-txt">{{ systemNoticeText }}</span>
    <span class="cm-time">{{ timeLabel }}</span>
    <span v-if="message.num" class="cm-msg-num">#{{ message.num }}</span>
  </div>
  <div v-else :data-msg-id="message.id" class="cm-msg" :class="{ mine: isMine, grouped, 'calls-me': callsMe, editing: isEditing }" @click="emit('tap-message', $event, message)">
    <div class="cm-ava" :class="{ persona: message.senderKind === 'persona' }">
      <img
        v-if="avatarUrl && !avatarBroken"
        :src="avatarUrl"
        alt=""
        class="cm-ava-img"
        @error="onAvatarError"
      />
      <template v-else>{{ message.senderKind === 'persona' ? '◆' : senderInitial }}</template>
    </div>
    <div class="cm-body">
      <div class="cm-meta">
        <span class="cm-ava-inline" :class="{ persona: message.senderKind === 'persona' }" aria-hidden="true">
          <img
            v-if="avatarUrl && !avatarBroken"
            :src="avatarUrl"
            alt=""
            class="cm-ava-img"
            @error="onAvatarError"
          />
          <template v-else>{{ message.senderKind === 'persona' ? '◆' : senderInitial }}</template>
        </span>
        <span class="cm-who" :class="{ persona: message.senderKind === 'persona' }">{{ message.sender }}</span>
        <span v-if="message.senderKind === 'persona'" class="cm-badge">agent</span>
        <span class="cm-time">{{ timeLabel }}</span>
        <span v-if="callsMe" class="cm-calls-me-badge" title="Calls you"><span aria-hidden="true">@</span><span class="sr-only">calls you</span></span>
        <span v-if="message.num" class="cm-msg-num">#{{ message.num }}</span>
        <button
          v-if="!isLocal && !message.deletedAt"
          type="button"
          class="cm-msg-a11y-more"
          aria-label="Message actions"
          title="Message actions"
          @click.stop="emit('open-sheet', message)"
        >⋯</button>
        <span v-if="message.editedAt && !message.deletedAt" class="cm-edited-tag" :title="editedTitle">(edited)</span>
        <span v-if="message.spoken && !message.deletedAt" class="cm-spoken-tag" title="Transcribed from voice">spoken</span>
        <span v-if="!dm && !message.deletedAt && isPinned" class="cm-pin-badge" title="Pinned">📌</span>
        <span v-if="isCopied" class="cm-copied-tag" role="status">Link copied</span>
      </div>
      <div v-if="message.deletedAt" class="cm-deleted-line">Message deleted</div>
      <template v-else>
        <button
          v-if="message.aboutCard && !dm"
          type="button"
          class="cm-about-card-tag"
          @click.stop="emit('open-about-card', message.aboutCard)"
        >
          About: {{ message.aboutCard.title }}
        </button>
        <button v-if="message.replyTo" type="button" class="cm-quote" @click="emit('scroll-to-msg', message.replyTo.id)">
          <span class="cm-quote-who">↩ {{ message.replyTo.sender }}<template v-if="message.replyTo.num"> #{{ message.replyTo.num }}</template></span>
          <span class="cm-quote-txt" :class="{ deleted: message.replyTo.deleted }">{{ message.replyTo.deleted ? 'Message deleted' : message.replyTo.quote }}</span>
        </button>
        <button
          v-if="message.pictureSpot && !dm"
          type="button"
          class="cm-spot-tag"
          :title="`Open picture at spot ${message.pictureSpot.spotNum} (${message.pictureSpot.region})`"
          @click="onOpenSpot"
        >
          on the picture, spot {{ message.pictureSpot.spotNum }}
        </button>
        <div v-if="isEditing" class="cm-edit-box">
          <div v-if="editConflict" class="cm-edit-conflict" role="alert">
            <div class="cm-edit-conflict-title">Changed on another device. Both versions are shown below:</div>
            <div class="cm-edit-conflict-label">Newest saved:</div>
            <div class="cm-edit-conflict-latest">{{ editConflict.latestBody }}</div>
            <div class="cm-edit-conflict-label">Your text:</div>
          </div>
          <textarea
            :value="editDraft"
            class="cm-edit-input"
            rows="3"
            aria-label="Edit message"
            :readonly="editSaving"
            @input="onEditInput"
            @keydown="emit('edit-keydown', $event, message)"
          />
          <div class="cm-edit-hint">Edits don't notify or wake anyone.</div>
          <div v-if="editError" class="cm-edit-err" role="alert">{{ editError }}</div>
          <div v-if="editConflict" class="cm-edit-acts cm-edit-conflict-acts">
            <button type="button" class="cm-edit-save cm-edit-use-mine" :disabled="editSaving || !editDraft.trim()" @click="emit('save-edit-anyway', message)">
              {{ showEditChecking ? 'Checking…' : editSaving ? 'Saving…' : 'Save mine anyway' }}
            </button>
            <button type="button" class="cm-edit-cancel cm-edit-keep-newer" :disabled="editSaving" @click="emit('keep-newer-edit')">
              Keep newer text
            </button>
          </div>
          <div v-else class="cm-edit-acts">
            <button type="button" class="cm-edit-save" :disabled="editSaving" @click="emit('save-edit', message)">{{ showEditChecking ? 'Checking…' : editSaving ? 'Saving…' : 'Save' }}</button>
            <button type="button" class="cm-edit-cancel" :disabled="editSaving" @click="emit('cancel-edit')">Cancel</button>
          </div>
        </div>
        <div v-else-if="message.body && jumboTokens" class="cm-emoji-jumbo" :class="{ mine: isMine }">
          <template v-for="(tok, gi) in jumboTokens" :key="gi">
            <span v-if="tok.kind === 'custom' && tok.custom && failedJumboUrls[customEmojiUrl(tok.custom, useStillEmoji)]">:{{ tok.custom.name }}:</span>
            <img
              v-else-if="tok.kind === 'custom' && tok.custom"
              :src="customEmojiUrl(tok.custom, useStillEmoji)"
              :alt="`:${tok.custom.name}:`"
              :title="`:${tok.custom.name}:`"
              :width="jumboTokens.length <= 2 ? 48 : 40"
              :height="jumboTokens.length <= 2 ? 48 : 40"
              class="cm-custom-emoji-jumbo"
              loading="lazy"
              decoding="async"
              referrerpolicy="no-referrer"
            />
            <AnimatedEmoji
              v-else
              :emoji="tok.value"
              :size="jumboTokens.length <= 2 ? 48 : 40"
              :lazy-animate="true"
            />
          </template>
        </div>
        <div v-else-if="message.body" class="cm-bubble cm-md" :class="{ persona: message.senderKind === 'persona' && !isMine, 'long-agent': isLongAgent, folded: isLong && !isExpanded }" @click="emit('body-click', $event)" v-html="renderedBodyHtml" />
        <div v-if="grouped && !message.deletedAt && (message.editedAt || message.spoken || !isLocal)" class="cm-grouped-foot">
          <span v-if="message.editedAt" class="cm-edited-tag cm-edited-grouped" :title="editedTitle">(edited)</span>
          <span v-if="message.spoken" class="cm-spoken-tag" title="Transcribed from voice">spoken</span>
          <button
            v-if="!isLocal"
            type="button"
            class="cm-msg-a11y-grouped"
            :aria-label="`Message actions for ${message.num ? '#' + message.num + ' ' : ''}by ${message.sender}`"
            @click.stop="emit('open-sheet', message)"
          >⋯</button>
        </div>
        <button v-if="!isEditing && message.body && !jumboTokens && isLong" type="button" class="cm-fold-btn" @click="emit('toggle-fold', message.id)">
          {{ isExpanded ? 'Show less' : `Show more (${lines} lines)` }}
        </button>
        <AttachmentList
          v-if="message.attachments?.length"
          :attachments="message.attachments"
          :can-remove="!isLocal && canRemoveAtt"
          :giphy-key="giphyKey"
          :giphy-rating="giphyRating"
          :tap-to-load="tapToLoadGifs"
          :interactive-open="!dm && !isLocal"
          :resolved-gifs="resolvedGifs"
          @remove="onRemoveAtt"
          @media-load="onMediaLoad"
          @open-picture="onOpenPicture"
        />
        <div v-if="isUnsent" class="cm-unsent-bar" role="status">
          <span class="cm-unsent-label">Not sent</span>
          <button type="button" class="cm-unsent-btn" @click.stop="emit('put-back-unsent', message.id)">Put it back</button>
        </div>
        <div v-if="reactionChips.length || isPickerOpen" class="cm-reactions">
          <button v-for="c in reactionChips" :key="c.emoji" class="cm-chip" :class="{ mine: c.mine }"
                  :title="c.title" @click="emit('toggle-reaction', message.id, c.emoji, c.customName)">
            <img
              v-if="c.customUrl && !failedJumboUrls[c.customUrl]"
              class="cm-chip-custom"
              :src="c.customUrl"
              :alt="`:${c.customName}:`"
              width="20"
              height="20"
              loading="lazy"
              decoding="async"
              referrerpolicy="no-referrer"
              @error="emit('mark-failed-custom-url', c.customUrl!)"
            />
            <span v-else-if="c.customName" class="cm-chip-custom-txt">:{{ c.customName }}:</span>
            <AnimatedEmoji v-else-if="getAnimatedEmoji(c.emoji)" :emoji="c.emoji" :size="20" />
            <template v-else>{{ c.emoji }}</template>
            <span class="n">{{ c.count }}</span>
          </button>
        </div>
      </template>
      <button
        v-if="!dm && message.thread && message.thread.count > 0"
        type="button"
        class="cm-thread-line"
        @click="emit('open-thread', message)"
      >
        <span class="cm-thread-count">{{ message.thread.count === 1 ? '1 reply' : `${message.thread.count} replies` }}</span>
        <span v-if="message.thread.lastSender" class="cm-thread-last">· Last by {{ message.thread.lastSender }}</span>
        <span class="cm-thread-chev" aria-hidden="true">›</span>
      </button>
    </div>
    <div v-if="!isLocal && !message.deletedAt && !isEditing" class="cm-reactwrap">
      <button v-if="!dm" type="button" class="cm-react-btn" title="Reply in thread" aria-label="Reply in thread" @click.stop="emit('open-thread', message)">💬</button>
      <button type="button" class="cm-react-btn" title="Reply" aria-label="Reply" @click.stop="emit('start-reply', message)">↩</button>
      <button type="button" class="cm-react-btn" title="Add reaction" aria-label="Add reaction" @click.stop="emit('toggle-picker', message.id)">☺+</button>
      <button ref="moreBtnRef" type="button" class="cm-react-btn" title="More actions" aria-label="More actions"
              aria-haspopup="menu" :aria-expanded="isMenuOpen" @click.stop="emit('toggle-more-menu', message.id)">⋯</button>
      <div v-if="isPickerOpen" class="cm-react-pop">
        <button v-for="e in palette" :key="e" class="cm-react-opt" @click.stop="emit('pick-reaction', message.id, e)">{{ e }}</button>
        <button type="button" class="cm-react-opt cm-react-more" aria-label="More reactions" title="More reactions" @click.stop="emit('open-full-reaction-picker', message.id)">+</button>
      </div>
      <div v-if="isMenuOpen" ref="morePopRef" class="cm-more-pop" :class="{ 'open-up': menuOpenUp }" role="menu" aria-label="Message actions">
        <button v-if="!dm && me" type="button" class="cm-more-item" role="menuitem" data-action="make-task" @click.stop="emit('open-make-task', message)"><svg class="cm-menu-icon" viewBox="0 0 16 16" width="15" height="15" aria-hidden="true"><rect x="2.25" y="2.25" width="11.5" height="11.5" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.5" /><path d="M5 8.2L7.1 10.3L11.2 5.9" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" /></svg>Make this a task</button>
        <button v-if="canEdit" type="button" class="cm-more-item" role="menuitem" data-action="edit" @click.stop="emit('start-edit', message)">Edit</button>
        <button v-if="!dm" type="button" class="cm-more-item" role="menuitem" :data-action="isPinned ? 'unpin' : 'pin'" @click.stop="emit('toggle-pin', message)">
          {{ isPinned ? 'Unpin' : 'Pin' }}
        </button>
        <button type="button" class="cm-more-item" role="menuitem" data-action="copy-link" @click.stop="emit('copy-link', message)">Copy link</button>
        <button v-if="canDelete" type="button" class="cm-more-item danger" role="menuitem" data-action="delete" @click.stop="emit('delete-message', message)">Delete</button>
      </div>
    </div>
  </div>
  <div v-for="t in attachedTasks" :key="`task-${t.id}`" class="cm-task-slot anchored">
    <TaskCard
      :task="t"
      :me="me"
      :highlight="highlightTaskId === t.id"
      :source-num="message.num"
      @jump-source="onJumpSource"
    />
  </div>
</template>
