<script setup lang="ts">
import { ref } from 'vue'
import type { Attachment } from '../api'

defineProps<{
  attachments: Attachment[]
  canRemove?: boolean
}>()

const emit = defineEmits<{
  (e: 'remove', id: string): void
}>()

const lightbox = ref<Attachment | null>(null)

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
        <button type="button" class="cm-att-open" :aria-label="`Open ${a.name || 'image'}`" @click="lightbox = a">
          <img class="cm-att-img" :src="previewSrc(a)" :alt="a.name || 'Attached image'" loading="lazy" />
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
