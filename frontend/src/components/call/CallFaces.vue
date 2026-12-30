<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { CallMediaTrack, LiveParticipantTile } from '../../lib/callSession'
import { callState } from '../../lib/callSession'

const props = withDefaults(defineProps<{
  compact?: boolean
}>(), {
  compact: false,
})

const tiles = computed(() => callState.tiles)
const videoEls = new Map<string, HTMLVideoElement>()
const attachedTracks = new Map<string, CallMediaTrack>()

function bindVideoEl(userId: string, el: HTMLVideoElement | null, tile: LiveParticipantTile) {
  const prevEl = videoEls.get(userId)
  const prevTrack = attachedTracks.get(userId)
  if (!el) {
    if (prevTrack && prevEl) {
      try { prevTrack.detach(prevEl) } catch { /* ignore */ }
    }
    videoEls.delete(userId)
    attachedTracks.delete(userId)
    return
  }
  videoEls.set(userId, el)
  syncTileTrack(userId, el, tile)
}

function syncTileTrack(userId: string, el: HTMLVideoElement, tile: LiveParticipantTile) {
  const prevTrack = attachedTracks.get(userId)
  const nextTrack = tile.camOn ? tile.videoTrack : null
  if (prevTrack && prevTrack !== nextTrack) {
    try { prevTrack.detach(el) } catch { /* ignore */ }
    attachedTracks.delete(userId)
  }
  if (nextTrack && prevTrack !== nextTrack) {
    try {
      nextTrack.attach(el)
      attachedTracks.set(userId, nextTrack)
    } catch { /* ignore */ }
  }
  if (!nextTrack) {
    el.srcObject = null
  }
}

watch(
  () => callState.tiles.map((t) => `${t.userId}:${t.camOn ? (t.videoTrack?.sid ?? 'v') : 'off'}`),
  () => {
    const activeIds = new Set<string>()
    for (const tile of callState.tiles) {
      activeIds.add(tile.userId)
      const el = videoEls.get(tile.userId)
      if (el) syncTileTrack(tile.userId, el, tile)
    }
    for (const [uid, tr] of attachedTracks.entries()) {
      if (!activeIds.has(uid)) {
        const el = videoEls.get(uid)
        try { if (el) tr.detach(el) } catch { /* ignore */ }
        attachedTracks.delete(uid)
      }
    }
  },
)

onMounted(() => {
  for (const tile of callState.tiles) {
    const el = videoEls.get(tile.userId)
    if (el) syncTileTrack(tile.userId, el, tile)
  }
})

onBeforeUnmount(() => {
  for (const [uid, tr] of attachedTracks.entries()) {
    const el = videoEls.get(uid)
    try { if (el) tr.detach(el) } catch { /* ignore */ }
  }
  attachedTracks.clear()
  videoEls.clear()
})

function initials(name: string): string {
  const parts = (name || '?').trim().split(/\s+/)
  return parts.slice(0, 2).map((p) => p[0]?.toUpperCase() ?? '').join('') || '?'
}

const gridClass = computed(() => ({
  'cm-call-faces': true,
  'is-compact': props.compact,
  'count-1': tiles.value.length <= 1,
  'count-2': tiles.value.length === 2,
  'count-many': tiles.value.length >= 3,
}))
const refTrack = ref(0)
void refTrack
</script>

<template>
  <div v-if="tiles.length > 0" :class="gridClass" data-testid="call-faces">
    <div
      v-for="tile in tiles"
      :key="tile.userId"
      class="cm-call-face"
      :class="{ speaking: tile.speaking, 'cam-off': !tile.camOn || !tile.videoTrack }"
      :data-call-user="tile.userId"
    >
      <video
        v-show="tile.camOn && tile.videoTrack"
        :ref="(el) => bindVideoEl(tile.userId, el as HTMLVideoElement | null, tile)"
        class="cm-call-face-video"
        autoplay
        playsinline
        :muted="tile.isLocal"
      />
      <div v-if="!tile.camOn || !tile.videoTrack" class="cm-call-face-fallback" aria-hidden="true">
        <span class="cm-call-face-initials">{{ initials(tile.displayName) }}</span>
      </div>
      <div class="cm-call-face-label">
        <span class="cm-call-face-name">{{ tile.displayName }}<template v-if="tile.isLocal"> (you)</template></span>
        <span class="cm-call-face-mic" :class="{ off: !tile.micOn }" :title="tile.micOn ? 'Microphone on' : 'Microphone muted'">
          {{ tile.micOn ? '🎙' : '🔇' }}
        </span>
      </div>
    </div>
  </div>
</template>
