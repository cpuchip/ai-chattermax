<script setup lang="ts">
import { ref, watch } from 'vue'
import { api } from '../api'
import { getTapToLoadGifs, setTapToLoadGifs, validGiphyRating, type GiphyRating } from '../lib/giphy'

const props = withDefaults(defineProps<{
  serverId: string
  isOwner: boolean
  initialKey?: string
  initialRating?: string
}>(), {
  initialKey: '',
  initialRating: 'g',
})

const emit = defineEmits<{
  (e: 'updated', cfg: { enabled: boolean; apiKey: string; rating: GiphyRating }): void
}>()

const tapToLoad = ref(getTapToLoadGifs())
const apiKey = ref(props.initialKey)
const rating = ref<GiphyRating>(validGiphyRating(props.initialRating))
const busy = ref(false)
const msg = ref('')
const err = ref('')

watch(() => props.initialKey, (v) => { apiKey.value = v })
watch(() => props.initialRating, (v) => { rating.value = validGiphyRating(v) })

function onToggleTap() {
  setTapToLoadGifs(tapToLoad.value)
}

async function save() {
  if (!props.isOwner || !props.serverId) return
  busy.value = true
  msg.value = ''
  err.value = ''
  try {
    const res = await api.updateGiphyConfig(props.serverId, apiKey.value.trim(), rating.value)
    apiKey.value = res.apiKey ?? ''
    rating.value = validGiphyRating(res.rating)
    msg.value = res.enabled ? 'Saved.' : 'GIFs turned off.'
    emit('updated', { enabled: res.enabled, apiKey: apiKey.value, rating: rating.value })
  } catch (e) {
    err.value = e instanceof Error ? e.message : String(e)
  } finally {
    busy.value = false
  }
}

async function clearKey() {
  apiKey.value = ''
  await save()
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
      <div class="cm-formrow">
        <input
          v-model="apiKey"
          type="text"
          class="cm-field cm-giphy-key"
          placeholder="Paste GIPHY API key (empty turns GIFs off)"
          autocomplete="off"
        />
      </div>
      <label class="cm-label" style="margin-top:8px">Maximum rating</label>
      <div class="cm-formrow cm-giphy-actions">
        <select v-model="rating" class="cm-field cm-giphy-rating" style="width:auto">
          <option value="g">G only (default)</option>
          <option value="pg">Allow PG</option>
        </select>
        <button type="button" class="cm-btn sm cm-giphy-save" :disabled="busy" @click="save">Save</button>
        <button v-if="apiKey" type="button" class="cm-btn sm alt" :disabled="busy" @click="clearKey">Turn off</button>
      </div>
      <p v-if="msg" class="cm-hint">{{ msg }}</p>
      <p v-if="err" class="cm-err">{{ err }}</p>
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
}
</style>
