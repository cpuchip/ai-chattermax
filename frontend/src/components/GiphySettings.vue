<script setup lang="ts">
import { ref, watch } from 'vue'
import { api } from '../api'
import { getTapToLoadGifs, setTapToLoadGifs, validGiphyRating, type GiphyRating } from '../lib/giphy'

const props = withDefaults(defineProps<{
  serverId: string
  isOwner: boolean
  enabled?: boolean
  initialRating?: string
}>(), {
  enabled: false,
  initialRating: 'g',
})

const emit = defineEmits<{
  (e: 'updated', cfg: { enabled: boolean; rating: GiphyRating }): void
}>()

const tapToLoad = ref(getTapToLoadGifs())
const configured = ref(props.enabled)
const editingKey = ref(false)
const draftKey = ref('')
const rating = ref<GiphyRating>(validGiphyRating(props.initialRating))
const busy = ref(false)
const msg = ref('')
const err = ref('')

watch(() => props.serverId, () => {
  configured.value = props.enabled
  rating.value = validGiphyRating(props.initialRating)
  editingKey.value = false
  draftKey.value = ''
  msg.value = ''
  err.value = ''
})
watch(() => props.enabled, (v) => {
  configured.value = v
  if (!v) {
    editingKey.value = false
    draftKey.value = ''
  }
})
watch(() => props.initialRating, (v) => { rating.value = validGiphyRating(v) })

function onToggleTap() {
  setTapToLoadGifs(tapToLoad.value)
}

function startChange() {
  editingKey.value = true
  draftKey.value = ''
  msg.value = ''
  err.value = ''
}

function cancelChange() {
  editingKey.value = false
  draftKey.value = ''
  err.value = ''
}

async function save() {
  if (!props.isOwner || !props.serverId) return
  msg.value = ''
  err.value = ''
  let keyToSend: string | undefined
  if (editingKey.value) {
    const trimmed = draftKey.value.trim()
    if (!trimmed) {
      err.value = 'Paste a new key, or press Turn off.'
      return
    }
    keyToSend = trimmed
  } else if (!configured.value) {
    keyToSend = draftKey.value.trim()
  }
  busy.value = true
  try {
    const res = await api.updateGiphyConfig(props.serverId, rating.value, keyToSend)
    configured.value = res.enabled
    rating.value = validGiphyRating(res.rating)
    editingKey.value = false
    draftKey.value = ''
    msg.value = res.enabled ? 'Saved.' : 'GIFs turned off.'
    emit('updated', { enabled: res.enabled, rating: rating.value })
  } catch (e) {
    err.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function clearKey() {
  if (!props.isOwner || !props.serverId) return
  busy.value = true
  msg.value = ''
  err.value = ''
  try {
    const res = await api.updateGiphyConfig(props.serverId, rating.value, '')
    configured.value = res.enabled
    rating.value = validGiphyRating(res.rating)
    editingKey.value = false
    draftKey.value = ''
    msg.value = 'GIFs turned off.'
    emit('updated', { enabled: res.enabled, rating: rating.value })
  } catch (e) {
    err.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="cm-card">
    <p class="cm-hint">
      When GIFs are enabled, search words and your IP address go straight to GIPHY, and GIFs load directly from GIPHY.
    </p>
    <label class="cm-giphy-row">
      <input v-model="tapToLoad" type="checkbox" class="cm-giphy-tap" @change="onToggleTap" />
      <span>Tap to load GIFs</span>
    </label>

    <template v-if="isOwner">
      <label class="cm-label" style="margin-top:12px">GIPHY API key</label>
      <div v-if="configured && !editingKey" class="cm-formrow cm-giphy-actions">
        <input
          type="password"
          class="cm-field cm-giphy-key-masked"
          value="••••••••••••"
          readonly
          tabindex="-1"
          aria-label="GIPHY API key is set"
        />
        <span class="pmeta cm-giphy-set-label">A key is set</span>
        <button type="button" class="cm-btn sm alt cm-giphy-change" :disabled="busy" @click="startChange">Change</button>
      </div>
      <div v-else class="cm-formrow cm-giphy-actions">
        <input
          v-model="draftKey"
          type="password"
          class="cm-field cm-giphy-key"
          :placeholder="configured ? 'Paste new GIPHY API key' : 'Paste GIPHY API key (empty turns GIFs off)'"
          autocomplete="new-password"
        />
        <button v-if="configured" type="button" class="cm-btn sm alt cm-giphy-cancel" :disabled="busy" @click="cancelChange">Cancel</button>
      </div>
      <label class="cm-label" style="margin-top:8px">Maximum rating</label>
      <div class="cm-formrow cm-giphy-actions">
        <select v-model="rating" class="cm-field cm-giphy-rating" style="width:auto">
          <option value="g">G only (default)</option>
          <option value="pg">Allow PG</option>
        </select>
        <button type="button" class="cm-btn sm cm-giphy-save" :disabled="busy" @click="save">Save</button>
        <button v-if="configured" type="button" class="cm-btn sm alt cm-giphy-off" :disabled="busy" @click="clearKey">Turn off</button>
      </div>
      <p v-if="msg" class="cm-hint">{{ msg }}</p>
      <p v-if="err" class="cm-err" role="alert">{{ err }}</p>
    </template>
  </div>
</template>

<style scoped>
.cm-giphy-row {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  min-height: 44px;
  cursor: pointer;
}
.cm-giphy-tap {
  width: 20px;
  height: 20px;
}
.cm-giphy-actions {
  flex-wrap: wrap;
  align-items: center;
}
.cm-giphy-key-masked,
.cm-giphy-key,
.cm-giphy-rating,
.cm-giphy-save,
.cm-giphy-change,
.cm-giphy-cancel,
.cm-giphy-off {
  min-height: 44px;
}
.cm-giphy-set-label {
  white-space: nowrap;
}
</style>
