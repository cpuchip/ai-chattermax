<script setup lang="ts">
import { ref, computed, watch } from 'vue'
import type { Attachment } from '../api'
import { lookupGiphyByIds, type ResolvedGif } from '../lib/giphy'
import GifEmbed from './GifEmbed.vue'

const props = withDefaults(defineProps<{
  attachments: Attachment[]
  canRemove?: boolean
  giphyKey?: string
  giphyRating?: string
  tapToLoad?: boolean
  interactiveOpen?: boolean
  resolvedGifs?: Record<string, ResolvedGif>
  apiBase?: string
  fetchImpl?: typeof fetch
}>(), {
  giphyKey: '',
  giphyRating: 'g',
  tapToLoad: false,
})

const emit = defineEmits<{
  (e: 'remove', id: string): void
  (e: 'media-load'): void
  (e: 'open-picture', att: Attachment): void
}>()

function onPhotoClick(a: Attachment) {
  if (props.interactiveOpen) {
    emit('open-picture', a)
    return
  }
  lightbox.value = a
}

const lightbox = ref<Attachment | null>(null)
const batchResolved = ref<Record<string, ResolvedGif>>({})

const activeResolved = computed<Record<string, ResolvedGif>>(() => props.resolvedGifs ?? batchResolved.value)
const gifIds = computed(() =>
  props.attachments
    .filter((a) => !a.removedAt && a.kind === 'gif' && a.externalId)
    .map((a) => a.externalId!),
)

watch(
  () => [gifIds.value.join(','), props.giphyKey, props.giphyRating, props.tapToLoad, !!props.resolvedGifs] as const,
  async () => {
    if (props.resolvedGifs || props.tapToLoad) return
    const key = props.giphyKey.trim()
    const ids = gifIds.value
    if (!key || !ids.length) return
    try {
      const map = await lookupGiphyByIds({
        ids,
        apiKey: key,
        maxRating: props.giphyRating,
        apiBase: props.apiBase,
        fetchImpl: props.fetchImpl,
      })
      batchResolved.value = { ...batchResolved.value, ...map }
    } catch {
      const fallback: Record<string, ResolvedGif> = {}
      for (const id of ids) fallback[id] = { status: 'blocked', externalId: id }
      batchResolved.value = { ...batchResolved.value, ...fallback }
    }
  },
  { immediate: true },
)

const shouldDeferLookup = computed(() => !props.tapToLoad && !!props.giphyKey.trim())

function formatSize(bytes?: number): string {
  if (!bytes) return ''
  if (bytes >= 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
  if (bytes >= 1024) return `${Math.round(bytes / 1024)} KB`
  return `${bytes} B`
}

function previewSrc(a: Attachment): string {
  // Animated GIFs play directly via full url; JPEG/PNG use thumbnail when available.
  if (a.mime === 'image/gif') return a.url || ''
  return a.thumbUrl || a.url || ''
}

function imgAspectStyle(a: Attachment): Record<string, string> | undefined {
  if (a.width && a.height && a.width > 0 && a.height > 0) {
    return { aspectRatio: `${a.width} / ${a.height}` }
  }
  return undefined
}

function fileBadge(a: Attachment): string {
  if (a.mime === 'application/pdf') return 'PDF'
  if (a.mime === 'application/zip') return 'ZIP'
  if (a.mime?.startsWith('text/')) return 'TXT'
  return 'FILE'
}
</script>

<template>
  <div v-if="attachments?.length" class="cm-att-list">
    <div v-for="a in attachments" :key="a.id" class="cm-att-item">
      <div v-if="a.removedAt" class="cm-att-removed">
        File removed
      </div>

      <div v-else-if="a.kind === 'image' && a.url" class="cm-att-photo">
        <button type="button" class="cm-att-open" :aria-label="`Open ${a.name || 'image'}`" @click="onPhotoClick(a)">
          <img
            class="cm-att-img"
            :src="previewSrc(a)"
            :alt="a.name || 'Attached image'"
            :width="a.width || undefined"
            :height="a.height || undefined"
            :style="imgAspectStyle(a)"
            loading="lazy"
            @load="emit('media-load')"
          />
        </button>
        <div class="cm-att-cap">
          <span class="cm-att-name">{{ a.name || 'image' }}<template v-if="a.size"> · {{ formatSize(a.size) }}</template></span>
          <span class="cm-att-ok">Location removed</span>
          <button v-if="canRemove" type="button" class="cm-att-rm" @click="emit('remove', a.id)">Remove</button>
        </div>
      </div>

      <div v-else-if="a.kind === 'file' && a.url" class="cm-att-card">
        <span class="cm-att-icon">{{ fileBadge(a) }}</span>
        <div class="cm-att-info">
          <div class="cm-att-name">{{ a.name || 'file' }}</div>
          <div class="cm-att-sub">{{ formatSize(a.size) }}<template v-if="a.mime"> · {{ a.mime }}</template></div>
        </div>
        <a class="cm-att-save" :href="a.url" :download="a.name || 'file'" rel="noopener noreferrer">Save</a>
        <button v-if="canRemove" type="button" class="cm-att-rm" @click="emit('remove', a.id)">Remove</button>
      </div>

      <div v-else-if="a.kind === 'gif' && a.externalId" class="cm-att-gif">
        <GifEmbed
          :external-id="a.externalId"
          :sender-title="a.title || ''"
          :api-key="giphyKey"
          :rating="giphyRating"
          :tap-to-load="tapToLoad"
          :resolved="activeResolved[a.externalId] ?? null"
          :defer-lookup="shouldDeferLookup"
          :api-base="apiBase"
          :fetch-impl="fetchImpl"
          @load="emit('media-load')"
        />
        <button v-if="canRemove" type="button" class="cm-att-rm" @click="emit('remove', a.id)">Remove</button>
      </div>
    </div>

    <div v-if="lightbox" class="cm-lightbox" role="dialog" aria-modal="true" @click.self="lightbox = null">
      <div class="cm-lightbox-inner">
        <button type="button" class="cm-lightbox-close" aria-label="Close" @click="lightbox = null">✕</button>
        <img :src="lightbox.url" :alt="lightbox.name || 'Full size image'" />
        <div class="cm-lightbox-bar">
          <span>{{ lightbox.name }}<template v-if="lightbox.size"> · {{ formatSize(lightbox.size) }}</template></span>
          <a :href="lightbox.url" :download="lightbox.name || 'image'" rel="noopener noreferrer">Save</a>
        </div>
      </div>
    </div>
  </div>
</template>
