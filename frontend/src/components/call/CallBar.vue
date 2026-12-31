<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  callState,
  cancelShareConfirm,
  confirmStartShare,
  dismissCallNotice,
  dismissQuietPrompt,
  hangUp,
  joinCall,
  keepCallGoing,
  refreshCallDevices,
  requestShareConfirm,
  selectCamDevice,
  selectMicDevice,
  selectSpeakerDevice,
  stopShare,
  toggleCam,
  toggleMic,
  unlockCallAudio,
} from '../../lib/callSession'

const props = withDefaults(defineProps<{
  stageOpen?: boolean
  screenExpanded?: boolean
}>(), {
  stageOpen: true,
  screenExpanded: false,
})

const emit = defineEmits<{
  (e: 'toggle-stage'): void
  (e: 'exit-expand'): void
}>()

const devicesOpen = ref(false)
const moreOpen = ref(false)

const active = computed(() => callState.status === 'connecting' || callState.status === 'connected')
watch(active, (isActive) => {
  if (!isActive) {
    moreOpen.value = false
    devicesOpen.value = false
  }
})
const somebodyElseShowing = computed(
  () => Boolean(callState.presenterUserId && !callState.sharing && callState.presenterName),
)

function toggleDevices() {
  devicesOpen.value = !devicesOpen.value
  if (devicesOpen.value) {
    void refreshCallDevices()
  }
}

function toggleMore() {
  moreOpen.value = !moreOpen.value
  if (moreOpen.value) {
    void refreshCallDevices()
  }
}

function onMicChange(ev: Event) {
  const v = (ev.target as HTMLSelectElement).value
  void selectMicDevice(v)
}

function onCamChange(ev: Event) {
  const v = (ev.target as HTMLSelectElement).value
  void selectCamDevice(v)
}

function onSpeakerChange(ev: Event) {
  const v = (ev.target as HTMLSelectElement).value
  void selectSpeakerDevice(v)
}

function retryQuietJoin() {
  const rid = callState.quietPromptRoomId
  const rname = callState.quietPromptRoomName
  if (rid) void joinCall(rid, rname, { joinAnyway: false })
}

function joinAnywayQuiet() {
  const rid = callState.quietPromptRoomId
  const rname = callState.quietPromptRoomName
  if (rid) void joinCall(rid, rname, { joinAnyway: true })
}
</script>

<template>
  <!-- Quieting progress / unconfirmed listening-device prompt -->
  <div
    v-if="callState.status === 'quieting' || callState.status === 'quiet_prompt'"
    class="cm-call-modal-backdrop"
    role="dialog"
    aria-modal="true"
    aria-label="Listening device check"
    data-testid="call-quiet-dialog"
  >
    <div class="cm-call-modal">
      <template v-if="callState.status === 'quieting'">
        <h3 class="cm-call-modal-title">Quieting your listening device&hellip;</h3>
        <p class="cm-call-modal-body">Waiting for your listening device at home to confirm it is quiet before joining #{{ callState.roomName }}.</p>
        <div class="cm-call-modal-actions">
          <button type="button" class="cm-btn alt" @click="hangUp">Cancel</button>
        </div>
      </template>
      <template v-else>
        <h3 class="cm-call-modal-title">Listening device check</h3>
        <p class="cm-call-modal-body">{{ callState.quietPromptMessage }}</p>
        <div class="cm-call-modal-actions">
          <button type="button" class="cm-btn" data-testid="call-quiet-retry" @click="retryQuietJoin">Try again</button>
          <button type="button" class="cm-btn alt" data-testid="call-quiet-anyway" @click="joinAnywayQuiet">Join anyway, I&rsquo;m not near it</button>
          <button type="button" class="cm-btn alt" @click="dismissQuietPrompt">Cancel</button>
        </div>
      </template>
    </div>
  </div>

  <!-- Pre-share confirmation warning -->
  <div
    v-if="callState.shareConfirmOpen"
    class="cm-call-modal-backdrop"
    role="dialog"
    aria-modal="true"
    aria-label="Show a window or your screen"
    data-testid="call-share-confirm"
  >
    <div class="cm-call-modal">
      <h3 class="cm-call-modal-title">Show a window or your screen</h3>
      <p class="cm-call-modal-body">Everybody in the call sees what you pick, also messages that pop up there.</p>
      <div class="cm-call-modal-actions">
        <button type="button" class="cm-btn" data-testid="call-share-confirm-ok" @click="confirmStartShare">Choose window or screen</button>
        <button type="button" class="cm-btn alt" @click="cancelShareConfirm">Cancel</button>
      </div>
    </div>
  </div>

  <!-- Idle notice/error toast (e.g. replaced on another device, full call, kicked) -->
  <div
    v-if="callState.status === 'idle' && (callState.notice || callState.error)"
    class="cm-call-toast"
    role="alert"
    data-testid="call-toast"
  >
    <span>{{ callState.error || callState.notice }}</span>
    <button type="button" class="cm-btn xs alt" @click="dismissCallNotice">Dismiss</button>
  </div>

  <!-- Always-on-top active call bar (stays above ShipView and all views) -->
  <section
    v-if="active"
    class="cm-call-bar"
    :class="{ 'is-expanded-bar': props.screenExpanded }"
    aria-label="Active call"
    data-testid="call-bar"
  >
    <div class="cm-call-bar-row">
      <div class="cm-call-bar-meta">
        <span class="cm-call-bar-room">#{{ callState.roomName }}</span>
        <span v-if="callState.status === 'connecting'" class="cm-call-pill">Connecting&hellip;</span>
        <span v-else-if="callState.reconnecting" class="cm-call-pill warn">Connecting again&hellip;</span>
        <span v-else class="cm-call-pill ok">{{ callState.tiles.length }} in call</span>
        <span class="cm-call-privacy">Nothing is recorded or written down.</span>
      </div>

      <div class="cm-call-bar-controls">
        <button
          v-if="callState.audioBlocked"
          type="button"
          class="cm-btn xs cm-call-tap-hear"
          data-testid="call-tap-hear"
          @click="unlockCallAudio"
        >Tap to hear</button>

        <button
          type="button"
          class="cm-btn xs alt cm-call-ctrl"
          :class="{ on: callState.micOn }"
          :disabled="callState.status !== 'connected'"
          :aria-pressed="callState.micOn"
          data-testid="call-mic-btn"
          @click="toggleMic"
        >
          <span>{{ callState.micPending ? 'Asking…' : (callState.micOn ? 'Mic on' : 'Mic off') }}</span>
          <span v-if="callState.micOn && !callState.micPending" class="cm-call-meter" aria-hidden="true">
            <span class="cm-call-meter-fill" :style="{ width: `${Math.round(callState.micLevel * 100)}%` }" />
          </span>
        </button>

        <button
          type="button"
          class="cm-btn xs alt cm-call-ctrl cm-call-hide-on-land-exp"
          :class="{ on: callState.camOn }"
          :disabled="callState.status !== 'connected'"
          :aria-pressed="callState.camOn"
          data-testid="call-cam-btn"
          @click="toggleCam"
        >{{ callState.camPending ? 'Asking…' : (callState.camOn ? 'Camera on' : 'Camera off') }}</button>

        <button
          v-if="callState.canShareScreen && !callState.sharing"
          type="button"
          class="cm-btn xs alt cm-call-ctrl cm-call-desktop-only"
          :disabled="callState.status !== 'connected' || somebodyElseShowing"
          data-testid="call-share-btn"
          :title="somebodyElseShowing ? `${callState.presenterName} is showing` : 'Show a window or your screen'"
          @click="requestShareConfirm"
        >{{ somebodyElseShowing ? `${callState.presenterName} is showing` : 'Show a window or your screen' }}</button>

        <button
          type="button"
          class="cm-btn xs alt cm-call-ctrl cm-call-desktop-only"
          :aria-expanded="devicesOpen"
          data-testid="call-devices-btn"
          @click="toggleDevices"
        >Devices</button>

        <button
          type="button"
          class="cm-btn xs alt cm-call-ctrl cm-call-desktop-only"
          data-testid="call-stage-toggle"
          @click="emit('toggle-stage')"
        >{{ props.stageOpen ? 'Hide view' : 'Show view' }}</button>

        <button
          type="button"
          class="cm-btn xs alt cm-call-ctrl cm-call-mobile-only cm-call-hide-on-land-exp"
          :aria-expanded="moreOpen"
          data-testid="call-more-btn"
          @click="toggleMore"
        >More</button>

        <button
          v-if="props.screenExpanded"
          type="button"
          class="cm-btn xs alt cm-call-ctrl cm-call-land-exp-only"
          data-testid="call-bar-exit-expand"
          @click="emit('exit-expand')"
        >Back</button>

        <button
          type="button"
          class="cm-btn xs danger cm-call-hangup"
          data-testid="call-hangup-btn"
          @click="hangUp"
        >Hang up</button>
      </div>
    </div>

    <!-- Phone "More" drawer keeping the main bar to one clean line -->
    <div v-if="moreOpen" class="cm-call-more-panel" data-testid="call-more-panel">
      <div class="cm-call-more-meta">
        <span class="cm-call-bar-room">#{{ callState.roomName }}</span>
        <span class="cm-call-pill ok">{{ callState.tiles.length }} in call</span>
        <span class="cm-call-more-privacy">Nothing is recorded or written down.</span>
      </div>
      <div class="cm-call-more-actions">
        <button
          v-if="callState.canShareScreen && !callState.sharing"
          type="button"
          class="cm-btn xs alt"
          :disabled="callState.status !== 'connected' || somebodyElseShowing"
          @click="moreOpen = false; requestShareConfirm()"
        >{{ somebodyElseShowing ? `${callState.presenterName} is showing` : 'Show a window or your screen' }}</button>
        <button
          type="button"
          class="cm-btn xs alt"
          @click="toggleDevices"
        >Devices</button>
        <button
          type="button"
          class="cm-btn xs alt"
          @click="moreOpen = false; emit('toggle-stage')"
        >{{ props.stageOpen ? 'Hide view' : 'Show view' }}</button>
      </div>
    </div>

    <!-- Reconnecting notice on phone where the top meta strip is folded into More -->
    <div v-if="callState.reconnecting" class="cm-call-subbar warn cm-call-mobile-only" data-testid="call-reconnecting-mobile">
      <span>Connecting again&hellip;</span>
    </div>

    <!-- Sharing bar -->
    <div v-if="callState.sharing" class="cm-call-subbar sharing" data-testid="call-sharing-bar">
      <span>You&rsquo;re showing this.</span>
      <button type="button" class="cm-btn xs danger" data-testid="call-stop-share-btn" @click="stopShare">Stop</button>
    </div>

    <!-- 2-hour warning bar -->
    <div v-if="callState.warnEnding" class="cm-call-subbar warn" data-testid="call-ending-bar">
      <span>This call ends in a few minutes.</span>
      <button type="button" class="cm-btn xs" data-testid="call-keep-going-btn" @click="keepCallGoing">Keep going</button>
    </div>

    <!-- Quiet-device status & room-visible warnings -->
    <div
      v-if="callState.quietWarnings.length > 0 || (callState.quietSelfConfigured && callState.quietSelfOk)"
      class="cm-call-subbar quiet"
      data-testid="call-quiet-status"
    >
      <span
        v-for="w in callState.quietWarnings"
        :key="w.userId"
        class="cm-call-quiet-warn"
        role="alert"
      >{{ w.displayName }}&rsquo;s listening device at home may be on</span>
      <span
        v-if="callState.quietSelfConfigured && callState.quietSelfOk && !callState.quietWarnings.some((w) => w.userId === callState.tiles.find((t) => t.isLocal)?.userId)"
        class="cm-call-quiet-ok"
      >Listening device is quiet</span>
    </div>

    <!-- Inline error notice while in call -->
    <div v-if="callState.error" class="cm-call-subbar err" role="alert" data-testid="call-inline-error">
      <span>{{ callState.error }}</span>
      <button type="button" class="cm-btn xs alt" @click="dismissCallNotice">Dismiss</button>
    </div>

    <!-- Device picker popover -->
    <div v-if="devicesOpen" class="cm-call-devices" data-testid="call-devices-panel">
      <label class="cm-call-dev-field">
        <span>Microphone</span>
        <select :value="callState.selectedMicId" @change="onMicChange">
          <option value="">Default microphone</option>
          <option v-for="m in callState.mics" :key="m.deviceId" :value="m.deviceId">{{ m.label }}</option>
        </select>
      </label>
      <label class="cm-call-dev-field">
        <span>Camera</span>
        <select :value="callState.selectedCamId" @change="onCamChange">
          <option value="">Default camera</option>
          <option v-for="c in callState.cams" :key="c.deviceId" :value="c.deviceId">{{ c.label }}</option>
        </select>
      </label>
      <label v-if="callState.canSelectSpeaker" class="cm-call-dev-field">
        <span>Loudspeaker</span>
        <select :value="callState.selectedSpeakerId" @change="onSpeakerChange">
          <option value="">Default loudspeaker</option>
          <option v-for="s in callState.speakers" :key="s.deviceId" :value="s.deviceId">{{ s.label }}</option>
        </select>
      </label>
      <div class="cm-call-dev-meter">
        <span>Level</span>
        <div class="cm-call-meter wide">
          <div class="cm-call-meter-fill" :style="{ width: `${Math.round(callState.micLevel * 100)}%` }" />
        </div>
      </div>
    </div>
  </section>
</template>
