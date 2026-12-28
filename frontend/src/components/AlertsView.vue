<script setup lang="ts">
import { computed, onMounted, onUnmounted } from 'vue'
import { state, actions } from '../store'

const alerts = computed(() => state.notifications)
const hasUnread = computed(() => actions.unreadCount() > 0)
const timeOf = (ts: string) => new Date(ts).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })

function onKey(e: KeyboardEvent) {
  if (e.key === 'Escape') actions.openChat()
}
onMounted(() => window.addEventListener('keydown', onKey))
onUnmounted(() => window.removeEventListener('keydown', onKey))
</script>

<template>
  <section class="cm-main">
    <header class="cm-roomhead">
      <span class="h">🔔 Alerts</span>
      <span class="topic cm-mobile-hide">mentions and room notices</span>
      <button v-if="hasUnread" class="cm-btn xs" style="margin-left:auto" @click="actions.markAllAlertsRead()">Mark all read</button>
      <button class="cm-btn xs alt" :style="hasUnread ? '' : 'margin-left:auto'" @click="actions.openChat()">← Back</button>
    </header>

    <div class="cm-msgs">
      <p v-if="!alerts.length" class="cm-empty">No mentions yet. When someone @mentions you, it lands here.</p>
      <button v-for="n in alerts" :key="n.id" class="cm-alert" :class="{ unread: !n.readAt && n.kind !== 'room_resting', quiet: n.kind === 'room_resting' }"
              @click="actions.openNotification(n)">
        <span class="cm-alert-top">
          <span class="who">{{ n.from }}</span>
          <span v-if="n.kind === 'room_resting'" class="cm-alert-tag">resting</span>
          <span class="where" v-if="n.roomName"># {{ n.roomName }}</span>
          <span class="when">{{ timeOf(n.createdAt) }}</span>
        </span>
        <span class="cm-alert-body" :class="{ deleted: !n.snippet && !!n.messageId }">{{ n.snippet || (n.messageId ? 'Message deleted' : '') }}</span>
      </button>
    </div>
  </section>
</template>
