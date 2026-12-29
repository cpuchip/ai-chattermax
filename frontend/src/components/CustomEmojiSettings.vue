<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { api, makeIdempotencyKey, type CustomEmoji } from '../api'
import { state } from '../store'
import { useStillEmoji } from '../lib/animatedEmoji'
import {
  CUSTOM_EMOJI_NAME_RE,
  customEmojiByServer,
  customEmojiUrl,
  prepareCustomEmojiFile,
  setCustomEmojiCache,
} from '../lib/customEmoji'

const props = defineProps<{
  serverId: string
}>()

const policy = ref<'members' | 'owner_admin'>('members')
const canAdd = ref(false)
const canManage = ref(false)
const items = ref<CustomEmoji[]>([])
const name = ref('')
const pickedFile = ref<File | null>(null)
const fileInput = ref<HTMLInputElement | null>(null)
const busy = ref(false)
const msg = ref('')
const err = ref('')
let emojiAttemptKey = makeIdempotencyKey()

const cleanName = computed(() => name.value.trim().toLowerCase().replace(/^:|:$/g, ''))
const nameValid = computed(() => CUSTOM_EMOJI_NAME_RE.test(cleanName.value))

async function refresh() {
  if (!props.serverId) return
  try {
    const res = await api.listCustomEmoji(props.serverId)
    policy.value = res.policy
    canAdd.value = res.canAdd
    canManage.value = res.canManage
    items.value = res.emojis ?? []
    setCustomEmojiCache(props.serverId, items.value)
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Could not load custom emoji.'
  }
}

watch(() => props.serverId, () => {
  msg.value = ''
  err.value = ''
  emojiAttemptKey = makeIdempotencyKey()
  void refresh()
}, { immediate: true })

watch(
  () => (props.serverId ? customEmojiByServer.value[props.serverId] : undefined),
  (next) => {
    if (next && next !== items.value) {
      items.value = next
    }
  },
)

function canRemove(e: CustomEmoji): boolean {
  return canManage.value || (!!state.me && e.createdBy === state.me.id)
}

function onPick(ev: Event) {
  const input = ev.target as HTMLInputElement
  pickedFile.value = input.files?.[0] ?? null
  emojiAttemptKey = makeIdempotencyKey()
  err.value = ''
}

async function onPolicyChange() {
  if (!canManage.value || !props.serverId) return
  busy.value = true
  msg.value = ''
  err.value = ''
  try {
    await api.setCustomEmojiPolicy(props.serverId, policy.value)
    msg.value = 'Saved.'
    await refresh()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Could not update setting.'
  } finally {
    busy.value = false
  }
}

async function addEmoji() {
  if (!props.serverId || busy.value) return
  msg.value = ''
  err.value = ''
  if (!nameValid.value) {
    err.value = 'Name must be 2 to 32 lowercase letters, numbers, underscores, or hyphens, including at least one letter.'
    return
  }
  if (!pickedFile.value) {
    err.value = 'Choose a JPEG, PNG, or GIF image.'
    return
  }
  busy.value = true
  try {
    const prep = await prepareCustomEmojiFile(pickedFile.value)
    if ('error' in prep) {
      err.value = prep.error
      return
    }
    if (!emojiAttemptKey) emojiAttemptKey = makeIdempotencyKey()
    await api.uploadCustomEmoji(props.serverId, cleanName.value, prep.file, emojiAttemptKey)
    emojiAttemptKey = makeIdempotencyKey()
    name.value = ''
    pickedFile.value = null
    if (fileInput.value) fileInput.value.value = ''
    msg.value = 'Added.'
    await refresh()
  } catch (e) {
    err.value = e instanceof Error ? e.message : 'Could not add custom emoji.'
  } finally {
    busy.value = false
  }
}

async function removeEmoji(e: CustomEmoji) {
  const warning =
    `Remove :${e.name}:? Old messages will show :${e.name}: as text. ` +
    `If someone adds a new emoji with this name later, old messages with :${e.name}: will show the new picture.`
  if (!confirm(warning)) return
  busy.value = true
  msg.value = ''
  err.value = ''
  try {
    await api.deleteCustomEmoji(props.serverId, e.id)
    msg.value = `Removed :${e.name}:.`
    await refresh()
  } catch (error) {
    err.value = error instanceof Error ? error.message : 'Could not remove custom emoji.'
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="cm-card">
    <p class="cm-hint">
      JPEG, PNG, or GIF &middot; up to 256 KB and 256&times;256 px (still photos are cropped square automatically).
      Up to 100 custom emoji per server.
    </p>

    <template v-if="canManage">
      <label class="cm-label" style="margin-top:10px">Who can add custom emoji</label>
      <div class="cm-formrow">
        <select v-model="policy" class="cm-field" style="width:auto" :disabled="busy" @change="onPolicyChange">
          <option value="members">Any member (default)</option>
          <option value="owner_admin">Owner and admins only</option>
        </select>
      </div>
    </template>

    <form v-if="canAdd" class="cm-ce-form" @submit.prevent="addEmoji">
      <label class="cm-label" style="margin-top:12px">Add custom emoji</label>
      <div class="cm-formrow cm-ce-row">
        <input
          v-model="name"
          type="text"
          class="cm-field cm-ce-name"
          placeholder="e.g. yay-fox"
          autocomplete="off"
          :disabled="busy"
        />
        <label class="cm-ce-file-btn" :class="{ disabled: busy }">
          <input
            ref="fileInput"
            type="file"
            class="cm-sr-only"
            accept="image/jpeg,image/png,image/gif"
            :disabled="busy"
            @change="onPick"
          />
          <span>{{ pickedFile ? 'Change image' : 'Choose image' }}</span>
        </label>
        <span v-if="pickedFile" class="cm-ce-file-name">{{ pickedFile.name }}</span>
        <button type="submit" class="cm-btn sm" :disabled="busy">Add</button>
      </div>
    </form>
    <p v-else class="cm-hint" style="margin-top:8px">
      Only the server owner or admins can add custom emoji here.
    </p>

    <p v-if="msg" class="cm-hint" style="margin-top:6px">{{ msg }}</p>
    <p v-if="err" class="cm-err" role="alert" style="margin-top:6px">{{ err }}</p>

    <div v-if="items.length" class="cm-ce-grid">
      <div v-for="e in items" :key="e.id" class="cm-ce-item">
        <img
          :src="customEmojiUrl(e, useStillEmoji)"
          :alt="`:${e.name}:`"
          width="32"
          height="32"
          loading="lazy"
          decoding="async"
          referrerpolicy="no-referrer"
        />
        <span class="cm-ce-label">:{{ e.name }}:</span>
        <button
          v-if="canRemove(e)"
          type="button"
          class="cm-ce-rm"
          :aria-label="`Remove :${e.name}:`"
          :disabled="busy"
          @click="removeEmoji(e)"
        >
          Remove
        </button>
      </div>
    </div>
    <p v-else class="cm-hint" style="margin-top:10px">No custom emoji yet.</p>
  </div>
</template>

<style scoped>
.cm-ce-row {
  flex-wrap: wrap;
  gap: 8px;
}
.cm-ce-name {
  flex: 1 1 140px;
  min-width: 0;
}
.cm-ce-file-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: var(--ship-touch-min, 44px);
  padding: 0 12px;
  border-radius: var(--ship-radius-sm, 6px);
  border: var(--ship-border-subtle, 1px solid rgba(255, 255, 255, 0.2));
  background: var(--ship-navy-card, #172338);
  color: var(--ship-text-primary, #f4f7fb);
  font-size: 13px;
  font-weight: 700;
  cursor: pointer;
}
.cm-ce-file-btn:hover {
  background: var(--ship-navy-hover, #20314e);
  border-color: var(--ship-gold-border-hi, #f7dc94);
}
.cm-ce-file-btn:focus-within {
  outline: 2px solid var(--ship-gold-border-hi, #f7dc94);
  outline-offset: 2px;
}
.cm-ce-file-btn.disabled {
  opacity: 0.55;
  cursor: default;
}
.cm-ce-file-name {
  max-width: 160px;
  font-size: 12px;
  color: var(--ship-text-secondary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cm-ce-grid {
  display: flex;
  flex-direction: column;
  gap: 6px;
  margin-top: 12px;
}
.cm-ce-item {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 6px 10px;
  border-radius: var(--ship-radius-sm);
  background: var(--ship-navy-deep);
  border: var(--ship-border-hair);
}
.cm-ce-item img {
  width: 32px;
  height: 32px;
  object-fit: contain;
  flex: none;
}
.cm-ce-label {
  flex: 1;
  min-width: 0;
  font-family: var(--ship-font-mono);
  font-size: 13px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cm-ce-rm {
  min-height: 44px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid rgba(248, 113, 113, 0.45);
  background: transparent;
  color: #fecaca;
  font-size: 12px;
  font-weight: 700;
  cursor: pointer;
}
</style>
