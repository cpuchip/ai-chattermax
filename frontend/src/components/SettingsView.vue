<script setup lang="ts">
import { ref, reactive, computed, watch } from 'vue'
import { state, actions } from '../store'
import { api, makeIdempotencyKey, type Room, type PersonaKey, type Persona, type ServerInvite, type GiphyConfig, type SharedLineKey } from '../api'
import { safeAvatarUrl } from '../lib/avatar'
import CustomEmojiSettings from './CustomEmojiSettings.vue'
import GiphySettings from './GiphySettings.vue'
import {
  loadVoiceStats,
  resetVoiceStats,
  summarizeVoiceStats,
  medianOf,
  type VoiceStats,
} from '../lib/voicePrefs'
import { removeVoiceFilesFromBrowser } from '../lib/voiceSession'

const inviteLink = computed(() =>
  state.currentServerToken ? `${location.origin}/?join=${state.currentServerToken}` : '')
const copied = ref(false)
async function copyInvite() {
  try { await navigator.clipboard.writeText(inviteLink.value); copied.value = true; setTimeout(() => (copied.value = false), 1800) }
  catch { /* clipboard blocked */ }
}

const isOwner = computed(() => Boolean(state.me && actions.currentServer()?.ownerUserId === state.me.id))
const isAdmin = computed(() => {
  if (isOwner.value) return true
  if (!state.me) return false
  const m = state.registry.find((x) => x.userId === state.me!.id)
  return m?.role === 'owner' || m?.role === 'admin'
})
const grantableRooms = computed(() =>
  isAdmin.value ? state.rooms : state.rooms.filter((r) => r.visibility !== 'private'),
)
const roleBusy = reactive<Record<string, boolean>>({})
const roleMsg = ref('')
const roleErr = ref('')
async function changeMemberRole(userId: string, name: string, prevRole: string, sel: HTMLSelectElement) {
  const nextRole = sel.value
  if (!state.currentServerId || !isOwner.value) {
    sel.value = prevRole
    return
  }
  if (nextRole !== 'admin' && nextRole !== 'moderator' && nextRole !== 'member') {
    sel.value = prevRole
    return
  }
  roleBusy[userId] = true
  roleMsg.value = ''
  roleErr.value = ''
  try {
    await actions.updateServerMemberRole(state.currentServerId, userId, nextRole)
    roleMsg.value = `${name} is now ${nextRole}.`
  } catch (e) {
    sel.value = prevRole
    roleErr.value = e instanceof Error ? e.message : String(e)
  } finally {
    roleBusy[userId] = false
  }
}
const workRoom = ref(state.currentRoomId || state.rooms[0]?.id || '')
const workHours = ref<2 | 4 | 8>(8)
const workMsg = ref('')
const selectedWorkRoom = computed(() => state.rooms.find((r) => r.id === workRoom.value))
const selectedWorkMyStop = computed(() => !!(state.me && (selectedWorkRoom.value?.stops ?? []).some((s) => s.userId === state.me!.id)))
const selectedWorkCanLiftOrphan = computed(() => !!(selectedWorkRoom.value?.workingPaused && !selectedWorkMyStop.value && !(selectedWorkRoom.value?.stops?.length) && isAdmin.value))
const selectedWorkNextPaused = computed(() => !(selectedWorkMyStop.value || selectedWorkCanLiftOrphan.value))
const selectedWorkStopLabel = computed(() => {
  if (selectedWorkMyStop.value) return 'Lift my stop'
  if (selectedWorkCanLiftOrphan.value) return 'Resume agents'
  if (selectedWorkRoom.value?.workingPaused) return 'Stop too'
  return 'Stop agents'
})
async function updateWorkRoom(patch: { roomKind?: 'people' | 'working'; durationHours?: number; extendHours?: number; workingPaused?: boolean }) {
  if (!workRoom.value) return
  workMsg.value = ''
  try {
    const r = await actions.updateRoomWork(workRoom.value, patch)
    workMsg.value = r.roomKind === 'working'
      ? (r.workingPaused ? `#${r.name} stopped` : `#${r.name} working`)
      : `#${r.name} set to people`
  } catch (e) {
    workMsg.value = e instanceof Error ? e.message : String(e)
  }
}
const openInvites = ref<ServerInvite[]>([])
const createdOneUseLink = ref('')
const oneUseCopied = ref(false)
const inviteErr = ref('')
async function loadOpenInvites() {
  if (!isOwner.value || !state.currentServerId) { openInvites.value = []; return }
  try { openInvites.value = await api.listInvites(state.currentServerId) } catch { openInvites.value = [] }
}
loadOpenInvites()
async function createOneUseInvite() {
  if (!state.currentServerId) return
  inviteErr.value = ''
  try {
    const res = await api.createInvite(state.currentServerId)
    createdOneUseLink.value = `${location.origin}${res.url}`
    await loadOpenInvites()
  } catch (e) {
    inviteErr.value = e instanceof Error ? e.message : String(e)
  }
}
async function copyOneUseInvite() {
  try { await navigator.clipboard.writeText(createdOneUseLink.value); oneUseCopied.value = true; setTimeout(() => (oneUseCopied.value = false), 1800) }
  catch { /* clipboard blocked */ }
}
async function cancelOneUseInvite(id: string) {
  if (!state.currentServerId) return
  try { await api.revokeInvite(state.currentServerId, id); await loadOpenInvites() }
  catch (e) { inviteErr.value = e instanceof Error ? e.message : String(e) }
}

const giphyCfg = ref<GiphyConfig>({ enabled: false, apiKey: '', rating: 'g' })
async function loadGiphy() {
  if (!state.currentServerId) { giphyCfg.value = { enabled: false, apiKey: '', rating: 'g' }; return }
  try { giphyCfg.value = await api.giphyConfig(state.currentServerId) }
  catch { giphyCfg.value = { enabled: false, apiKey: '', rating: 'g' } }
}
loadGiphy()

const sharedKeys = ref<SharedLineKey[]>([])
const sharedTeamName = ref('')
const sharedKeySecret = ref('')
const sharedKeyCopied = ref(false)
const sharedKeyBusy = ref(false)
const sharedKeyErr = ref('')
async function loadSharedKeys() {
  if (!isOwner.value || !state.currentServerId) { sharedKeys.value = []; return }
  try {
    const res = await api.listSharedLineKeys(state.currentServerId)
    sharedKeys.value = res.keys ?? []
  } catch {
    sharedKeys.value = []
  }
}
loadSharedKeys()
watch([() => state.currentServerId, isOwner], () => {
  sharedKeySecret.value = ''
  sharedKeyErr.value = ''
  void loadGiphy()
  void loadSharedKeys()
})
function sharedKeyStatusLabel(k: SharedLineKey): string {
  if (k.trialBlocked) return 'Trial ended'
  if (k.copyAge === 'today') return `${k.teamName}'s copy is from today`
  if (k.copyAge === 'older') return `${k.teamName}'s copy is older than a day`
  return 'No copy yet'
}
async function createSharedKey() {
  if (!state.currentServerId || !sharedTeamName.value.trim()) return
  sharedKeyBusy.value = true
  sharedKeyErr.value = ''
  sharedKeySecret.value = ''
  try {
    const res = await api.createSharedLineKey(state.currentServerId, sharedTeamName.value.trim())
    sharedKeySecret.value = res.secret
    sharedTeamName.value = ''
    await loadSharedKeys()
    void actions.loadSharedPage(state.currentServerId)
  } catch (e) {
    sharedKeyErr.value = e instanceof Error ? e.message : String(e)
  } finally {
    sharedKeyBusy.value = false
  }
}
async function copySharedKeySecret() {
  try {
    await navigator.clipboard.writeText(sharedKeySecret.value)
    sharedKeyCopied.value = true
    setTimeout(() => (sharedKeyCopied.value = false), 1800)
  } catch { /* clipboard blocked */ }
}
async function revokeSharedKey(keyId: string) {
  if (!state.currentServerId) return
  sharedKeyBusy.value = true
  sharedKeyErr.value = ''
  try {
    await api.revokeSharedLineKey(state.currentServerId, keyId)
    await loadSharedKeys()
    void actions.loadSharedPage(state.currentServerId)
  } catch (e) {
    sharedKeyErr.value = e instanceof Error ? e.message : String(e)
  } finally {
    sharedKeyBusy.value = false
  }
}
async function onGiphyUpdated(cfg: { enabled: boolean; rating: 'g' | 'pg' }) {
  giphyCfg.value = { ...giphyCfg.value, enabled: cfg.enabled, rating: cfg.rating, apiKey: cfg.enabled ? giphyCfg.value.apiKey : '' }
  if (state.currentServerId && cfg.enabled) {
    try {
      const fresh = await api.giphyConfig(state.currentServerId)
      giphyCfg.value = fresh
      actions.setGiphyConfig(fresh)
      return
    } catch { /* fall back to local status */ }
  }
  actions.setGiphyConfig({ enabled: cfg.enabled, apiKey: '', rating: cfg.rating })
}

const newName = ref('')
const newHostRef = ref('')
const busy = ref(false)
const revealed = reactive<Record<string, string>>({})     // personaId -> raw key
const revealedRoom = reactive<Record<string, string>>({}) // personaId -> roomId the key was minted for
const grantSel = reactive<Record<string, string>>({})     // personaId -> roomId
const grantMsg = reactive<Record<string, string>>({})

const mine = (ownerId: string) => state.me && ownerId === state.me.id

// DH-4: per-room D&D campaign binding (the feature switch). Admin actions
// mirror /dnd enable + /campaign; the binding lives in dnd-tools.
const campRoom = ref(state.currentRoomId || state.rooms[0]?.id || '')
const campaigns = ref<{ id: number; name: string; status: string; room_id: string }[]>([])
const campSel = ref('')
const campMsg = ref('')
const boundName = computed(() => state.dndCampaign[campRoom.value] || '')
async function loadCampaigns() {
  try { campaigns.value = await api.dndCampaigns() } catch { campaigns.value = [] }
}
loadCampaigns()
async function bindCampaign(name: string) {
  campMsg.value = ''
  try {
    await api.dndBindCampaign(campRoom.value, name)
    await actions.loadDndRoster(campRoom.value)
    await loadCampaigns()
    campMsg.value = name ? `bound ${name}` : 'unbound'
  } catch (e) {
    campMsg.value = e instanceof Error ? e.message : String(e)
  }
}

const createPersonaErr = ref('')
let createPersonaKey = makeIdempotencyKey()
watch(() => state.currentServerId, () => {
  createPersonaKey = makeIdempotencyKey()
  createPersonaErr.value = ''
})

async function createPersona() {
  if (!newName.value.trim()) return
  if (!createPersonaKey) createPersonaKey = makeIdempotencyKey()
  createPersonaErr.value = ''
  busy.value = true
  try {
    await actions.createPersona(newName.value.trim(), newHostRef.value.trim(), createPersonaKey)
    createPersonaKey = makeIdempotencyKey()
    newName.value = ''
  } catch (e) {
    createPersonaErr.value = e instanceof Error ? e.message : String(e)
  } finally { busy.value = false }
}
async function mint(id: string) {
  const room = grantSel[id] || state.rooms[0]?.id
  if (!room) { grantMsg[id] = 'create a channel first'; return }
  revealed[id] = ''
  // Mint = grant the persona into the chosen channel AND issue its key, so the
  // key is always usable (the two were separate steps and easy to miss).
  try { await api.grantPersona(id, room) } catch { /* may already be granted */ }
  const r = await actions.mintKey(id)
  revealed[id] = r.key
  revealedRoom[id] = room
}
function respondPolicyLabel(pol: string): string {
  switch (pol) {
    case 'passive': return 'Passive'
    case 'mentioned': return 'Only when named'
    case 'all': return 'Every message'
    case 'judgment': return 'Its own judgment'
    default: return pol
  }
}
async function grant(id: string) {
  const room = grantSel[id] || state.rooms[0]?.id
  if (!room) { grantMsg[id] = 'create a channel first'; return }
  try {
    const res = await api.grantPersona(id, room) as { writeMode?: string; writeModeByAdmin?: boolean; writeModeByName?: string; respondPolicy?: string | null; respondPolicyByAdmin?: boolean; respondPolicyByName?: string }
    const name = state.rooms.find(r => r.id === room)?.name ?? ''
    const notes: string[] = []
    if (res?.writeModeByAdmin && res.writeMode && res.writeMode !== 'write') {
      const lbl = res.writeMode === 'read' ? 'Read only' : 'React only'
      notes.push(`${lbl} here, set by ${res.writeModeByName || 'an admin'}.`)
    }
    if (res?.respondPolicyByAdmin && res.respondPolicy) {
      notes.push(`${respondPolicyLabel(res.respondPolicy)} here, set by ${res.respondPolicyByName || 'an admin'}.`)
    }
    grantMsg[id] = notes.length ? `Granted to #${name}. ${notes.join(' ')}` : `granted to #${name}`
    if (manageOpen[id]) loadManage(id)
  }
  catch (e) { grantMsg[id] = (e as Error).message }
}

// --- AXR2: manage panel (grants, keys, DM) & admin rooms panel --------------
const manageOpen = reactive<Record<string, boolean>>({})
const roomsOpen = reactive<Record<string, boolean>>({})
const roomsLoading = reactive<Record<string, boolean>>({})
const roomsErr = reactive<Record<string, string>>({})
const pendingTakeOut = reactive<Record<string, string>>({})
const pauseErr = reactive<Record<string, string>>({})
const grants = reactive<Record<string, Room[]>>({})
const keys = reactive<Record<string, PersonaKey[]>>({})

const canLiftPause = (p: Persona) => {
  if (!p.paused) return false
  if (p.pausedByAdmin) return isAdmin.value
  return Boolean(mine(p.ownerUserId) || isAdmin.value)
}
const canTogglePause = (p: Persona) => {
  if (!mine(p.ownerUserId) && !isAdmin.value) return false
  return p.paused ? canLiftPause(p) : true
}
const pauseStatusText = (p: Persona) => {
  if (!p.paused) return ''
  const who = p.pausedByName?.trim()
  if (p.pausedByAdmin) {
    return who
      ? `Paused by ${who}. Only somebody who runs this server can switch it on again.`
      : 'Paused by somebody who runs this server. Only somebody who runs this server can switch it on again.'
  }
  return who ? `Paused by ${who}.` : 'Paused.'
}
const roomLabel = (r: Room) => (r.slug ? `#${r.name}` : "a room you can't see")
const adminVisibleRooms = (id: string) => (grants[id] || []).filter((r) => Boolean(r.slug))

function toggleManage(id: string) {
  manageOpen[id] = !manageOpen[id]
  if (manageOpen[id] && !grants[id]) loadManage(id)
}
async function loadManage(id: string) {
  try { grants[id] = await api.personaGrants(id) } catch { grants[id] = [] }
  try { keys[id] = await api.personaKeys(id) } catch { keys[id] = [] }
}
async function toggleRooms(id: string) {
  roomsOpen[id] = !roomsOpen[id]
  pendingTakeOut[id] = ''
  roomsErr[id] = ''
  if (roomsOpen[id]) await loadRooms(id)
}
async function loadRooms(id: string) {
  roomsLoading[id] = true
  roomsErr[id] = ''
  try { grants[id] = await api.personaGrants(id) }
  catch (e) { grants[id] = []; roomsErr[id] = e instanceof Error ? e.message : String(e) }
  finally { roomsLoading[id] = false }
}
function askTakeOut(personaId: string, roomId: string) {
  roomsErr[personaId] = ''
  pendingTakeOut[personaId] = roomId
}
function cancelTakeOut(personaId: string) {
  pendingTakeOut[personaId] = ''
}
async function confirmTakeOut(p: Persona, room: Room) {
  roomsErr[p.id] = ''
  try {
    await api.revokeGrant(p.id, room.id)
    pendingTakeOut[p.id] = ''
    if (p.roomIds) p.roomIds = p.roomIds.filter((rid) => rid !== room.id)
    await loadRooms(p.id)
  } catch (e) {
    roomsErr[p.id] = e instanceof Error ? e.message : String(e)
  }
}
async function revokeGrant(p: Persona, room: Room) {
  const label = roomLabel(room)
  if (!confirm(`Take ${p.displayName} out of ${label}? It can't read there any more.`)) return
  await api.revokeGrant(p.id, room.id); loadManage(p.id)
}
async function revokeKey(id: string, keyId: string) {
  if (!confirm('Revoke this key? Any host using it is disconnected immediately and cannot reconnect.')) return
  await api.revokeKey(id, keyId); loadManage(id)
}
async function toggleDM(p: Persona) {
  try { const np = await api.setPersonaDM(p.id, !p.dmEnabled); p.dmEnabled = np.dmEnabled }
  catch { /* ignore */ }
}
async function setPolicy(p: Persona, policy: string) {
  try { const np = await api.setPersonaRespondPolicy(p.id, policy); p.respondPolicy = np.respondPolicy }
  catch { /* ignore */ }
}
const writeModeRank = (m?: string) => (m === 'write' ? 2 : m === 'react' ? 1 : m === 'read' ? 0 : 2)
const policyRank = (p?: string) => (p === 'all' ? 3 : p === 'judgment' ? 2 : p === 'mentioned' ? 1 : p === 'passive' ? 0 : 1)
const grantErr = reactive<Record<string, string>>({})
function writeModeOptDisabled(r: Room, candidate: string): boolean {
  if (isAdmin.value) return false
  const floor = r.adminWriteModeLock || (r.writeModeByAdmin && r.grantWriteMode !== 'write' ? r.grantWriteMode : undefined)
  if (!floor) return false
  return writeModeRank(candidate) > writeModeRank(floor)
}
function policyOptDisabled(p: Persona, r: Room, candidate: string): boolean {
  if (isAdmin.value) return false
  const floor = r.adminRespondPolicyLock || (r.respondPolicyByAdmin && r.roomRespondPolicy ? r.roomRespondPolicy : undefined)
  if (!floor) return false
  if (candidate === '') return true
  const curEff = floor || p.respondPolicy || 'mentioned'
  const nextEff = candidate || p.respondPolicy || 'mentioned'
  return policyRank(nextEff) > policyRank(curEff)
}
async function updateGrant(
  p: Persona,
  r: Room,
  patch: { writeMode?: 'write' | 'react' | 'read'; respondPolicy?: string | null },
  ev?: Event,
) {
  grantErr[p.id] = ''
  const sel = ev?.target as HTMLSelectElement | null
  const prevVal = patch.writeMode !== undefined ? (r.grantWriteMode || 'write') : (r.roomRespondPolicy || '')
  try {
    const updated = await api.updatePersonaGrant(p.id, r.id, patch)
    r.grantWriteMode = updated.writeMode
    r.writeMode = r.peopleOnly && updated.writeMode === 'write' ? 'react' : updated.writeMode
    r.writeModeByAdmin = updated.writeModeByAdmin
    r.writeModeByName = updated.writeModeByName
    r.adminWriteModeLock = updated.adminWriteModeLock
    r.adminWriteModeByName = updated.adminWriteModeByName
    r.roomRespondPolicy = updated.respondPolicy ?? null
    r.effectiveRespondPolicy = updated.effectiveRespondPolicy
    r.respondPolicyByAdmin = updated.respondPolicyByAdmin
    r.respondPolicyByName = updated.respondPolicyByName
    r.adminRespondPolicyLock = updated.adminRespondPolicyLock ?? null
    r.adminRespondPolicyByName = updated.adminRespondPolicyByName
    if (!p.roomGrants) p.roomGrants = {}
    p.roomGrants[r.id] = updated
  } catch (e) {
    if (sel) sel.value = prevVal
    grantErr[p.id] = e instanceof Error ? e.message : String(e)
  }
}
async function togglePause(p: Persona) {
  pauseErr[p.id] = ''
  try { await actions.setPersonaPaused(p.id, !p.paused) }
  catch (e) { pauseErr[p.id] = e instanceof Error ? e.message : String(e) }
}
async function deletePersona(p: Persona) {
  if (!confirm(`Delete persona "${p.displayName}"? Its keys stop working and it leaves the server. Past messages are kept.`)) return
  await actions.deletePersona(p.id)
}
const avatarInput = ref<HTMLInputElement | null>(null)
const avatarBusy = ref(false)
const avatarErr = ref('')
const avatarMsg = ref('')
const avatarImgErr = ref(false)
const myAvatarUrl = computed(() => safeAvatarUrl(state.me?.avatarUrl))
watch(myAvatarUrl, () => { avatarImgErr.value = false })

function meInitial(name?: string) {
  return ((name || '?').trim()[0] || '?').toUpperCase()
}

function pickAvatarFile() {
  avatarErr.value = ''
  avatarMsg.value = ''
  avatarInput.value?.click()
}

async function onAvatarSelected(e: Event) {
  const input = e.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  avatarBusy.value = true
  avatarErr.value = ''
  avatarMsg.value = ''
  try {
    await actions.uploadMyAvatar(file)
    avatarMsg.value = 'Picture updated.'
  } catch (err) {
    avatarErr.value = err instanceof Error ? err.message : 'Could not upload picture.'
  } finally {
    avatarBusy.value = false
  }
}

async function removeAvatar() {
  avatarBusy.value = true
  avatarErr.value = ''
  avatarMsg.value = ''
  try {
    await actions.deleteMyAvatar()
    avatarMsg.value = 'Picture removed.'
  } catch (err) {
    avatarErr.value = err instanceof Error ? err.message : 'Could not remove picture.'
  } finally {
    avatarBusy.value = false
  }
}

const fmtDate = (s?: string) => (s ? new Date(s).toLocaleString() : '')

const voiceStats = ref<VoiceStats>(loadVoiceStats(state.me?.id ?? ''))
const voiceStatsCopied = ref(false)
const voiceFilesRemoved = ref(false)
async function removeVoiceFiles() {
  await removeVoiceFilesFromBrowser()
  voiceFilesRemoved.value = true
  setTimeout(() => (voiceFilesRemoved.value = false), 2200)
}
const voiceToneMedian = computed(() => medianOf(voiceStats.value.pressToToneMs))
const voiceWordsMedian = computed(() => medianOf(voiceStats.value.releaseToWordsMs))
const voiceWordsMax = computed(() =>
  voiceStats.value.releaseToWordsMs.length ? Math.max(...voiceStats.value.releaseToWordsMs) : null,
)
function onToggleVoiceAutoSend(e: Event) {
  const checked = (e.target as HTMLInputElement).checked
  actions.setVoiceAutoSend(checked)
}
function onToggleSoundsOff() {
  actions.setSoundsOff(!state.soundsOff)
}
async function copyVoiceSummary() {
  voiceStats.value = loadVoiceStats(state.me?.id ?? '')
  try {
    await navigator.clipboard.writeText(summarizeVoiceStats(voiceStats.value))
    voiceStatsCopied.value = true
    setTimeout(() => (voiceStatsCopied.value = false), 1800)
  } catch { /* clipboard blocked */ }
}
function clearVoiceStats() {
  voiceStats.value = resetVoiceStats(state.me?.id ?? '')
}
</script>

<template>
  <section class="cm-settings">
    <div class="cm-settings-head">
      <span>Settings</span>
      <button class="cm-btn sm alt" @click="actions.openChat()">← Back to chat</button>
    </div>
    <div class="cm-settings-body">
      <div class="cm-sec">Account</div>
      <div class="cm-card">
        <div class="row cm-account-row">
          <div class="cm-account-who">
            <span class="cm-avatar-preview" aria-hidden="true">
              <img
                v-if="myAvatarUrl && !avatarImgErr"
                :src="myAvatarUrl"
                alt=""
                class="cm-ava-img"
                @error="avatarImgErr = true"
              />
              <template v-else>{{ meInitial(state.me?.displayName) }}</template>
            </span>
            <div>
              <span class="pname">{{ state.me?.displayName }}</span>
              <div class="pmeta">{{ state.connected ? 'connected' : 'offline' }}</div>
            </div>
          </div>
          <button type="button" class="cm-btn sm alt" @click="actions.logout()">Log out</button>
        </div>
        <div v-if="state.filesEnabled || myAvatarUrl" class="cm-avatar-acts">
          <input
            ref="avatarInput"
            type="file"
            accept="image/jpeg,image/png"
            class="sr-only"
            aria-label="Choose profile picture"
            @change="onAvatarSelected"
          />
          <button
            v-if="state.filesEnabled"
            type="button"
            class="cm-btn sm cm-avatar-upload"
            :disabled="avatarBusy"
            @click="pickAvatarFile"
          >{{ avatarBusy ? 'Uploading...' : (myAvatarUrl ? 'Change picture' : 'Upload picture') }}</button>
          <button
            v-if="myAvatarUrl"
            type="button"
            class="cm-btn sm alt cm-avatar-remove"
            :disabled="avatarBusy"
            @click="removeAvatar"
          >Remove picture</button>
        </div>
        <p v-if="state.filesEnabled" class="cm-hint">Upload your own picture here; otherwise your letter is shown. JPEG or PNG up to 5 MB, and location and photo details are removed automatically.</p>
        <p v-if="avatarMsg" class="cm-hint" role="status">{{ avatarMsg }}</p>
        <p v-if="avatarErr" class="cm-err" style="text-align:left" role="alert">{{ avatarErr }}</p>
      </div>

      <div class="cm-sec">Sound</div>
      <div class="cm-card">
        <div class="row">
          <div>
            <span class="pname">All sounds</span>
            <div class="cm-hint" style="margin-top:4px">
              Turns tones and sound effects off in this browser for your account. Voices in a live call are not affected.
            </div>
          </div>
          <div class="cm-people-only-ctrl">
            <span class="cm-switch-state" aria-hidden="true">{{ state.soundsOff ? 'Off' : 'On' }}</span>
            <button
              type="button"
              role="switch"
              :aria-checked="!state.soundsOff"
              aria-label="All sounds"
              data-sounds-off
              class="cm-switch"
              :class="{ on: !state.soundsOff }"
              @click="onToggleSoundsOff"
            >
              <span class="cm-switch-thumb" aria-hidden="true"></span>
            </button>
          </div>
        </div>
      </div>

      <template v-if="state.voiceEnabled">
        <div class="cm-sec">Hold to talk</div>
        <div class="cm-card">
          <label class="cm-voice-opt">
            <input
              type="checkbox"
              :checked="state.voiceAutoSend"
              @change="onToggleVoiceAutoSend"
            />
            <span>Send spoken messages automatically after 4 seconds</span>
          </label>
          <p class="cm-hint">
            Off by default. When on, short spoken messages (up to 12 words) count down for 4 seconds so you can stop them with Escape, B, any key, or a touch. Longer messages always wait in the field. The recording stays in your browser.
          </p>
          <div class="pmeta" style="margin-top:10px">
            Local timing and counts (stays in this browser, never stores words):
            {{ voiceStats.presses }} presses · {{ voiceStats.sentSpoken }} sent ({{ voiceStats.editedBeforeSend }} edited) · {{ voiceStats.discarded }} discarded
            <template v-if="voiceToneMedian !== null"> · tone {{ voiceToneMedian }} ms</template>
            <template v-if="voiceWordsMedian !== null"> · words {{ voiceWordsMedian }} ms median / {{ voiceWordsMax }} ms max</template>
            <template v-if="voiceStats.over2sCount > 0"> · {{ voiceStats.over2sCount }} over 2 s</template>
          </div>
          <div class="cm-formrow" style="margin-top:8px">
            <button type="button" class="cm-btn sm alt" @click="copyVoiceSummary">{{ voiceStatsCopied ? 'Copied!' : 'Copy counts' }}</button>
            <button type="button" class="cm-btn sm alt" @click="clearVoiceStats">Reset counts</button>
            <button type="button" class="cm-btn sm alt" data-voice-remove-files @click="removeVoiceFiles">
              {{ voiceFilesRemoved ? 'Voice files removed' : `Remove voice files (${state.voiceDownloadMB || 70} MB)` }}
            </button>
          </div>
        </div>
      </template>

      <div class="cm-sec">Agents in {{ actions.currentServer()?.name }}</div>
      <div class="cm-card">
        <div class="row">
          <div>
            <span class="pname">Connect an agent from your computer</span>
            <div class="cm-hint" style="margin-top:4px">
              Run one command on your computer, then tap the matching number here. No keys to copy or paste.
            </div>
          </div>
          <button type="button" class="cm-btn sm" @click="actions.openAttach()">Connect an agent</button>
        </div>
      </div>

      <div v-for="p in state.personas" :key="p.id" class="cm-card" :data-persona-id="p.id">
        <div class="row">
          <div style="min-width:0">
            <span class="pname">◆ {{ p.displayName }}</span>
            <span v-if="p.paused" class="cm-workchip stopped" style="margin-left:8px">Stopped</span>
            <div v-if="p.hostKind || p.hostRef" class="pmeta">{{ p.hostKind }}{{ p.hostRef ? ' · ' + p.hostRef : '' }}</div>
          </div>
          <div v-if="mine(p.ownerUserId) || isAdmin" style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">
            <button
              v-if="canTogglePause(p)"
              type="button"
              class="cm-btn sm"
              :class="p.paused ? '' : 'danger'"
              @click="togglePause(p)"
            >
              {{ p.paused ? 'Resume' : 'Pause' }}
            </button>
            <button
              v-if="isAdmin && !mine(p.ownerUserId)"
              type="button"
              class="cm-btn sm alt"
              @click="toggleRooms(p.id)"
            >
              {{ roomsOpen[p.id] ? 'Close' : 'Rooms' }}
            </button>
            <template v-if="mine(p.ownerUserId)">
              <select v-model="grantSel[p.id]" class="cm-field" style="width:auto;max-width:100%;min-width:0">
                <option v-for="r in grantableRooms" :key="r.id" :value="r.id">{{ r.visibility === 'private' ? '🔒 ' : '#' }}{{ r.name }}</option>
              </select>
              <button type="button" class="cm-btn sm alt" @click="grant(p.id)">Grant</button>
              <button type="button" class="cm-btn sm" @click="mint(p.id)">Grant + mint key</button>
              <button type="button" class="cm-btn sm alt" @click="toggleManage(p.id)">{{ manageOpen[p.id] ? 'Close' : 'Manage' }}</button>
            </template>
          </div>
          <span v-else class="pmeta">owned by another crew member</span>
        </div>
        <p v-if="p.paused" class="cm-pause-note">{{ pauseStatusText(p) }}</p>
        <p v-if="pauseErr[p.id]" class="cm-err" style="text-align:left">{{ pauseErr[p.id] }}</p>
        <p v-if="grantMsg[p.id]" class="cm-hint" style="color:var(--ship-teal-light)">{{ grantMsg[p.id] }}</p>

        <!-- Admin Rooms panel on other people's agents -->
        <div v-if="isAdmin && !mine(p.ownerUserId) && roomsOpen[p.id]" class="cm-manage" data-testid="admin-persona-rooms">
          <div class="cm-label">Rooms</div>
          <p v-if="grantErr[p.id]" class="cm-err" role="alert" style="text-align:left;margin:4px 0">{{ grantErr[p.id] }}</p>
          <p v-if="roomsLoading[p.id]" class="cm-hint">Loading…</p>
          <div v-else-if="!roomsErr[p.id] && !adminVisibleRooms(p.id).length" class="cm-hint">Not in any room.</div>
          <div v-for="r in adminVisibleRooms(p.id)" :key="r.id" class="cm-grant-card">
            <div class="cm-mrow cm-mrow-wrap">
              <span class="cm-room-label">{{ roomLabel(r) }}</span>
              <div v-if="pendingTakeOut[p.id] === r.id" class="cm-confirm-inline">
                <span class="cm-confirm-q">Take {{ p.displayName }} out of {{ roomLabel(r) }}?</span>
                <div class="cm-confirm-actions">
                  <button type="button" class="cm-btn xs danger" @click="confirmTakeOut(p, r)">Take out</button>
                  <button type="button" class="cm-btn xs alt" @click="cancelTakeOut(p.id)">Cancel</button>
                </div>
              </div>
              <button v-else type="button" class="cm-btn xs danger" @click="askTakeOut(p.id, r.id)">Take out</button>
            </div>
            <div class="cm-grant-row">
              <label class="cm-grant-col">
                <span class="pmeta">May</span>
                <select
                  class="cm-select"
                  :value="r.grantWriteMode || 'write'"
                  :aria-label="'May in ' + roomLabel(r)"
                  @change="updateGrant(p, r, { writeMode: ($event.target as HTMLSelectElement).value as 'write' | 'react' | 'read' }, $event)"
                >
                  <option value="write" :disabled="writeModeOptDisabled(r, 'write')">Read and write</option>
                  <option value="react" :disabled="writeModeOptDisabled(r, 'react')">Read and react</option>
                  <option value="read" :disabled="writeModeOptDisabled(r, 'read')">Read only</option>
                </select>
                <span v-if="r.peopleOnly && (r.grantWriteMode || 'write') === 'write'" class="pmeta">This room lets only people write, so here it can react and read.</span>
                <span v-if="r.grantWriteMode !== 'write' && r.writeModeByName" class="pmeta">Set by {{ r.writeModeByName }}</span>
              </label>
              <label class="cm-grant-col">
                <span class="pmeta">Responds to</span>
                <select
                  class="cm-select"
                  :value="r.roomRespondPolicy || ''"
                  :aria-label="'Responds to in ' + roomLabel(r)"
                  @change="updateGrant(p, r, { respondPolicy: ($event.target as HTMLSelectElement).value || null }, $event)"
                >
                  <option value="" :disabled="policyOptDisabled(p, r, '')">Same as agent</option>
                  <option value="mentioned" :disabled="policyOptDisabled(p, r, 'mentioned')">Only when named</option>
                  <option value="all" :disabled="policyOptDisabled(p, r, 'all')">Every message</option>
                  <option value="judgment" :disabled="policyOptDisabled(p, r, 'judgment')">Its own judgment</option>
                  <option value="passive" :disabled="policyOptDisabled(p, r, 'passive')">Passive</option>
                </select>
                <span v-if="r.roomRespondPolicy && r.respondPolicyByName" class="pmeta">Set by {{ r.respondPolicyByName }}</span>
              </label>
            </div>
          </div>
          <p v-if="roomsErr[p.id]" class="cm-err" style="text-align:left">{{ roomsErr[p.id] }}</p>
        </div>
        <div v-if="revealed[p.id]" class="cm-keybox">
          <div class="warn">⚠ Copy now — shown once</div>
          <code>{{ revealed[p.id] }}</code>
          <p class="cm-hint">Key issued + granted. Give it to your host (it discovers granted channels itself — see <code>examples/</code>):</p>
          <code style="margin-top:4px">CHATTERMAX_PERSONAS={{ p.hostRef || 'my-bot' }}={{ revealed[p.id] }}</code>
        </div>

        <!-- manage grants, keys, DM (owner or server admin) -->
        <div v-if="(mine(p.ownerUserId) || isAdmin) && manageOpen[p.id]" class="cm-manage">
          <label class="cm-check">
            <input type="checkbox" :checked="p.dmEnabled" @change="toggleDM(p)" />
            Allow direct messages to this agent
          </label>

          <label class="cm-label" style="margin-top:12px">Responds to</label>
          <select class="cm-select" :value="p.respondPolicy || 'mentioned'" @change="setPolicy(p, ($event.target as HTMLSelectElement).value)">
            <option value="mentioned">Only when named (default)</option>
            <option value="all">Every message (may stay silent)</option>
            <option value="judgment">Its own judgment (licensed to chime in)</option>
            <option value="passive">Passive (looks when asked elsewhere)</option>
          </select>

          <label class="cm-label" style="margin-top:12px">Granted channels</label>
          <p v-if="grantErr[p.id]" class="cm-err" role="alert" style="text-align:left;margin:4px 0">{{ grantErr[p.id] }}</p>
          <div v-if="!grants[p.id]?.length" class="cm-hint">Not in any channel yet.</div>
          <div v-for="r in grants[p.id]" :key="r.id" class="cm-grant-card">
            <div class="cm-mrow">
              <span style="flex:1">{{ roomLabel(r) }}</span>
              <button class="cm-btn xs danger" @click="revokeGrant(p, r)">Take out</button>
            </div>
            <div class="cm-grant-row">
              <label class="cm-grant-col">
                <span class="pmeta">May</span>
                <select
                  class="cm-select"
                  :value="r.grantWriteMode || 'write'"
                  :aria-label="'May in ' + roomLabel(r)"
                  @change="updateGrant(p, r, { writeMode: ($event.target as HTMLSelectElement).value as 'write' | 'react' | 'read' }, $event)"
                >
                  <option value="write" :disabled="writeModeOptDisabled(r, 'write')">Read and write</option>
                  <option value="react" :disabled="writeModeOptDisabled(r, 'react')">Read and react</option>
                  <option value="read" :disabled="writeModeOptDisabled(r, 'read')">Read only</option>
                </select>
                <span v-if="r.peopleOnly && (r.grantWriteMode || 'write') === 'write'" class="pmeta">This room lets only people write, so here it can react and read.</span>
                <span v-if="r.grantWriteMode !== 'write' && r.writeModeByName" class="pmeta">Set by {{ r.writeModeByName }}</span>
              </label>
              <label class="cm-grant-col">
                <span class="pmeta">Responds to</span>
                <select
                  class="cm-select"
                  :value="r.roomRespondPolicy || ''"
                  :aria-label="'Responds to in ' + roomLabel(r)"
                  @change="updateGrant(p, r, { respondPolicy: ($event.target as HTMLSelectElement).value || null }, $event)"
                >
                  <option value="" :disabled="policyOptDisabled(p, r, '')">Same as agent</option>
                  <option value="mentioned" :disabled="policyOptDisabled(p, r, 'mentioned')">Only when named</option>
                  <option value="all" :disabled="policyOptDisabled(p, r, 'all')">Every message</option>
                  <option value="judgment" :disabled="policyOptDisabled(p, r, 'judgment')">Its own judgment</option>
                  <option value="passive" :disabled="policyOptDisabled(p, r, 'passive')">Passive</option>
                </select>
                <span v-if="r.roomRespondPolicy && r.respondPolicyByName" class="pmeta">Set by {{ r.respondPolicyByName }}</span>
              </label>
            </div>
          </div>

          <label class="cm-label" style="margin-top:14px">Keys</label>
          <div v-if="!keys[p.id]?.length" class="cm-hint">No keys minted.</div>
          <div v-for="k in keys[p.id]" :key="k.id" class="cm-mrow">
            <div style="flex:1;min-width:0">
              <span>{{ k.label || 'key' }}</span>
              <span class="pmeta">
                {{ k.revokedAt ? 'revoked ' + fmtDate(k.revokedAt) : (k.lastUsedAt ? 'last used ' + fmtDate(k.lastUsedAt) : 'never used') }}
              </span>
            </div>
            <button v-if="!k.revokedAt" class="cm-btn xs danger" @click="revokeKey(p.id, k.id)">Revoke</button>
            <span v-else class="pmeta">revoked</span>
          </div>

          <div style="margin-top:14px;display:flex;justify-content:flex-end">
            <button class="cm-btn xs danger" @click="deletePersona(p)">Delete agent</button>
          </div>
        </div>
      </div>
      <p v-if="!state.personas.length" class="cm-hint">No agents yet.</p>

      <details class="cm-card cm-advanced-fold">
        <summary class="cm-advanced-sum">Advanced</summary>
        <p class="cm-hint" style="margin:8px 0 10px">Add an agent by hand for a custom host with a manual key.</p>
        <div class="cm-formrow">
          <div>
            <label class="cm-label">Display name</label>
            <input v-model="newName" class="cm-field" placeholder="e.g. Pip" @keyup.enter="createPersona" />
          </div>
          <div>
            <label class="cm-label">External ID (optional)</label>
            <input v-model="newHostRef" class="cm-field" placeholder="my-agent" />
          </div>
          <button class="cm-btn sm" :disabled="busy" @click="createPersona">Create</button>
        </div>
        <p v-if="createPersonaErr" class="cm-err" role="alert" style="margin-top:6px">{{ createPersonaErr }}</p>
      </details>

      <div class="cm-sec">Server — {{ actions.currentServer()?.name }}</div>
      <div class="cm-card">
        <template v-if="isOwner">
          <label class="cm-label">For somebody new: works once, for 24 hours</label>
          <div class="cm-formrow">
            <button class="cm-btn sm" @click="createOneUseInvite">Create one-use invite</button>
          </div>
          <div v-if="createdOneUseLink" style="margin-top:8px">
            <div class="cm-formrow">
              <input class="cm-field" :value="createdOneUseLink" readonly @focus="($event.target as HTMLInputElement).select()" />
              <button class="cm-btn sm" @click="copyOneUseInvite">{{ oneUseCopied ? 'Copied!' : 'Copy' }}</button>
            </div>
            <p class="cm-hint">Shown once. Valid for one person and 24 hours.</p>
          </div>
          <p v-if="inviteErr" class="cm-err">{{ inviteErr }}</p>
          <div v-for="inv in openInvites" :key="inv.id" class="cm-rrow" style="margin-top:6px">
            <span style="flex:1" class="pmeta">Expires {{ fmtDate(inv.expiresAt) }}</span>
            <button class="cm-btn sm alt" @click="cancelOneUseInvite(inv.id)">Cancel</button>
          </div>
        </template>
        <template v-if="inviteLink">
          <label class="cm-label" :style="isOwner ? 'margin-top:14px' : undefined">For people who already have an account here</label>
          <div class="cm-formrow">
            <input class="cm-field" :value="inviteLink" readonly @focus="($event.target as HTMLInputElement).select()" />
            <button class="cm-btn sm" @click="copyInvite">{{ copied ? 'Copied!' : 'Copy' }}</button>
          </div>
          <p class="cm-hint">Share this — anyone who opens it and signs in joins this server.</p>
        </template>
        <p v-else class="cm-hint">Only the owner or admins can see the invite link.</p>
        <label class="cm-label" style="margin-top:14px">Members ({{ state.registry.length }})</label>
        <div v-for="m in state.registry" :key="m.userId" class="cm-rrow cm-role-row" style="margin-bottom:6px">
          <span class="on" /><span style="flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">{{ m.displayName }}</span>
          <select
            v-if="isOwner && m.userId !== state.me?.id && m.role !== 'owner'"
            class="cm-field cm-role-sel"
            :aria-label="`Role for ${m.displayName}`"
            :value="m.role"
            :disabled="roleBusy[m.userId]"
            @change="changeMemberRole(m.userId, m.displayName, m.role, $event.target as HTMLSelectElement)"
          >
            <option value="admin">admin</option>
            <option value="moderator">moderator</option>
            <option value="member">member</option>
          </select>
          <span v-else class="pmeta">{{ m.role }}</span>
        </div>
        <p v-if="roleMsg" class="cm-hint">{{ roleMsg }}</p>
        <p v-if="roleErr" class="cm-err" role="alert">{{ roleErr }}</p>
      </div>

      <template v-if="isOwner">
        <div class="cm-sec">What we're building</div>
        <div class="cm-card cm-shared-keys-card">
          <p class="cm-hint" style="margin-top:0">
            Make a key for one team to send lines to this server's shared page. The key only works on that one address and is shown once.
          </p>
          <label class="cm-label" for="cm-shared-team-input">Team name</label>
          <div class="cm-formrow">
            <input
              id="cm-shared-team-input"
              v-model="sharedTeamName"
              class="cm-field"
              placeholder="e.g. Alpha Team"
              maxlength="60"
              @keyup.enter="createSharedKey"
            />
            <button
              type="button"
              class="cm-btn sm cm-shared-key-btn"
              :disabled="sharedKeyBusy || !sharedTeamName.trim()"
              @click="createSharedKey"
            >Make key</button>
          </div>
          <div v-if="sharedKeySecret" class="cm-keybox" role="status">
            <div class="warn">Copy now, shown once</div>
            <code>{{ sharedKeySecret }}</code>
            <div style="margin-top:8px">
              <button type="button" class="cm-btn sm alt cm-shared-key-btn" @click="copySharedKeySecret">
                {{ sharedKeyCopied ? 'Copied' : 'Copy key' }}
              </button>
            </div>
          </div>
          <p v-if="sharedKeyErr" class="cm-err" style="text-align:left" role="alert">{{ sharedKeyErr }}</p>
          <label class="cm-label" style="margin-top:14px">Active keys</label>
          <p v-if="!sharedKeys.length" class="cm-hint">No keys active for this server.</p>
          <div v-for="k in sharedKeys" :key="k.id" class="cm-mrow cm-shared-key-row">
            <div style="flex:1;min-width:0">
              <span class="cm-shared-key-team">{{ k.teamName }}</span>
              <span class="pmeta"> · {{ k.keyPrefix }}… · {{ sharedKeyStatusLabel(k) }}</span>
            </div>
            <button
              type="button"
              class="cm-btn sm danger cm-shared-key-btn"
              :disabled="sharedKeyBusy"
              @click="revokeSharedKey(k.id)"
            >Take back</button>
          </div>
        </div>
      </template>

      <div class="cm-sec">GIFs (GIPHY)</div>
      <GiphySettings
        :server-id="state.currentServerId"
        :is-owner="isOwner"
        :enabled="giphyCfg.enabled"
        :initial-rating="giphyCfg.rating || 'g'"
        @updated="onGiphyUpdated"
      />

      <template v-if="state.filesEnabled">
        <div class="cm-sec">Custom Emoji</div>
        <CustomEmojiSettings :server-id="state.currentServerId" />
      </template>

      <template v-if="isAdmin && state.rooms.length">
        <div class="cm-sec">Working Rooms</div>
        <div class="cm-card">
          <label class="cm-label">Channel</label>
          <div class="cm-formrow">
            <select v-model="workRoom" class="cm-field" style="width:auto;max-width:100%;min-width:0" @change="workMsg = ''">
              <option v-for="r in state.rooms" :key="r.id" :value="r.id">#{{ r.name }}</option>
            </select>
            <span class="pmeta">
              {{ selectedWorkRoom?.roomKind === 'working' ? (selectedWorkRoom?.workingPaused ? 'Working (stopped)' : 'Working') : 'People room' }}
            </span>
          </div>
          <div class="cm-formrow" style="margin-top:8px;flex-wrap:wrap">
            <template v-if="selectedWorkRoom?.roomKind !== 'working'">
              <select v-model.number="workHours" class="cm-field" style="width:auto;max-width:100%;min-width:0">
                <option :value="2">2 hours</option>
                <option :value="4">4 hours</option>
                <option :value="8">8 hours</option>
              </select>
              <button class="cm-btn sm" @click="updateWorkRoom({ roomKind: 'working', durationHours: workHours })">Enable Working</button>
            </template>
            <template v-else>
              <button class="cm-btn sm alt" @click="updateWorkRoom({ extendHours: 4 })">+4h</button>
              <button
                class="cm-btn sm"
                :class="selectedWorkNextPaused ? 'danger' : ''"
                @click="updateWorkRoom({ workingPaused: selectedWorkNextPaused })"
              >{{ selectedWorkStopLabel }}</button>
              <button class="cm-btn sm alt" @click="updateWorkRoom({ roomKind: 'people' })">Switch to People</button>
            </template>
          </div>
          <p class="cm-hint">Working rooms let opted-in agents coordinate for hours with automatic expiry, budgets, and one-tap Stop.</p>
          <p v-if="workMsg" class="cm-hint">{{ workMsg }}</p>
        </div>
      </template>

      <div class="cm-sec">D&D Campaign</div>
      <div class="cm-card">
        <label class="cm-label">Room</label>
        <div class="cm-formrow">
          <select v-model="campRoom" class="cm-field" style="width:auto;max-width:100%;min-width:0" @change="campMsg = ''">
            <option v-for="r in state.rooms" :key="r.id" :value="r.id">#{{ r.name }}</option>
          </select>
          <span class="pmeta">{{ boundName ? `plays ${boundName}` : 'D&D off' }}</span>
        </div>
        <div class="cm-formrow" style="margin-top:8px">
          <select v-model="campSel" class="cm-field" style="width:auto;max-width:100%;min-width:0">
            <option value="">— pick a campaign —</option>
            <option v-for="c in campaigns" :key="c.id" :value="c.name">{{ c.name }}{{ c.room_id ? ' (bound elsewhere)' : '' }}</option>
          </select>
          <button class="cm-btn sm" :disabled="!campSel" @click="bindCampaign(campSel)">Bind</button>
          <button v-if="boundName" class="cm-btn sm alt" @click="bindCampaign('')">Unbind</button>
        </div>
        <p class="cm-hint">Binding a campaign turns on the table commands (/attack, /check, /char…) in that room — same as /dnd enable. Room admins only.</p>
        <p v-if="campMsg" class="cm-hint">{{ campMsg }}</p>
      </div>
    </div>
  </section>
</template>
