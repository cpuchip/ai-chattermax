<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { state, actions } from '../store'
import { makeIdempotencyKey } from '../api'
import { safeAvatarUrl } from '../lib/avatar'
import { bridgeDoorState, refreshBridgeDoor, resetBridgeDoor, syncBridgeDoorWithOpen } from '../lib/bridge'
import { computeRoomLoudCounts, formatChannelUnreadSR, formatLoudBadge, formatQuietUnread } from '../lib/roomUnread'
import BridgeModal from './BridgeModal.vue'

const avatarErr = ref(false)
const myAvatarUrl = computed(() => safeAvatarUrl(state.me?.avatarUrl))
watch(myAvatarUrl, () => { avatarErr.value = false })

const loudByRoom = computed(() =>
  computeRoomLoudCounts(state.notifications, state.openBoard, (rid) => actions.isRoomCallsCapped(rid)),
)

const totalWaitingCount = computed(() =>
  Math.max(state.openAllWaitingCount, state.openBoard?.waitingCount ?? 0),
)

function roomLoudEntry(roomId: string) {
  return loudByRoom.value.get(roomId) ?? null
}

function roomQuietCount(roomId: string): number {
  return state.roomUnread[roomId] ?? 0
}

function dmUnreadCount(dmId: string): number {
  return state.dmUnread[dmId] ?? 0
}

function dmHasUnreadDot(dmId: string): boolean {
  return dmUnreadCount(dmId) === 0 && Boolean(state.dmHasUnreadDot[dmId])
}

function showRoomDraft(roomId: string, isCurrent: boolean): boolean {
  if (!hasChannelDraft(roomId, isCurrent)) return false
  const signs = (roomQuietCount(roomId) > 0 ? 1 : 0) + (roomLoudEntry(roomId) ? 1 : 0)
  return signs < 2
}

function hasRoomSigns(roomId: string, isCurrent: boolean): boolean {
  return roomQuietCount(roomId) > 0 || Boolean(roomLoudEntry(roomId)) || showRoomDraft(roomId, isCurrent)
}

function roomUnreadSR(roomId: string): string {
  const loud = roomLoudEntry(roomId)
  return formatChannelUnreadSR(roomQuietCount(roomId), loud?.count ?? 0, Boolean(loud?.capped))
}

function hasChannelDraft(channelId: string, isCurrent: boolean): boolean {
  if (isCurrent) return false
  return Boolean((state.drafts[channelId] ?? '').trim())
}

function initials(s: string) {
  return s.split(/\s+/).slice(0, 2).map((w) => w[0]?.toUpperCase() ?? '').join('')
}

function serverHasOtherNew(serverId: string): boolean {
  return actions.serverHasNew(serverId)
}

function serverButtonTitle(s: { id: string; name: string }): string {
  const n = s.id !== state.currentServerId ? actions.serverWaitingCount(s.id) : 0
  if (n > 0) return `${s.name} (${n} waiting for you)`
  if (actions.serverHasNew(s.id)) return `${s.name} (new activity)`
  return s.name
}

const currentServerName = computed(() => actions.currentServer()?.name ?? '')

const showAdd = ref(false)
const serverName = ref('')
const joinToken = ref('')
const joinErr = ref('')
const showRoom = ref(false)
const roomName = ref('')
const roomVis = ref<'public' | 'private'>('public')
const roomErr = ref('')
const busy = ref(false)
let createServerKey = ''
let createRoomKey = ''

watch(showAdd, (open) => {
  createServerKey = open ? makeIdempotencyKey() : ''
  if (open) joinErr.value = ''
})
watch(showRoom, (open) => {
  createRoomKey = open ? makeIdempotencyKey() : ''
  if (open) roomErr.value = ''
})

async function createServer() {
  if (!serverName.value.trim()) return
  if (!createServerKey) createServerKey = makeIdempotencyKey()
  joinErr.value = ''
  busy.value = true
  try {
    await actions.createServer(serverName.value.trim(), createServerKey)
    createServerKey = ''
    serverName.value = ''
    showAdd.value = false
  } catch (e) {
    joinErr.value = e instanceof Error ? e.message : String(e)
  } finally { busy.value = false }
}
async function joinServer() {
  const t = parseJoin(joinToken.value)
  if (!t) return
  joinErr.value = ''; busy.value = true
  try { await actions.joinByToken(t); joinToken.value = ''; showAdd.value = false }
  catch (e) { joinErr.value = (e as Error).message }
  finally { busy.value = false }
}
// Accept either a raw token/pin or a full invite URL (?join=<token>).
function parseJoin(v: string): string {
  v = v.trim()
  const m = v.match(/[?&]join=([^&\s]+)/)
  return m ? decodeURIComponent(m[1]) : v
}
async function createRoom() {
  if (!roomName.value.trim()) return
  if (!createRoomKey) createRoomKey = makeIdempotencyKey()
  roomErr.value = ''
  busy.value = true
  try {
    await actions.createRoom(roomName.value.trim(), roomVis.value, createRoomKey)
    createRoomKey = ''
    roomName.value = ''
    showRoom.value = false
  } catch (e) {
    roomErr.value = e instanceof Error ? e.message : String(e)
  } finally { busy.value = false }
}

const showDM = ref(false)
const dmErr = ref('')
async function dmPersona(id: string) {
  dmErr.value = ''
  try { await actions.openDMWithPersona(id); showDM.value = false }
  catch (e) { dmErr.value = (e as Error).message }
}
async function dmUser(id: string) {
  dmErr.value = ''
  try { await actions.openDMWithUser(id); showDM.value = false }
  catch (e) { dmErr.value = (e as Error).message }
}

const doorWaiting = computed(() =>
  state.bridgeEnabled && bridgeDoorState.serverId === state.currentServerId ? bridgeDoorState.waitingCount : 0,
)
const doorChatWaiting = computed(() =>
  state.bridgeEnabled && bridgeDoorState.serverId === state.currentServerId ? bridgeDoorState.chatWaitingCount : 0,
)
const doorBoardWaiting = computed(() =>
  state.bridgeEnabled && bridgeDoorState.serverId === state.currentServerId ? bridgeDoorState.boardWaitingCount : 0,
)
const doorSub = computed(() => {
  if (doorWaiting.value > 0) {
    const c = doorChatWaiting.value
    const b = doorBoardWaiting.value
    if (c > 0 && b > 0) return `${c} in chat · ${b} on the board`
    if (b > 0) return `${b} on the board`
    if (c > 0) return `${c} in chat`
    return `${doorWaiting.value} waiting for you`
  }
  if (bridgeDoorState.serverId === state.currentServerId && bridgeDoorState.readable && bridgeDoorState.calm) return 'All calm'
  return 'Enter room'
})
const doorAriaLabel = computed(() => `Bridge, ${doorSub.value}`)

const DOOR_POLL_MS = 60_000
let doorClock: ReturnType<typeof setInterval> | undefined
const pollDoorIfSeen = () => {
  if (document.visibilityState === 'visible' && state.bridgeEnabled && state.ui.view !== 'bridge') {
    refreshBridgeDoor()
  }
}

watch(
  [() => state.bridgeEnabled, () => state.currentServerId],
  ([enabled]) => {
    resetBridgeDoor()
    if (enabled) refreshBridgeDoor()
  },
  { immediate: true },
)

watch(
  () => state.openBoard,
  (board) => {
    if (!board || !state.bridgeEnabled || state.ui.view === 'bridge') return
    if (!syncBridgeDoorWithOpen(state.currentServerId, board)) {
      void refreshBridgeDoor()
    }
  },
)

onMounted(() => {
  doorClock = setInterval(pollDoorIfSeen, DOOR_POLL_MS)
  document.addEventListener('visibilitychange', pollDoorIfSeen)
})
onBeforeUnmount(() => {
  clearInterval(doorClock)
  document.removeEventListener('visibilitychange', pollDoorIfSeen)
})
</script>

<template>
  <aside class="cm-sidebar" :class="{ open: state.ui.drawer }">
    <!-- servers (pinned top) -->
    <div class="cm-servers">
      <button
        v-for="s in state.servers" :key="s.id"
        type="button" class="cm-server"
        :class="{ active: s.id === state.currentServerId, 'has-waiting': serverHasOtherNew(s.id) }"
        :title="serverButtonTitle(s)"
        :aria-label="serverButtonTitle(s)"
        @click="actions.selectServer(s.id)"
      >{{ initials(s.name) }}<span v-if="serverHasOtherNew(s.id)" class="cm-server-dot" aria-hidden="true" /></button>
      <button type="button" class="cm-server add" title="Add a server" aria-label="Add a server" @click="showAdd = true">+</button>
    </div>
    <div v-if="currentServerName" class="cm-drawer-server-name">{{ currentServerName }}</div>

    <!-- scrollable navigation lists -->
    <div class="cm-nav-scroll">
      <button
        type="button"
        class="cm-switch-btn"
        aria-label="Jump to channel"
        title="Jump to channel (Ctrl+K)"
        @click="actions.openSwitcher()"
      >
        <span class="ico" aria-hidden="true">⚡</span>
        <span class="cm-switch-label">Jump to channel...</span>
        <kbd class="cm-switch-kbd">Ctrl+K</kbd>
      </button>

      <button type="button" class="cm-pill cm-waits-nav" :class="{ active: state.ui.view === 'waits' }" @click="actions.openWaits()">
        <span class="ico">◎</span>
        <span class="cm-pill-label">Waits for me</span>
        <span
          v-if="totalWaitingCount > 0"
          class="cm-room-calls-badge"
          :aria-label="`${totalWaitingCount} waiting for you`"
        >{{ totalWaitingCount }}</span>
      </button>
      <button v-if="state.sharedPageEnabled" type="button" class="cm-pill cm-shared-nav" :class="{ active: state.ui.view === 'shared' }" @click="actions.openShared()">
        <span class="ico" aria-hidden="true">◈</span>
        <span class="cm-pill-label">What we're building</span>
      </button>
      <button
        v-if="state.bridgeEnabled"
        type="button"
        class="cm-bridge-door"
        :class="{ active: state.ui.view === 'bridge', waiting: doorWaiting > 0 }"
        :aria-label="doorAriaLabel"
        @click="actions.openBridge()"
      >
        <svg class="cm-door-svg" viewBox="0 0 36 36" width="32" height="32" aria-hidden="true">
          <circle cx="18" cy="5.5" r="3.2" class="cm-door-lamp" :class="{ lit: doorWaiting > 0 }" />
          <circle v-if="doorWaiting > 0" cx="18" cy="5.5" r="6.8" class="cm-door-glow" />
          <path class="cm-door-frame" d="M9 32 V16 C9 11.2 13 8.5 18 8.5 C23 8.5 27 11.2 27 16 V32 Z" />
          <path class="cm-door-leaf" d="M11.5 31.2 V16.2 C11.5 13 14.3 11 18 11 C19.4 11 20.6 11.3 21.6 11.9 V29.6 Z" />
          <circle class="cm-door-knob" cx="19.3" cy="21.5" r="1.2" />
          <line class="cm-door-sill" x1="6.5" y1="32" x2="29.5" y2="32" />
        </svg>
        <span class="cm-door-copy">
          <span class="cm-door-title">Bridge</span>
          <span class="cm-door-sub">{{ doorSub }}</span>
        </span>
        <span v-if="doorWaiting > 0" class="cm-door-count">{{ doorWaiting }}</span>
      </button>

      <!-- channels -->
      <div class="cm-group">
        <span>Channels</span>
        <button type="button" title="Create channel" aria-label="Create channel" @click="showRoom = true">＋</button>
      </div>
      <button
        v-for="r in state.rooms" :key="r.id"
        type="button"
        class="cm-pill"
        :class="{ active: r.id === state.currentRoomId && !state.currentDMId && state.ui.view === 'chat', 'has-unread': roomQuietCount(r.id) > 0 }"
        @click="actions.selectRoom(r.id)"
      >
        <span class="ico" aria-hidden="true">{{ r.visibility === 'private' ? '🔒' : '#' }}</span>
        <span class="cm-pill-label">{{ r.name }}</span>
        <span v-if="hasRoomSigns(r.id, r.id === state.currentRoomId && !state.currentDMId && state.ui.view === 'chat')" class="cm-pill-badges">
          <span
            v-if="showRoomDraft(r.id, r.id === state.currentRoomId && !state.currentDMId && state.ui.view === 'chat')"
            class="cm-draft-badge"
            title="Unsent draft"
          >draft</span>
          <span
            v-if="roomQuietCount(r.id) > 0"
            class="cm-room-unread-count"
            :class="{ 'beside-loud': Boolean(roomLoudEntry(r.id)) }"
            aria-hidden="true"
          >{{ formatQuietUnread(roomQuietCount(r.id)) }}</span>
          <span
            v-if="roomLoudEntry(r.id)"
            class="cm-room-calls-badge"
            aria-hidden="true"
          >{{ formatLoudBadge(roomLoudEntry(r.id)!.count, roomLoudEntry(r.id)!.capped) }}</span>
        </span>
        <span v-if="roomUnreadSR(r.id)" class="sr-only">{{ roomUnreadSR(r.id) }}</span>
      </button>
      <button
        v-if="state.shipEnabled"
        type="button"
        class="cm-pill cm-ship-nav"
        :class="{ active: state.shipOpen }"
        @click="actions.openShip()"
      >
        <span class="ico" aria-hidden="true">✦</span>
        <span class="cm-pill-label">The ship</span>
        <span
          v-if="state.shipAboard > 0"
          class="cm-room-unread-count"
          :aria-label="`${state.shipAboard} aboard`"
        >{{ state.shipAboard }}</span>
      </button>

      <!-- agents (click to DM a dm-enabled agent, or connect a new one) -->
      <div class="cm-group">
        <span>Agents</span>
        <button type="button" title="Connect an agent" aria-label="Connect an agent" @click="actions.openAttach()">＋</button>
      </div>
      <button
        v-for="p in state.personas" :key="p.id"
        type="button" class="cm-pill persona" :title="p.dmEnabled ? 'Direct message ' + p.displayName : p.displayName + ' (DMs off)'"
        @click="dmPersona(p.id)"
      >
        <span class="ico">◆</span>
        <span class="cm-pill-label">{{ p.displayName }}</span>
      </button>
      <button
        type="button"
        class="cm-pill cm-connect-agent-pill"
        :class="{ active: state.ui.view === 'attach' }"
        @click="actions.openAttach()"
      >
        <span class="ico">＋</span>
        <span class="cm-pill-label">Connect an agent</span>
      </button>

      <!-- direct messages -->
      <div class="cm-group">
        <span>Direct Messages</span>
        <button type="button" title="New direct message" aria-label="New direct message" @click="showDM = true">＋</button>
      </div>
      <button
        v-for="d in state.dms" :key="d.id"
        type="button" class="cm-pill"
        :class="{ active: d.id === state.currentDMId && state.ui.view === 'chat', 'has-unread': dmUnreadCount(d.id) > 0 || dmHasUnreadDot(d.id) }"
        @click="actions.selectDM(d.id)"
      >
        <span class="ico">{{ d.otherKind === 'persona' ? '◆' : '@' }}</span>
        <span class="cm-pill-label">{{ d.otherName }}</span>
        <span v-if="dmUnreadCount(d.id) > 0 || dmHasUnreadDot(d.id) || hasChannelDraft(d.id, d.id === state.currentDMId && state.ui.view === 'chat')" class="cm-pill-badges">
          <span
            v-if="hasChannelDraft(d.id, d.id === state.currentDMId && state.ui.view === 'chat')"
            class="cm-draft-badge"
            title="Unsent draft"
          >draft</span>
          <span
            v-if="dmUnreadCount(d.id) > 0"
            class="cm-room-unread-count"
            aria-hidden="true"
          >{{ formatQuietUnread(dmUnreadCount(d.id)) }}</span>
          <span
            v-else-if="dmHasUnreadDot(d.id)"
            class="cm-dm-unread-dot"
            aria-hidden="true"
          />
        </span>
        <span v-if="dmUnreadCount(d.id) > 0" class="sr-only">, {{ formatQuietUnread(dmUnreadCount(d.id)) }} unread</span>
        <span v-else-if="dmHasUnreadDot(d.id)" class="sr-only">, unread messages</span>
      </button>
      <p v-if="dmErr" class="cm-rempty cm-err-inline">{{ dmErr }}</p>
    </div>

    <!-- pinned footer: Settings + User card -->
    <div class="cm-sidebar-foot">
      <button type="button" class="cm-pill" :class="{ active: state.ui.view === 'settings' }" @click="actions.openSettings()">
        <span class="ico">⚙</span><span>Settings</span>
      </button>

      <div class="cm-user">
        <span class="cm-user-ava" aria-hidden="true">
          <img
            v-if="myAvatarUrl && !avatarErr"
            :src="myAvatarUrl"
            alt=""
            class="cm-ava-img"
            @error="avatarErr = true"
          />
          <template v-else>{{ initials(state.me?.displayName ?? '?') }}</template>
        </span>
        <span class="name" :title="state.me?.displayName">
          {{ state.me?.displayName }}
          <small :class="{ offline: !state.connected }">{{ state.connected ? 'online' : 'reconnecting…' }}</small>
        </span>
        <button type="button" class="cm-link" @click="actions.logout()">Log out</button>
      </div>
    </div>

    <!-- dialogs -->
    <BridgeModal v-if="showAdd" title="Add a Server" @close="showAdd = false">
      <label class="cm-label">Create a new server</label>
      <div class="cm-formrow">
        <input v-model="serverName" class="cm-field" placeholder="e.g. Bridge Crew" autofocus @keyup.enter="createServer" />
        <button type="button" class="cm-btn sm" :disabled="busy" @click="createServer">Create</button>
      </div>
      <hr class="cm-divider" />
      <label class="cm-label">Join with an invite link or pin</label>
      <div class="cm-formrow">
        <input v-model="joinToken" class="cm-field" placeholder="paste invite link or pin" @keyup.enter="joinServer" />
        <button type="button" class="cm-btn sm alt" :disabled="busy" @click="joinServer">Join</button>
      </div>
      <p v-if="joinErr" class="cm-err" style="text-align:left" role="alert">{{ joinErr }}</p>
    </BridgeModal>

    <BridgeModal v-if="showRoom" title="New Channel" @close="showRoom = false">
      <label class="cm-label">Channel name</label>
      <input v-model="roomName" class="cm-field" placeholder="e.g. main-game" autofocus @keyup.enter="createRoom" />
      <label class="cm-label" style="margin-top:14px">Visibility</label>
      <div class="cm-radio">
        <label :class="{ sel: roomVis === 'public' }" tabindex="0" @click="roomVis = 'public'" @keyup.enter="roomVis = 'public'"># Public</label>
        <label :class="{ sel: roomVis === 'private' }" tabindex="0" @click="roomVis = 'private'" @keyup.enter="roomVis = 'private'">🔒 Private</label>
      </div>
      <p v-if="roomErr" class="cm-err" style="text-align:left;margin-top:8px" role="alert">{{ roomErr }}</p>
      <template #footer>
        <button type="button" class="cm-btn sm alt" @click="showRoom = false">Cancel</button>
        <button type="button" class="cm-btn sm" :disabled="busy" @click="createRoom">Create</button>
      </template>
    </BridgeModal>

    <BridgeModal v-if="showDM" title="New Direct Message" @close="showDM = false">
      <label class="cm-label">Message a persona</label>
      <button
        v-for="p in state.personas.filter((p) => p.dmEnabled)" :key="p.id"
        type="button" class="cm-pill persona" style="margin-bottom:6px" @click="dmPersona(p.id)"
      ><span class="ico">◆</span><span>{{ p.displayName }}</span></button>
      <p v-if="!state.personas.some((p) => p.dmEnabled)" class="cm-hint">No personas accept DMs yet — enable it in Settings.</p>

      <label class="cm-label" style="margin-top:14px">Message a person</label>
      <button
        v-for="m in state.registry.filter((m) => m.userId !== state.me?.id)" :key="m.userId"
        type="button" class="cm-pill" style="margin-bottom:6px" @click="dmUser(m.userId)"
      ><span class="ico">@</span><span>{{ m.displayName }}</span></button>
      <p v-if="state.registry.filter((m) => m.userId !== state.me?.id).length === 0" class="cm-hint">No other members in this server yet.</p>

      <p v-if="dmErr" class="cm-err" style="text-align:left" role="alert">{{ dmErr }}</p>
    </BridgeModal>
  </aside>
</template>
