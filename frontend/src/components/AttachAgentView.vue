<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api, type AttachLookupResponse, type AttachRoomGrantInput, type AttachStatusResponse } from '../api'
import { actions, state } from '../store'
import RoomGrantOptions, { type RoomGrantChoice } from './RoomGrantOptions.vue'
import {
  buildAttachOneLiner,
  captureAttachHashFromLocation,
  clearPendingAttachCode,
  connectorSourceUrl,
  detectAttachPlatform,
  normalizeAttachCode,
  peekPendingAttachCode,
  savePendingAttachCode,
  type AttachHearMode,
  type AttachPlatform,
} from '../lib/attach'

const props = withDefaults(defineProps<{
  initialCode?: string
  pollIntervalMs?: number
  slowHintMs?: number
}>(), {
  initialCode: '',
  pollIntervalMs: 2000,
  slowHintMs: 120_000,
})

const WRONG_NUMBER_TEXT =
  "That's not the number on your computer. To be safe we stopped this request, and nothing was created. Was it you? Run the line on your computer again and tap the new number."
const NONE_OF_THESE_TEXT =
  "Stopped. Nothing was created. If you didn't start this yourself, you don't need to do anything."
const EXPIRED_CODE_TEXT =
  "This code doesn't work any more. A code lasts 10 minutes. Run the line on your computer again and you get a new one."

const codeInput = ref('')
const selectedOs = ref<AttachPlatform>(detectAttachPlatform())
const selectedHear = ref<AttachHearMode>('channel')
const isPhone = ref(typeof window !== 'undefined' ? window.innerWidth < 760 : false)
const copiedCmd = ref(false)
const busy = ref(false)
const error = ref('')

const lookup = ref<AttachLookupResponse | null>(null)
const selectedServerId = ref('')
const personaName = ref('')
const selectedRoomIds = ref<string[]>([])
const roomGrantChoices = ref<Record<string, RoomGrantChoice>>({})

const phase = ref<'enter' | 'verify' | 'waiting' | 'connected' | 'rejected' | 'ended'>('enter')
const activeRequestId = ref('')
const activePersonaName = ref('')
const activeFirstChannel = ref('general')
const activeFirstChannelAnswers = ref(true)
const connectedSince = ref('')
const endedMessage = ref('')
const slowHintVisible = ref(false)

let pollTimer: ReturnType<typeof setInterval> | null = null
let slowTimer: ReturnType<typeof setTimeout> | null = null

const pageOrigin = computed(() =>
  typeof location !== 'undefined' && location.origin
    ? location.origin
    : 'https://chat.cpuchip.net',
)

const pageHost = computed(() =>
  typeof location !== 'undefined' && location.host
    ? location.host
    : 'chat.cpuchip.net',
)

const connectCommand = computed(() =>
  buildAttachOneLiner(pageOrigin.value, selectedOs.value, undefined, selectedHear.value),
)
const sourceUrl = computed(() => connectorSourceUrl())

const osInstruction = computed(() => {
  if (selectedOs.value === 'windows') {
    return 'Press the Windows key, type PowerShell, press Enter.'
  }
  if (selectedOs.value === 'mac') {
    return 'Press Cmd and Space, type Terminal, press Enter.'
  }
  return 'Open a terminal.'
})

const availableRooms = computed(() => {
  if (!lookup.value || !selectedServerId.value) return []
  return lookup.value.roomsByServer[selectedServerId.value] || []
})

const selectedServer = computed(() =>
  lookup.value?.servers.find((s) => s.id === selectedServerId.value) || null,
)

function isPersonalServer(sv: { ownerUserId?: string; name: string } | null): boolean {
  if (!sv || !state.me || sv.ownerUserId !== state.me.id) return false
  const n = sv.name.trim().toLowerCase()
  return n.endsWith("'s server") || n.endsWith('\u2019s server')
}

const DEFAULT_ROOM_GRANT: RoomGrantChoice = { writeMode: 'write', respondPolicy: '' }

function getRoomGrantChoice(roomId: string): RoomGrantChoice {
  return roomGrantChoices.value[roomId] ?? DEFAULT_ROOM_GRANT
}

function setRoomGrantChoice(roomId: string, next: RoomGrantChoice) {
  roomGrantChoices.value = {
    ...roomGrantChoices.value,
    [roomId]: { writeMode: next.writeMode, respondPolicy: next.respondPolicy },
  }
}

function describeRoomGrantChoice(choice: RoomGrantChoice, peopleOnly?: boolean): string {
  const parts: string[] = []
  if (choice.writeMode === 'read') parts.push('read only')
  else if (choice.writeMode === 'react') parts.push('read and react')
  else if (peopleOnly) parts.push('people only')
  if (choice.respondPolicy === 'passive') parts.push('passive')
  else if (choice.respondPolicy === 'mentioned') parts.push('only when named')
  else if (choice.respondPolicy === 'all') parts.push('every message')
  else if (choice.respondPolicy === 'judgment') parts.push('its own judgment')
  return parts.join(', ')
}

function buildRoomGrantsPayload(): Record<string, AttachRoomGrantInput> | undefined {
  const grants: Record<string, AttachRoomGrantInput> = {}
  for (const rid of selectedRoomIds.value) {
    const choice = roomGrantChoices.value[rid]
    if (!choice) continue
    const entry: AttachRoomGrantInput = {}
    if (choice.writeMode && choice.writeMode !== 'write') {
      entry.writeMode = choice.writeMode
    }
    if (choice.respondPolicy) {
      entry.respondPolicy = choice.respondPolicy
    }
    if (entry.writeMode || entry.respondPolicy) {
      grants[rid] = entry
    }
  }
  return Object.keys(grants).length > 0 ? grants : undefined
}

const selectedRooms = computed(() =>
  availableRooms.value.filter((r) => selectedRoomIds.value.includes(r.id)),
)

const roomSummaryText = computed(() => {
  if (!selectedRooms.value.length) {
    return 'Pick at least one channel above before tapping a number.'
  }
  const who = personaName.value.trim() || 'This agent'
  let hasCustom = false
  const labels = selectedRooms.value.map((r) => {
    const note = describeRoomGrantChoice(getRoomGrantChoice(r.id), r.peopleOnly)
    if (note) {
      hasCustom = true
      return `#${r.name} (${note})`
    }
    return `#${r.name}`
  })
  if (!hasCustom) {
    return `${who} will read and answer only in: ${labels.join(', ')}`
  }
  return `${who} will only be in: ${labels.join(', ')}`
})

const connectedTimeText = computed(() => {
  if (!connectedSince.value) return 'just now'
  const d = new Date(connectedSince.value)
  if (Number.isNaN(d.getTime())) return connectedSince.value
  return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
})

function stopPolling() {
  if (pollTimer !== null) {
    clearInterval(pollTimer)
    pollTimer = null
  }
  if (slowTimer !== null) {
    clearTimeout(slowTimer)
    slowTimer = null
  }
}

async function copyCommand() {
  try {
    await navigator.clipboard.writeText(connectCommand.value)
    copiedCmd.value = true
    setTimeout(() => { copiedCmd.value = false }, 1800)
  } catch { /* clipboard blocked */ }
}

function initServerAndRooms(res: AttachLookupResponse) {
  const preferred =
    (state.currentServerId && res.servers.some((s) => s.id === state.currentServerId) && state.currentServerId) ||
    res.servers[0]?.id ||
    ''
  selectedServerId.value = preferred
  applyDefaultRooms(preferred, res)
}

function applyDefaultRooms(_serverId: string, _res: AttachLookupResponse | null) {
  // Always start with zero rooms selected so every granted channel is an explicit tap.
  selectedRoomIds.value = []
  roomGrantChoices.value = {}
}

watch(selectedServerId, (nextId) => {
  if (lookup.value && nextId) {
    applyDefaultRooms(nextId, lookup.value)
  }
})

function toggleRoom(roomId: string) {
  if (selectedRoomIds.value.includes(roomId)) {
    selectedRoomIds.value = selectedRoomIds.value.filter((id) => id !== roomId)
    if (roomId in roomGrantChoices.value) {
      const next = { ...roomGrantChoices.value }
      delete next[roomId]
      roomGrantChoices.value = next
    }
  } else {
    selectedRoomIds.value = [...selectedRoomIds.value, roomId]
  }
}

async function lookupCode(raw?: string) {
  const target = normalizeAttachCode(raw ?? codeInput.value)
  if (target.length < 6) {
    error.value = 'Enter the 8-character code shown on your computer.'
    return
  }
  error.value = ''
  busy.value = true
  try {
    const res = await api.attachLookup(target)
    lookup.value = res
    initServerAndRooms(res)
    personaName.value = ''
    phase.value = 'verify'
    savePendingAttachCode(raw ?? codeInput.value)
  } catch (e) {
    const status = (e as { status?: number } | null)?.status
    if (status === 404) {
      clearPendingAttachCode()
      error.value = EXPIRED_CODE_TEXT
    } else {
      error.value = e instanceof Error ? e.message : EXPIRED_CODE_TEXT
    }
  } finally {
    busy.value = false
  }
}

async function pollStatusOnce() {
  if (!activeRequestId.value) return
  try {
    const st: AttachStatusResponse = await api.attachStatus(activeRequestId.value)
    if (st.state === 'connected') {
      stopPolling()
      connectedSince.value = st.connectedSince || new Date().toISOString()
      activePersonaName.value = st.personaName || activePersonaName.value
      phase.value = 'connected'
      void actions.refreshPersonas()
    } else if (st.state === 'cancelled') {
      stopPolling()
      endedMessage.value = 'Cancelled on the computer. No agent or key was created.'
      phase.value = 'ended'
    } else if (st.state === 'expired') {
      stopPolling()
      endedMessage.value = EXPIRED_CODE_TEXT
      phase.value = 'ended'
    } else if (st.state === 'burned') {
      stopPolling()
      endedMessage.value = WRONG_NUMBER_TEXT
      phase.value = 'rejected'
    }
  } catch {
    // transient network hiccup; keep polling
  }
}

function startStatusPolling(requestId: string) {
  stopPolling()
  activeRequestId.value = requestId
  slowHintVisible.value = false
  void pollStatusOnce()
  pollTimer = setInterval(() => { void pollStatusOnce() }, props.pollIntervalMs)
  slowTimer = setTimeout(() => {
    if (phase.value === 'waiting') {
      slowHintVisible.value = true
    }
  }, props.slowHintMs)
}

async function tapChoice(num?: number, noneOfThese = false) {
  if (!lookup.value || busy.value) return
  error.value = ''
  if (!noneOfThese) {
    if (!selectedServerId.value) {
      error.value = 'Pick a server first.'
      return
    }
    if (!personaName.value.trim()) {
      error.value = 'Give your agent a name first.'
      return
    }
    if (!selectedRoomIds.value.length) {
      error.value = 'Pick at least one channel.'
      return
    }
  }
  busy.value = true
  try {
    const roomGrants = noneOfThese ? undefined : buildRoomGrantsPayload()
    const payload: Parameters<typeof api.attachApprove>[0] = {
      requestId: lookup.value.requestId,
      serverId: selectedServerId.value,
      personaName: personaName.value.trim(),
      roomIds: selectedRoomIds.value,
      tappedNumber: num,
      noneOfThese,
    }
    if (roomGrants) {
      payload.roomGrants = roomGrants
    }
    const res = await api.attachApprove(payload)
    clearPendingAttachCode()
    activePersonaName.value = res.personaName
    const answerRoom = availableRooms.value.find((r) => {
      if (!selectedRoomIds.value.includes(r.id)) return false
      const c = getRoomGrantChoice(r.id)
      return !r.peopleOnly && c.writeMode === 'write' && c.respondPolicy !== 'passive'
    })
    const firstRoom = answerRoom || availableRooms.value.find((r) => selectedRoomIds.value.includes(r.id))
    activeFirstChannel.value = firstRoom?.name || firstRoom?.slug || 'general'
    activeFirstChannelAnswers.value = Boolean(answerRoom)
    phase.value = 'waiting'
    startStatusPolling(res.requestId)
  } catch (e) {
    const msg = e instanceof Error ? e.message : String(e)
    const status = (e as { status?: number } | null)?.status
    if (noneOfThese) {
      clearPendingAttachCode()
      endedMessage.value = NONE_OF_THESE_TEXT
      phase.value = 'rejected'
    } else if (status === 400 && /not the number|stopped this request|didn't come from your computer/i.test(msg)) {
      clearPendingAttachCode()
      endedMessage.value = WRONG_NUMBER_TEXT
      phase.value = 'rejected'
    } else if (status === 404) {
      clearPendingAttachCode()
      error.value = EXPIRED_CODE_TEXT
    } else {
      error.value = msg
    }
  } finally {
    busy.value = false
  }
}

function resetFlow() {
  stopPolling()
  clearPendingAttachCode()
  lookup.value = null
  codeInput.value = ''
  personaName.value = ''
  selectedRoomIds.value = []
  roomGrantChoices.value = {}
  error.value = ''
  activeRequestId.value = ''
  activeFirstChannelAnswers.value = true
  connectedSince.value = ''
  slowHintVisible.value = false
  phase.value = 'enter'
}

function goBackToChat() {
  stopPolling()
  clearPendingAttachCode()
  if (typeof location !== 'undefined' && location.pathname.startsWith('/attach')) {
    try { history.replaceState({}, '', '/') } catch { /* ignore */ }
  }
  actions.openChat()
}

function onResize() {
  if (typeof window !== 'undefined') {
    isPhone.value = window.innerWidth < 760
  }
}

function onHashChange() {
  const code = captureAttachHashFromLocation()
  if (code) {
    stopPolling()
    codeInput.value = code
    void lookupCode(code)
  }
}

onMounted(() => {
  if (typeof window !== 'undefined') {
    window.addEventListener('resize', onResize)
    window.addEventListener('hashchange', onHashChange)
  }
  const incoming = props.initialCode || state.attachInitialCode || peekPendingAttachCode()
  state.attachInitialCode = ''
  if (incoming) {
    codeInput.value = incoming
    void lookupCode(incoming)
  }
})

onBeforeUnmount(() => {
  if (typeof window !== 'undefined') {
    window.removeEventListener('resize', onResize)
    window.removeEventListener('hashchange', onHashChange)
  }
  stopPolling()
})
</script>

<template>
  <section class="cm-settings cm-attach-view">
    <div class="cm-settings-head">
      <span>Connect an agent</span>
      <button type="button" class="cm-btn sm alt" @click="goBackToChat">← Back to chat</button>
    </div>

    <div class="cm-settings-body">
      <!-- Step 1: Enter code or copy computer command -->
      <template v-if="phase === 'enter'">
        <div v-if="isPhone" class="cm-card cm-attach-card cm-attach-phone-note" role="note">
          This starts on your computer. Open <strong>{{ pageHost }}/attach</strong> there.
          Already have a code? Type it below.
        </div>

        <div class="cm-card cm-attach-card">
          <details class="cm-attach-cmdfold" :open="!isPhone">
            <summary class="cm-attach-foldsum">1. On your computer</summary>
            <p class="cm-hint">
              You need
              <a href="https://docs.anthropic.com/en/docs/claude-code/overview" target="_blank" rel="noopener noreferrer">Claude Code</a>
              (signed in) and
              <a href="https://nodejs.org/" target="_blank" rel="noopener noreferrer">Node.js 22</a>
              or newer.
            </p>
            <div class="cm-attach-os" role="group" aria-label="Computer operating system">
              <button
                type="button"
                class="cm-btn sm"
                :class="selectedOs === 'windows' ? '' : 'alt'"
                data-os="windows"
                :aria-pressed="selectedOs === 'windows'"
                @click="selectedOs = 'windows'"
              >
                Windows
              </button>
              <button
                type="button"
                class="cm-btn sm"
                :class="selectedOs === 'mac' ? '' : 'alt'"
                data-os="mac"
                :aria-pressed="selectedOs === 'mac'"
                @click="selectedOs = 'mac'"
              >
                Mac
              </button>
              <button
                type="button"
                class="cm-btn sm"
                :class="selectedOs === 'linux' ? '' : 'alt'"
                data-os="linux"
                :aria-pressed="selectedOs === 'linux'"
                @click="selectedOs = 'linux'"
              >
                Linux
              </button>
            </div>
            <p class="cm-hint">Tested on Windows and Linux. macOS is not tried by us yet.</p>

            <div class="cm-attach-os" role="group" aria-label="How Claude hears chat">
              <button
                type="button"
                class="cm-btn sm"
                :class="selectedHear === 'channel' ? '' : 'alt'"
                data-hear="channel"
                :aria-pressed="selectedHear === 'channel'"
                @click="selectedHear = 'channel'"
              >
                Way 1: Channel
              </button>
              <button
                type="button"
                class="cm-btn sm"
                :class="selectedHear === 'inbox' ? '' : 'alt'"
                data-hear="inbox"
                :aria-pressed="selectedHear === 'inbox'"
                @click="selectedHear = 'inbox'"
              >
                Way 2: Message inbox
              </button>
            </div>
            <p v-if="selectedHear === 'inbox'" class="cm-attach-hear-note" role="note">
              Way 2 shows no warning. In return, Claude calls every chat message a message from another Claude session, because it doesn't know our chat. And it's newer: a Claude Code update can break it, then the start check tells you.
            </p>
            <p class="cm-hint cm-attach-os-hint">{{ osInstruction }}</p>
            <p class="cm-hint">Copy this line, paste it into that window and press Enter. It will ask you to type <strong>y</strong> twice before showing your code.</p>
            <div class="cm-attach-cmdrow">
              <code class="cm-attach-cmd">{{ connectCommand }}</code>
              <button type="button" class="cm-btn sm" @click="copyCommand">
                {{ copiedCmd ? 'Copied!' : 'Copy' }}
              </button>
            </div>
          </details>
        </div>

        <div class="cm-card cm-attach-card">
          <div class="cm-sec" style="margin-top:0">2. Code from your computer</div>
          <p class="cm-hint">Or scan the QR code on your screen to jump straight to the next step.</p>
          <form class="cm-formrow" @submit.prevent="lookupCode()">
            <div style="flex:1;min-width:180px">
              <label class="cm-label" for="cm-attach-code">Code from your computer</label>
              <input
                id="cm-attach-code"
                v-model="codeInput"
                class="cm-field cm-attach-input"
                placeholder="XXXX-XXXX"
                autocomplete="off"
                autocapitalize="characters"
                spellcheck="false"
              />
            </div>
            <button type="submit" class="cm-btn sm cm-attach-submit" :disabled="busy">
              {{ busy ? 'Checking…' : 'Continue' }}
            </button>
          </form>
          <p v-if="error" class="cm-err" role="alert">{{ error }}</p>
        </div>
      </template>

      <!-- Step 2: Verify number + pick server, name, channels -->
      <template v-else-if="phase === 'verify' && lookup">
        <div class="cm-card cm-attach-card">
          <div class="cm-attach-warn" role="note">
            Never tap a number somebody sent you. Only tap the number shown on your own computer right now.
          </div>

          <dl class="cm-attach-meta">
            <div>
              <dt>What this computer calls itself</dt>
              <dd>{{ lookup.deviceName }}</dd>
            </div>
            <div>
              <dt>Requested</dt>
              <dd>{{ lookup.ageSeconds < 60 ? `${lookup.ageSeconds}s ago` : `${Math.floor(lookup.ageSeconds / 60)}m ago` }}</dd>
            </div>
            <div v-if="lookup.connectionText">
              <dt>Connection</dt>
              <dd>{{ lookup.connectionText }}</dd>
            </div>
          </dl>

          <div class="cm-attach-field">
            <label v-if="lookup.servers.length > 1" class="cm-label" for="cm-attach-server">Server</label>
            <span v-else class="cm-label">Server</span>
            <div v-if="selectedServer" class="cm-attach-server-head">
              <strong class="cm-attach-server-big">{{ selectedServer.name }}</strong>
              <span v-if="isPersonalServer(selectedServer)" class="cm-attach-server-tag">your own server</span>
            </div>
            <select
              v-if="lookup.servers.length > 1"
              id="cm-attach-server"
              v-model="selectedServerId"
              class="cm-field cm-attach-input"
            >
              <option v-for="s in lookup.servers" :key="s.id" :value="s.id">
                {{ s.name }}{{ isPersonalServer(s) ? ' (your own server)' : '' }}
              </option>
            </select>
          </div>

          <div class="cm-attach-field">
            <label class="cm-label" for="cm-attach-name">Agent name</label>
            <input
              id="cm-attach-name"
              v-model="personaName"
              class="cm-field cm-attach-input"
              maxlength="64"
              placeholder="e.g. Pip"
            />
          </div>

          <div class="cm-attach-field">
            <span class="cm-label">Channels this agent may read and answer in</span>
            <div v-if="!availableRooms.length" class="cm-hint">No channels available in this server.</div>
            <div v-for="r in availableRooms" :key="r.id" class="cm-attach-room-row">
              <label class="cm-check cm-attach-room">
                <input
                  type="checkbox"
                  :checked="selectedRoomIds.includes(r.id)"
                  @change="toggleRoom(r.id)"
                />
                <span>#{{ r.name }}</span>
                <span v-if="r.visibility === 'private'" class="pmeta">private</span>
                <span v-if="r.peopleOnly" class="pmeta">people only</span>
              </label>
              <div v-if="selectedRoomIds.includes(r.id)" class="cm-attach-room-grants">
                <RoomGrantOptions
                  :model-value="getRoomGrantChoice(r.id)"
                  :disabled="busy"
                  @update:model-value="setRoomGrantChoice(r.id, $event)"
                />
              </div>
            </div>
          </div>

          <div class="cm-attach-field">
            <p class="cm-attach-scope-summary" :class="{ ready: selectedRoomIds.length > 0 }" role="status">
              {{ roomSummaryText }}
            </p>
            <span class="cm-label">Tap the number shown on your computer</span>
            <div class="cm-attach-choices">
              <button
                v-for="num in lookup.choices"
                :key="num"
                type="button"
                class="cm-btn cm-attach-numbtn"
                :disabled="busy || selectedRoomIds.length === 0"
                @click="tapChoice(num, false)"
              >
                {{ num }}
              </button>
            </div>
            <button
              type="button"
              class="cm-btn alt cm-attach-nonebtn"
              :disabled="busy"
              @click="tapChoice(undefined, true)"
            >
              None of these
            </button>
          </div>

          <p v-if="error" class="cm-err" role="alert">{{ error }}</p>
        </div>
      </template>

      <!-- Step 3: Waiting for live gateway connection -->
      <template v-else-if="phase === 'waiting'">
        <div class="cm-card cm-attach-card" role="status" aria-live="polite">
          <div class="cm-attach-status waiting">
            <span class="ship-berry lit" aria-hidden="true" />
            <strong>Now back to your computer</strong>
          </div>
          <ol class="cm-attach-steps">
            <li>It asks &ldquo;Is that you?&rdquo;. Type <strong>y</strong> and press Enter.</li>
            <li>
              Claude asks &ldquo;Trust this folder?&rdquo;. It&rsquo;s a new, empty folder made for this agent.
              <strong>&ldquo;No, exit&rdquo; is already selected:</strong> press the down arrow once, then Enter.
            </li>
            <li v-if="selectedHear === 'inbox'">
              No channel warning is shown. Right after Claude opens, the connector checks once that Claude can hear it; if nothing comes back within a minute, the chat tells you.
            </li>
            <li v-else>
              Claude now warns about &ldquo;development channels&rdquo;. Take that seriously: it means a program that isn&rsquo;t on Claude&rsquo;s own list of approved channels. This one is this chat&rsquo;s own connector, its
              <a :href="sourceUrl" target="_blank" rel="noopener noreferrer">code is open</a>
              for anyone to read. If you&rsquo;re fine with that, press Enter. If you&rsquo;re not sure, choose Exit; nothing breaks. To connect without this warning, go back and choose Message inbox before copying the command.
            </li>
          </ol>
          <p class="cm-hint">This page changes by itself when {{ activePersonaName }} is here.</p>
          <p v-if="slowHintVisible" class="cm-attach-slowhint" role="alert">
            Nothing yet. Look at the window on your computer: is a question waiting there?
          </p>
        </div>
      </template>

      <!-- Step 4: Connected (live gateway subscription verified) -->
      <template v-else-if="phase === 'connected'">
        <div class="cm-card cm-attach-card" role="status" aria-live="polite">
          <div class="cm-attach-status connected">
            <span class="ship-berry teal" aria-hidden="true" />
            <strong>Connected: {{ activePersonaName }}, here since {{ connectedTimeText }}</strong>
          </div>
          <p v-if="activeFirstChannelAnswers" class="cm-hint" style="margin-top:10px">
            <strong>{{ activePersonaName }} is here.</strong>
            Write <strong>@{{ activePersonaName }} hello</strong> in #{{ activeFirstChannel }}. It answers when you name it with the @.
          </p>
          <p v-else class="cm-hint" style="margin-top:10px">
            <strong>{{ activePersonaName }} is here</strong> in #{{ activeFirstChannel }}. You can change what it may do in each channel anytime in Settings.
          </p>
          <p class="cm-hint">It stays as long as the window on your computer is open.</p>
          <div class="cm-formrow" style="margin-top:14px">
            <button type="button" class="cm-btn sm" @click="goBackToChat">Open chat</button>
            <button type="button" class="cm-btn sm alt" @click="resetFlow">Connect another</button>
          </div>
        </div>
      </template>

      <!-- Rejected / Ended -->
      <template v-else>
        <div class="cm-card cm-attach-card" role="alert">
          <p class="cm-err" style="margin-top:0">{{ endedMessage }}</p>
          <div class="cm-formrow" style="margin-top:12px">
            <button type="button" class="cm-btn sm alt" @click="resetFlow">Try a new code</button>
            <button type="button" class="cm-btn sm alt" @click="goBackToChat">Back to chat</button>
          </div>
        </div>
      </template>
    </div>
  </section>
</template>
