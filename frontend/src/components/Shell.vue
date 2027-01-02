<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { state, actions } from '../store'
import { computeRoomLoudCounts, formatChannelUnreadSR, formatLoudBadge } from '../lib/roomUnread'
import { callState } from '../lib/callSession'
import Sidebar from './Sidebar.vue'
import RoomView from './RoomView.vue'
import RosterPanel from './RosterPanel.vue'
import SettingsView from './SettingsView.vue'
import AttachAgentView from './AttachAgentView.vue'
import AlertsView from './AlertsView.vue'
import WaitsForMeView from './WaitsForMeView.vue'
import SharedPageView from './SharedPageView.vue'
import BridgeView from './BridgeView.vue'
import ShipView from './ShipView.vue'
import CallBar from './call/CallBar.vue'
import CallButton from './call/CallButton.vue'
import CallFaces from './call/CallFaces.vue'
import CallScreen from './call/CallScreen.vue'
import ScripturePanel from './ScripturePanel.vue'
import CharacterPanel from './CharacterPanel.vue'
import PicturePanel from './PicturePanel.vue'
import ThreadPanel from './ThreadPanel.vue'
import SearchModal from './SearchModal.vue'
import QuickSwitcher from './QuickSwitcher.vue'

const room = computed(() => actions.currentRoom())
const dm = computed(() => actions.currentDM())
const callStageOpen = ref(true)
const callScreenExpanded = ref(false)
const callIsLive = computed(() => callState.status === 'connected' || callState.status === 'connecting')
const appEl = ref<HTMLElement | null>(null)
const callBarBottomPx = ref(0)
let callBarRO: ResizeObserver | null = null

function measureCallBarBottom() {
  if (!callIsLive.value || !appEl.value) {
    callBarBottomPx.value = 0
    return
  }
  const bar = appEl.value.querySelector('[data-testid="call-bar"]') as HTMLElement | null
  if (!bar) {
    callBarBottomPx.value = 0
    return
  }
  const rect = bar.getBoundingClientRect()
  callBarBottomPx.value = rect.bottom > 0 ? Math.ceil(rect.bottom) : 0
}

function attachCallBarObserver() {
  callBarRO?.disconnect()
  callBarRO = null
  if (!callIsLive.value || !appEl.value) {
    callBarBottomPx.value = 0
    return
  }
  const bar = appEl.value.querySelector('[data-testid="call-bar"]') as HTMLElement | null
  if (!bar) {
    callBarBottomPx.value = 0
    return
  }
  measureCallBarBottom()
  if (typeof ResizeObserver !== 'undefined') {
    callBarRO = new ResizeObserver(() => measureCallBarBottom())
    callBarRO.observe(bar)
  }
}

watch([callIsLive, callScreenExpanded], async () => {
  await nextTick()
  attachCallBarObserver()
})

watch(
  () => [callIsLive.value, Boolean(callState.activeScreen)],
  ([live, hasScreen]) => {
    if (!live || !hasScreen) callScreenExpanded.value = false
  },
)
const sceneOpen = computed(() =>
  Boolean(state.ui.view === 'chat' && !dm.value && room.value?.hasScene && state.roomViewMode[room.value.id] !== 'chat'),
)
const bridgeOpen = computed(() => state.ui.view === 'bridge' && state.bridgeEnabled)
const sharedOpen = computed(() => state.ui.view === 'shared' && state.sharedPageEnabled)
const roomPinCount = computed(() => (state.currentRoomId && !state.currentDMId ? (state.pins[state.currentRoomId]?.length ?? 0) : 0))
const roomIsSilent = computed(() => (state.currentRoomId && !state.currentDMId ? actions.roomNotifMode(state.currentRoomId) === 'silent' : false))
const activeLabel = computed(() => {
  if (state.ui.view === 'waits') return 'Waits for me'
  if (sharedOpen.value) return "What we're building"
  if (bridgeOpen.value) return 'Bridge'
  if (state.closedPlace) return state.closedPlace.label || state.closedPlace.message
  if (dm.value) return dm.value.otherName
  if (room.value) return (room.value.visibility === 'private' ? '🔒 ' : '#') + room.value.name
  return actions.currentServer()?.name ?? 'AI Chattermax'
})
const closedDraftCopied = ref(false)
async function copyClosedDraft(val: string) {
  if (!val) return
  try {
    await navigator.clipboard.writeText(val)
    closedDraftCopied.value = true
    setTimeout(() => { closedDraftCopied.value = false }, 1800)
  } catch { /* clipboard blocked */ }
}
const isPrivateRoom = computed(() => !dm.value && room.value?.visibility === 'private')
const isRoomAdmin = computed(() => {
  const sv = actions.currentServer()
  if (!sv || !state.me) return false
  if (sv.ownerUserId === state.me.id) return true
  const m = state.registry.find((x) => x.userId === state.me!.id)
  return m?.role === 'owner' || m?.role === 'admin'
})
const roomSettingsLabel = computed(() => (isRoomAdmin.value ? 'Room settings' : 'Room usage'))
const channelMenuOpen = computed({
  get: () => Boolean(state.ui.channelMenuOpen),
  set: (v: boolean) => { state.ui.channelMenuOpen = v },
})
const canOpenChannelMenu = computed(() => state.ui.view === 'chat' && (!!state.currentRoomId || !!state.currentDMId))
const toggleChannelMenu = () => { if (canOpenChannelMenu.value) channelMenuOpen.value = !channelMenuOpen.value }
const openMembersFromMenu = () => { channelMenuOpen.value = false; actions.toggleMembersPanel() }
const openPinsFromMenu = () => { channelMenuOpen.value = false; actions.togglePinsPanel() }
const openNotifFromMenu = () => { channelMenuOpen.value = false; actions.toggleRoomNotifOpen() }
const openRosterFromMenu = () => { channelMenuOpen.value = false; actions.toggleRoster() }
const openSearchFromMenu = () => { channelMenuOpen.value = false; actions.openSearch() }
const openSwitcherFromMenu = () => { channelMenuOpen.value = false; actions.openSwitcher() }
const toggleSceneFromMenu = () => {
  channelMenuOpen.value = false
  if (!room.value) return
  const cur = state.roomViewMode[room.value.id] === 'chat' ? 'chat' : 'scene'
  actions.setRoomViewMode(room.value.id, cur === 'scene' ? 'chat' : 'scene')
}
const setupSceneFromMenu = () => {
  channelMenuOpen.value = false
  if (!room.value || room.value.hasScene) return
  state.ui.setupSceneConfirmRoomId = room.value.id
}
const reloadPage = () => window.location.reload()

const loudByRoom = computed(() =>
  computeRoomLoudCounts(state.notifications, state.openBoard, (rid) => actions.isRoomCallsCapped(rid)),
)
const activeChatRoomId = computed(() =>
  state.ui.view === 'chat' && !state.currentDMId ? state.currentRoomId : '',
)
const menuOtherLoud = computed(() => {
  let count = 0
  let capped = false
  for (const r of state.rooms) {
    if (r.id === activeChatRoomId.value) continue
    const entry = loudByRoom.value.get(r.id)
    if (!entry) continue
    count += entry.count
    if (entry.capped) capped = true
  }
  if (count > 50) capped = true
  return { count, capped }
})
const menuOtherQuiet = computed(() => {
  let total = 0
  for (const r of state.rooms) {
    if (r.id === activeChatRoomId.value) continue
    total += state.roomUnread[r.id] ?? 0
    if (total >= 100) return 100
  }
  const activeDMId = state.ui.view === 'chat' ? state.currentDMId : ''
  for (const d of state.dms) {
    if (d.id === activeDMId) continue
    total += (state.dmUnread[d.id] ?? 0) || (state.dmHasUnreadDot[d.id] ? 1 : 0)
    if (total >= 100) return 100
  }
  return total
})
const menuAriaLabel = computed(() => {
  const sr = formatChannelUnreadSR(menuOtherQuiet.value, menuOtherLoud.value.count, menuOtherLoud.value.capped)
  return sr ? `Menu, ${sr}` : 'Menu'
})

function onGlobalKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && callScreenExpanded.value) {
    e.preventDefault()
    callScreenExpanded.value = false
    return
  }
  if (
    e.key === 'Escape' &&
    !e.defaultPrevented &&
    state.ui.drawer &&
    !channelMenuOpen.value &&
    !state.ui.switcherOpen &&
    !state.ui.searchOpen &&
    !state.activePicture &&
    !state.shipOpen
  ) {
    e.preventDefault()
    state.ui.drawer = false
    return
  }
  if (!(e.ctrlKey || e.metaKey) || e.altKey) return
  const key = e.key.toLowerCase()
  if (key === 'k' && !e.shiftKey) {
    e.preventDefault()
    actions.toggleSwitcher()
    return
  }
  if (key === 'f' && e.shiftKey) {
    e.preventDefault()
    actions.toggleSearch()
  }
}

onMounted(() => {
  window.addEventListener('keydown', onGlobalKeydown)
  window.addEventListener('resize', measureCallBarBottom)
  attachCallBarObserver()
})
onUnmounted(() => {
  window.removeEventListener('keydown', onGlobalKeydown)
  window.removeEventListener('resize', measureCallBarBottom)
  callBarRO?.disconnect()
  callBarRO = null
})
</script>

<template>
  <div
    ref="appEl"
    class="cm-app"
    :class="{ 'has-call': callIsLive, 'has-update': state.updateAvailable, 'has-picture': !!state.activeThread, 'has-scene': sceneOpen }"
    :style="callBarBottomPx ? { '--cm-call-bar-bottom': `${callBarBottomPx}px` } : undefined"
  >
    <CallBar
      :stage-open="callStageOpen"
      :screen-expanded="callScreenExpanded && Boolean(callState.activeScreen)"
      @toggle-stage="callStageOpen = !callStageOpen"
      @exit-expand="callScreenExpanded = false"
    />
    <header class="cm-topbar">
      <button type="button" class="cm-iconbtn cm-menu-btn" :aria-label="menuAriaLabel" @click="actions.toggleDrawer()">
        ☰<span v-if="menuOtherLoud.count > 0" class="cm-bell-badge cm-menu-badge" aria-hidden="true">{{ formatLoudBadge(menuOtherLoud.count, menuOtherLoud.capped) }}</span><span v-else-if="menuOtherQuiet > 0" class="cm-menu-dot" aria-hidden="true" />
      </button>

      <div class="cm-brand-plate">
        <img class="cm-brand-badge" src="/ship-badge-128.png" width="36" height="36" alt="Ship badge" />
        <span class="cm-brand">
          AI Chattermax
          <small>{{ actions.currentServer()?.name ?? 'USS Stuffleberry' }}</small>
        </span>
      </div>

      <button
        type="button"
        class="cm-brand-m"
        :class="{ offline: !state.connected && !state.restarting, restarting: !state.connected && state.restarting, clickable: canOpenChannelMenu }"
        :aria-expanded="canOpenChannelMenu ? channelMenuOpen : undefined"
        :aria-haspopup="canOpenChannelMenu ? 'menu' : undefined"
        @click="toggleChannelMenu"
      >
        <img src="/ship-badge-128.png" width="28" height="28" alt="" aria-hidden="true" />
        <span class="cm-brand-m-txt">{{ activeLabel }}</span>
        <span v-if="canOpenChannelMenu" class="cm-brand-m-caret" aria-hidden="true">▾</span>
        <span v-if="!state.connected && state.restarting" class="cm-restart-tag">{{ state.restartNote || 'Back in a minute' }}</span>
        <span v-else-if="!state.connected" class="cm-offline-tag">OFFLINE</span>
      </button>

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
          <template v-if="state.ui.view === 'waits'"> · Waits for me</template>
          <template v-else-if="sharedOpen"> · What we're building</template>
          <template v-else-if="bridgeOpen"> · Bridge</template>
          <template v-else-if="dm"> · {{ dm.otherKind === 'persona' ? '◆ ' : '@' }}{{ dm.otherName }}</template>
          <template v-else-if="room"> · {{ room.visibility === 'private' ? '🔒 ' : '#' }}{{ room.name }}</template>
        </span>
        <svg class="ship-corner-vine" viewBox="0 0 56 40" aria-hidden="true">
          <path d="M8 10 C22 8 36 12 48 26" fill="none" stroke="#d4a853" stroke-width="1.6" stroke-linecap="round" />
          <path d="M26 10 C28 3 35 2 37 8 C33 12 28 12 26 10 Z" fill="#38b2ac" stroke="#f0c96b" stroke-width="1" />
          <circle cx="46" cy="27" r="2.6" fill="#f0c96b" />
        </svg>
      </div>

      <button
        v-if="state.ui.view === 'chat' && state.currentRoomId && !state.currentDMId"
        type="button"
        class="cm-iconbtn cm-bell cm-mobile-pins"
        :aria-expanded="state.pinsOpen"
        aria-label="Pinned messages"
        title="Pinned messages"
        @click="actions.togglePinsPanel()"
      >
        📌<span v-if="roomPinCount" class="cm-bell-badge">{{ roomPinCount }}</span>
      </button>
      <button
        type="button"
        class="cm-iconbtn cm-search-btn"
        :aria-expanded="state.ui.searchOpen"
        aria-label="Search messages"
        title="Search messages (Ctrl+Shift+F)"
        @click="actions.openSearch()"
      >🔍</button>
      <button type="button" class="cm-iconbtn cm-bell" @click="actions.openAlerts()" aria-label="Alerts" title="Alerts">
        🔔<span v-if="actions.unreadCount()" class="cm-bell-badge">{{ actions.unreadCountLabel() }}</span>
      </button>
      <button type="button" class="cm-iconbtn cm-mobile-roster" @click="actions.toggleRoster()" aria-label="Roster" title="Roster">👥</button>
    </header>

    <div v-if="channelMenuOpen && canOpenChannelMenu" class="cm-ch-menu-backdrop" @click.self="channelMenuOpen = false">
      <div class="cm-ch-menu" role="menu" aria-label="Channel menu">
        <button
          v-if="isPrivateRoom"
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click="openMembersFromMenu"
        >
          🔒 Room members
        </button>
        <button
          v-if="room && !dm && room.hasScene"
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click="toggleSceneFromMenu"
        >
          {{ state.roomViewMode[room.id] === 'chat' ? 'Enter room view' : 'Open chat view' }}
        </button>
        <button
          v-else-if="room && !dm && isRoomAdmin"
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click="setupSceneFromMenu"
        >
          Set up room view
        </button>
        <button
          v-if="state.currentRoomId && !state.currentDMId"
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click="openPinsFromMenu"
        >
          📌 Pinned messages<span v-if="roomPinCount"> ({{ roomPinCount }})</span>
        </button>
        <CallButton
          v-if="room && !dm"
          :room-id="room.id"
          :room-name="room.name"
          variant="menu"
          @chosen="channelMenuOpen = false"
        />
        <button
          v-if="state.currentRoomId && !state.currentDMId"
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click.stop="openNotifFromMenu"
        >
          {{ roomIsSilent ? '🔕' : '🔔' }} Room alerts<span v-if="roomIsSilent"> (Silent)</span>
        </button>
        <button
          v-if="state.currentRoomId && !state.currentDMId"
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click="channelMenuOpen = false; actions.toggleWorkPanel()"
        >
          📊 {{ roomSettingsLabel }}
        </button>
        <button
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click="openSearchFromMenu"
        >
          🔍 Search messages
        </button>
        <button
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click="openSwitcherFromMenu"
        >
          ⚡ Jump to channel
        </button>
        <button
          type="button"
          class="cm-ch-menu-item"
          role="menuitem"
          @click="openRosterFromMenu"
        >
          👥 People
        </button>
      </div>
    </div>

    <div v-if="state.updateAvailable" class="cm-version-bar" role="status" aria-live="polite">
      <span>There&rsquo;s a newer version,</span>
      <button type="button" class="cm-version-reload" @click="reloadPage">reload</button>
    </div>

    <Sidebar />

    <RoomView v-if="state.ui.view === 'chat' && (state.currentRoomId || state.currentDMId)" />
    <SettingsView v-else-if="state.ui.view === 'settings'" />
    <AttachAgentView v-else-if="state.ui.view === 'attach'" />
    <AlertsView v-else-if="state.ui.view === 'alerts'" />
    <WaitsForMeView v-else-if="state.ui.view === 'waits'" />
    <SharedPageView v-else-if="sharedOpen" />
    <BridgeView v-else-if="bridgeOpen" />
    <section v-else-if="state.ui.view === 'chat' && state.closedPlace" class="cm-main cm-closed-place" data-testid="closed-place" role="status" aria-live="polite">
      <header class="cm-roomhead">
        <span class="h">{{ state.closedPlace.label || 'Channel unavailable' }}</span>
        <span class="topic">{{ state.closedPlace.message }}</span>
      </header>
      <div class="cm-closed-place-body">
        <div class="cm-closed-place-card">
          <h2 class="cm-closed-place-title">{{ state.closedPlace.message }}</h2>
          <p v-if="state.closedPlace.inFlightNotice" class="cm-closed-place-inflight" role="alert" data-testid="closed-place-inflight">
            {{ state.closedPlace.inFlightNotice }}
          </p>
          <div v-if="state.closedPlace.unsentDraft" class="cm-closed-place-draft-wrap">
            <div class="cm-closed-place-draft-head">
              <span>Your unsent message (not sent)</span>
              <button type="button" class="cm-btn xs alt" @click="copyClosedDraft(state.closedPlace.unsentDraft)">
                {{ closedDraftCopied ? 'Copied' : 'Copy text' }}
              </button>
            </div>
            <pre class="cm-closed-place-draft" data-testid="closed-place-draft">{{ state.closedPlace.unsentDraft }}</pre>
          </div>
          <div v-if="state.closedPlace.threadUnsentDraft" class="cm-closed-place-draft-wrap">
            <div class="cm-closed-place-draft-head">
              <span>Your unsent thread reply (not sent)</span>
              <button type="button" class="cm-btn xs alt" @click="copyClosedDraft(state.closedPlace.threadUnsentDraft)">
                {{ closedDraftCopied ? 'Copied' : 'Copy text' }}
              </button>
            </div>
            <pre class="cm-closed-place-draft" data-testid="closed-place-thread-draft">{{ state.closedPlace.threadUnsentDraft }}</pre>
          </div>
          <button
            v-if="state.rooms.length"
            type="button"
            class="cm-btn cm-closed-place-go"
            data-testid="closed-place-go"
            @click="actions.selectRoom(state.rooms[0].id)"
          >
            Go to {{ state.rooms[0].visibility === 'private' ? '🔒 ' : '#' }}{{ state.rooms[0].name }}
          </button>
        </div>
      </div>
    </section>
    <section v-else class="cm-main">
      <p class="cm-empty" style="margin:auto">Pick a channel to begin.</p>
    </section>

    <RosterPanel />
    <PicturePanel />
    <ThreadPanel />

    <div class="cm-scrim" :class="{ show: state.ui.drawer || state.ui.rosterOpen }" @click="actions.closeDrawers()" />

    <ScripturePanel />
    <CharacterPanel />
    <SearchModal v-if="state.ui.searchOpen" />
    <QuickSwitcher v-if="state.ui.switcherOpen" />
    <ShipView v-if="state.shipOpen && state.shipEnabled" />
    <div
      v-if="callIsLive && callStageOpen && !state.shipOpen"
      class="cm-call-stage"
      :class="{ 'has-screen': Boolean(callState.activeScreen), 'is-expanded': callScreenExpanded && Boolean(callState.activeScreen) }"
      data-testid="call-stage"
    >
      <CallScreen :expanded="callScreenExpanded" @toggle-expand="callScreenExpanded = !callScreenExpanded" />
      <CallFaces v-if="!callScreenExpanded || !callState.activeScreen" :compact="Boolean(callState.activeScreen)" />
    </div>
  </div>
</template>
