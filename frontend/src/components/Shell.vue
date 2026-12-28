<script setup lang="ts">
import { computed } from 'vue'
import { state, actions } from '../store'
import Sidebar from './Sidebar.vue'
import RoomView from './RoomView.vue'
import RosterPanel from './RosterPanel.vue'
import SettingsView from './SettingsView.vue'
import AlertsView from './AlertsView.vue'
import BridgeView from './BridgeView.vue'
import ScripturePanel from './ScripturePanel.vue'
import CharacterPanel from './CharacterPanel.vue'
import PicturePanel from './PicturePanel.vue'

const room = computed(() => actions.currentRoom())
const dm = computed(() => actions.currentDM())
const bridgeOpen = computed(() => state.ui.view === 'bridge' && state.bridgeEnabled)
const activeLabel = computed(() => {
  if (bridgeOpen.value) return 'Bridge'
  return dm.value ? dm.value.otherName : (room.value ? '#' + room.value.name : (actions.currentServer()?.name ?? 'AI Chattermax'))
})
const reloadPage = () => window.location.reload()
</script>

<template>
  <div class="cm-app" :class="{ 'has-update': state.updateAvailable, 'has-picture': !!state.activePicture }">
    <header class="cm-topbar">
      <button type="button" class="cm-iconbtn" @click="actions.toggleDrawer()" aria-label="Menu">☰</button>

      <div class="cm-brand-plate">
        <img class="cm-brand-badge" src="/ship-badge-128.png" width="36" height="36" alt="Ship badge" />
        <span class="cm-brand">
          AI Chattermax
          <small>{{ actions.currentServer()?.name ?? 'USS Stuffleberry' }}</small>
        </span>
      </div>

      <span class="cm-brand-m" :class="{ offline: !state.connected && !state.restarting, restarting: !state.connected && state.restarting }">
        <img src="/ship-badge-128.png" width="28" height="28" alt="" aria-hidden="true" />
        <span class="cm-brand-m-txt">{{ activeLabel }}</span>
        <span v-if="!state.connected && state.restarting" class="cm-restart-tag">{{ state.restartNote || 'Back in a minute' }}</span>
        <span v-else-if="!state.connected" class="cm-offline-tag">OFFLINE</span>
      </span>

      <div class="cm-bridge-bar" :class="{ offline: !state.connected && !state.restarting, restarting: !state.connected && state.restarting }">
        <span class="cm-bridge-berries" aria-hidden="true">
          <span class="ship-berry" :class="state.connected ? 'lit' : 'off'" />
          <span class="ship-berry" :class="state.connected ? 'teal' : 'off'" />
          <span class="ship-berry" />
        </span>
        <span class="cm-bridge-ship">USS Stuffleberry</span>
        <span class="cm-bridge-trim" aria-hidden="true" />
        <span class="cm-readout" :class="{ offline: !state.connected && !state.restarting, restarting: !state.connected && state.restarting }" role="status" aria-live="polite">
          <span class="ship-berry" :class="state.connected ? 'teal' : (state.restarting ? 'lit' : 'off')" aria-hidden="true" />
          <span>{{ state.connected ? 'LINK OK' : (state.restarting ? (state.restartNote || 'Back in a minute') + ' · RECONNECTING' : 'LINK LOST · RECONNECTING') }}</span>
          <template v-if="bridgeOpen"> · Bridge</template>
          <template v-else-if="room"> · #{{ room.name }}</template>
        </span>
        <svg class="ship-corner-vine" viewBox="0 0 56 40" aria-hidden="true">
          <path d="M8 10 C22 8 36 12 48 26" fill="none" stroke="#d4a853" stroke-width="1.6" stroke-linecap="round" />
          <path d="M26 10 C28 3 35 2 37 8 C33 12 28 12 26 10 Z" fill="#38b2ac" stroke="#f0c96b" stroke-width="1" />
          <circle cx="46" cy="27" r="2.6" fill="#f0c96b" />
        </svg>
      </div>

      <button type="button" class="cm-iconbtn cm-bell" @click="actions.openAlerts()" aria-label="Alerts" title="Alerts">
        🔔<span v-if="actions.unreadCount()" class="cm-bell-badge">{{ actions.unreadCount() }}</span>
      </button>
      <button type="button" class="cm-iconbtn" @click="actions.toggleRoster()" aria-label="Roster" title="Roster">👥</button>
    </header>

    <div v-if="state.updateAvailable" class="cm-version-bar" role="status" aria-live="polite">
      <span>There&rsquo;s a newer version,</span>
      <button type="button" class="cm-version-reload" @click="reloadPage">reload</button>
    </div>

    <Sidebar />

    <RoomView v-if="state.ui.view === 'chat' && (state.currentRoomId || state.currentDMId)" />
    <SettingsView v-else-if="state.ui.view === 'settings'" />
    <AlertsView v-else-if="state.ui.view === 'alerts'" />
    <BridgeView v-else-if="bridgeOpen" />
    <section v-else class="cm-main">
      <p class="cm-empty" style="margin:auto">Pick a channel to begin.</p>
    </section>

    <RosterPanel />
    <PicturePanel />

    <div class="cm-scrim" :class="{ show: state.ui.drawer || state.ui.rosterOpen }" @click="actions.closeDrawers()" />

    <ScripturePanel />
    <CharacterPanel />
  </div>
</template>
