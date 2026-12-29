<script setup lang="ts">
import { ref, reactive, computed, onMounted, onUnmounted } from 'vue'
import { state, actions } from '../store'
import { useCharacterPanel } from '../composables/useCharacterPanel'
import { recordRecentEmoji } from '../lib/emoji'
import EmojiPicker from './EmojiPicker.vue'
import { safeAvatarUrl } from '../lib/avatar'

const brokenAvatars = reactive<Record<string, boolean>>({})

const nowTick = ref(Date.now())
let tickTimer: number | undefined
onMounted(() => { tickTimer = window.setInterval(() => { nowTick.value = Date.now() }, 1000) })
onUnmounted(() => { if (tickTimer) clearInterval(tickTimer) })

const roster = computed(() => state.roster[state.currentRoomId] ?? [])
const humans = computed(() => roster.value.filter((p) => p.kind === 'human'))
const currentRoom = computed(() => actions.currentRoom())
const isPrivateRoom = computed(() => !state.currentDMId && currentRoom.value?.visibility === 'private')
const onlineHumanIds = computed(() => new Set(humans.value.map((p) => p.id)))
const offlinePrivateHumans = computed(() => {
  if (!isPrivateRoom.value || !state.currentRoomId) return []
  const list = state.roomMembers[state.currentRoomId]?.members ?? []
  return list.filter((m) => !onlineHumanIds.value.has(m.userId))
})
const onlinePersonaIds = computed(() => new Set(roster.value.filter((p) => p.kind === 'persona').map((p) => p.id)))
const workingPersonaIds = computed(() => {
  const m = state.typingPersonas[state.currentRoomId]
  if (!m) return new Set<string>()
  return new Set(Object.entries(m).filter(([, exp]) => exp > nowTick.value).map(([id]) => id))
})

const currentRoom = computed(() => state.rooms.find((r) => r.id === state.currentRoomId))
const agentBadges = (personaId: string): string[] => {
  const p = state.personas.find((x) => x.id === personaId)
  if (!p) return []
  const grant = p.roomGrants?.[state.currentRoomId]
  const rawMode = grant?.writeMode ?? 'write'
  const effMode = currentRoom.value?.peopleOnly && rawMode === 'write' ? 'react' : rawMode
  const effPolicy = grant?.effectiveRespondPolicy ?? p.respondPolicy ?? 'mentioned'
  const badges: string[] = []
  if (effMode === 'read') badges.push('reads only')
  else if (effMode === 'react') badges.push('reacts only')
  if (effPolicy === 'passive') badges.push('passive')
  return badges
}

// All agents in this channel: connected ones plus granted-but-offline ones.
// Honest status words: working (with elapsed minutes when known), free, not here,
// or blank when unknown/expired (never guessed).
const agents = computed(() => {
  type AgentStatus = 'working' | 'free' | '' | 'not here'
  const byId = new Map<string, { id: string; name: string; status: AgentStatus; label: string; note: string }>()
  for (const p of roster.value) {
    if (p.kind !== 'persona') continue
    const workingExpired = p.status === 'working' && p.statusExpiresAt != null && p.statusExpiresAt <= nowTick.value
    const explicitWorking = p.status === 'working' && !workingExpired
    const typingWorking = workingPersonaIds.value.has(p.id)
    let status: AgentStatus = ''
    if (explicitWorking || typingWorking) status = 'working'
    else if (p.status === 'free') status = 'free'
    let label: string = status
    if (explicitWorking && p.statusSince) {
      const sinceMs = Date.parse(p.statusSince)
      if (!Number.isNaN(sinceMs)) {
        const mins = Math.floor((nowTick.value - sinceMs) / 60_000)
        if (mins >= 1) label = `working, ${mins} min`
      }
    }
    const note = (explicitWorking || status === 'free') ? (p.statusNote?.trim() ?? '') : ''
    byId.set(p.id, {
      id: p.id,
      name: p.name,
      status,
      label,
      note,
    })
  }
  for (const p of state.personas) {
    if (!p.roomIds?.includes(state.currentRoomId)) continue
    if (!byId.has(p.id)) {
      byId.set(p.id, { id: p.id, name: p.displayName, status: 'not here', label: 'not here', note: '' })
    }
  }
  return [...byId.values()].sort((a, b) => {
    const rank = (s: AgentStatus) => (s === 'working' ? 0 : s === 'free' ? 1 : s === '' ? 2 : 3)
    return rank(a.status) - rank(b.status) || a.name.localeCompare(b.name)
  })
})
const onlineAgentsCount = computed(() => agents.value.filter((a) => onlinePersonaIds.value.has(a.id)).length)
// The cast (DH-2): named characters nested under the persona that voices them.
const castOf = (personaId: string) =>
  (state.cast[state.currentRoomId] ?? []).filter((sp) => sp.personaId === personaId)

// One-click DM from the roster. Personas must have DMs enabled by their owner.
const dmEnabled = (personaId: string) =>
  state.personas.find((p) => p.id === personaId)?.dmEnabled ?? false
const isMe = (id: string) => state.me?.id === id

// Mood (REM-3): pick an emoji status shown next to your name everywhere.
const MOODS = ['😀', '🤔', '😎', '🔥', '😴', '🎲']
const customMood = computed(() => {
  const m = state.me?.mood ?? ''
  return m && !MOODS.includes(m) ? m : ''
})
function pickMood(m: string) {
  if (state.me?.mood === m) {
    actions.setMood('')
  } else {
    recordRecentEmoji(m)
    actions.setMood(m)
  }
}
function setMoodDirect(m: string) { actions.setMood(m) }
function clearMood() { actions.setMood('') }

// DH-4: HP chips — match roster/cast names against the room campaign's sheets.
// A cast member matches by character NAME; a human by the sheet's PLAYER.
const dndChars = computed(() => state.dndCharacters[state.currentRoomId] ?? [])
const hpByName = (name: string) =>
  dndChars.value.find((c) => c.name.toLowerCase() === name.toLowerCase())
const hpByPlayer = (player: string) =>
  dndChars.value.find((c) => c.player.toLowerCase() === player.toLowerCase())
const { open: openCharPanel } = useCharacterPanel()
function openSheet(name: string) { openCharPanel(state.currentRoomId, name) }
</script>

<template>
  <aside class="cm-rosterpanel" :class="{ open: state.ui.rosterOpen }">
    <div class="cm-rosterhead" :class="{ offline: !state.connected }">In Channel</div>

    <div class="cm-roster-scroll">
      <template v-if="agents.length">
        <div class="cm-rgroup">Agents — {{ onlineAgentsCount }}/{{ agents.length }}</div>
        <template v-for="p in agents" :key="p.id">
          <div class="cm-rrow" :class="{ offline: p.status === 'not here', 'has-note': !!(p.note && p.status !== 'not here') }">
            <span class="ico" :class="p.status === 'not here' ? 'off' : ''">◆</span>
            <span class="cm-rname">{{ p.name }}</span>
            <span v-for="b in agentBadges(p.id)" :key="b" class="cm-agent-grant-tag">{{ b }}</span>
            <span v-if="p.status" class="cm-agent-state" :class="p.status === 'working' ? 'working' : p.status === 'free' ? 'free' : 'offline'">{{ p.label }}</span>
            <button v-if="dmEnabled(p.id)" type="button" class="cm-rdm" title="Message" aria-label="Message agent" @click="actions.openDMWithPersona(p.id)">✉</button>
            <div v-if="p.note && p.status !== 'not here'" class="cm-agent-note">{{ p.note }}</div>
          </div>
          <div v-for="sp in castOf(p.id)" :key="sp.id" class="cm-rrow cm-rcast" :title="'voiced by ' + p.name">
            <span class="ico">▹</span><span class="cm-rname">{{ sp.displayName }}</span>
            <button v-if="hpByName(sp.displayName)" type="button" class="cm-hpchip" title="Open sheet"
                    @click="openSheet(sp.displayName)">❤ {{ hpByName(sp.displayName)!.hp_current }}/{{ hpByName(sp.displayName)!.hp_max }}</button>
          </div>
        </template>
      </template>

      <div class="cm-rgroup">Online — {{ humans.length }}</div>
      <div v-for="p in humans" :key="p.id" class="cm-rrow">
        <span class="on" />
        <img
          v-if="safeAvatarUrl(p.avatar) && !brokenAvatars[safeAvatarUrl(p.avatar)]"
          :src="safeAvatarUrl(p.avatar)"
          alt=""
          class="cm-roster-ava"
          @error="brokenAvatars[safeAvatarUrl(p.avatar)] = true"
        />
        <span class="cm-rname">{{ p.name }}</span>
        <span v-if="p.mood" class="cm-rmood">{{ p.mood }}</span>
        <button v-if="hpByPlayer(p.name)" type="button" class="cm-hpchip" :title="hpByPlayer(p.name)!.name + ' — open sheet'"
                @click="openSheet(hpByPlayer(p.name)!.name)">❤ {{ hpByPlayer(p.name)!.hp_current }}/{{ hpByPlayer(p.name)!.hp_max }}</button>
        <button v-if="!isMe(p.id)" type="button" class="cm-rdm" title="Message" aria-label="Message member" @click="actions.openDMWithUser(p.id)">✉</button>
      </div>
      <p v-if="!humans.length" class="cm-rempty">just you, so far</p>

      <template v-if="isPrivateRoom && offlinePrivateHumans.length">
        <div class="cm-rgroup">Also in room · {{ offlinePrivateHumans.length }}</div>
        <div v-for="m in offlinePrivateHumans" :key="m.userId" class="cm-rrow offline">
          <span class="ico off">○</span><span class="cm-rname">{{ m.displayName }}</span>
          <span class="pmeta">{{ m.role }}</span>
        </div>
      </template>
    </div>

    <div class="cm-roster-foot">
      <div class="cm-rgroup" style="margin-top:0">Your mood</div>
      <div class="cm-moodpick">
        <button v-for="m in MOODS" :key="m" type="button" class="cm-mood-opt" :class="{ on: state.me?.mood === m }"
                :aria-label="'Set mood ' + m" @click="pickMood(m)">{{ m }}</button>
        <button v-if="customMood" type="button" class="cm-mood-opt on"
                :aria-label="'Clear mood ' + customMood" :title="'Current mood: ' + customMood + ' (click to clear)'"
                @click="clearMood">{{ customMood }}</button>
        <EmojiPicker
          placement="overlay"
          button-label="More mood emojis"
          button-title="Choose any emoji mood"
          button-text="+"
          button-class="cm-mood-opt"
          dialog-label="Choose your mood"
          :active-emoji="state.me?.mood || ''"
          show-clear
          clear-label="Clear mood"
          @select="setMoodDirect"
          @clear="clearMood"
        />
      </div>
    </div>
  </aside>
</template>

<style scoped>
.cm-rname {
  flex: 1 1 90px;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cm-rrow.offline { opacity: 0.72; }
.cm-rrow .ico.off { opacity: 0.45; }
.cm-agent-state {
  flex: none;
  font-size: 11px;
  font-weight: 600;
  padding: 2px 7px;
  border-radius: 999px;
  white-space: nowrap;
}
.cm-agent-state.free {
  color: var(--ship-teal-light);
  background: rgba(56, 178, 172, 0.16);
  border: 1px solid rgba(56, 178, 172, 0.4);
}
.cm-agent-state.working {
  color: var(--ship-gold-light);
  background: rgba(212, 168, 83, 0.2);
  border: 1px solid rgba(212, 168, 83, 0.55);
}
.cm-agent-state.offline {
  color: var(--ship-text-muted);
  background: rgba(148, 163, 184, 0.12);
  border: 1px solid rgba(148, 163, 184, 0.3);
}
.cm-rrow.has-note {
  flex-wrap: wrap;
}
.cm-agent-note {
  flex: 1 0 100%;
  margin: 2px 0 2px 20px;
  font-size: 11px;
  line-height: 1.35;
  color: var(--ship-text-muted);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.cm-hpchip {
  margin-left: auto;
  min-height: 36px;
  background: rgba(185, 28, 28, 0.34);
  border: 1px solid rgba(248, 113, 113, 0.72);
  border-radius: 999px;
  color: #fecaca;
  font-size: 13px;
  font-weight: 700;
  padding: 2px 10px;
  cursor: pointer;
  white-space: nowrap;
}
.cm-hpchip:hover {
  background: rgba(185, 28, 28, 0.56);
  border-color: #fca5a5;
}
</style>
