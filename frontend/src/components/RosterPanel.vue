<script setup lang="ts">
import { computed } from 'vue'
import { state, actions } from '../store'
import { useCharacterPanel } from '../composables/useCharacterPanel'
import { recordRecentEmoji } from '../lib/emoji'
import EmojiPicker from './EmojiPicker.vue'

const roster = computed(() => state.roster[state.currentRoomId] ?? [])
const humans = computed(() => roster.value.filter((p) => p.kind === 'human'))
const personas = computed(() => roster.value.filter((p) => p.kind === 'persona'))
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
      <template v-if="personas.length">
        <div class="cm-rgroup">Agents — {{ personas.length }}</div>
        <template v-for="p in personas" :key="p.id">
          <div class="cm-rrow">
            <span class="ico">◆</span><span class="cm-rname">{{ p.name }}</span>
            <button v-if="dmEnabled(p.id)" type="button" class="cm-rdm" title="Message" aria-label="Message agent" @click="actions.openDMWithPersona(p.id)">✉</button>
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
        <span class="on" /><span class="cm-rname">{{ p.name }}</span>
        <span v-if="p.mood" class="cm-rmood">{{ p.mood }}</span>
        <button v-if="hpByPlayer(p.name)" type="button" class="cm-hpchip" :title="hpByPlayer(p.name)!.name + ' — open sheet'"
                @click="openSheet(hpByPlayer(p.name)!.name)">❤ {{ hpByPlayer(p.name)!.hp_current }}/{{ hpByPlayer(p.name)!.hp_max }}</button>
        <button v-if="!isMe(p.id)" type="button" class="cm-rdm" title="Message" aria-label="Message member" @click="actions.openDMWithUser(p.id)">✉</button>
      </div>
      <p v-if="!humans.length" class="cm-rempty">just you, so far</p>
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
