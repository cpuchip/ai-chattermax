<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import type { OpenItem, TaskView } from '../api'
import { api } from '../api'
import { bridgeDoorState } from '../lib/bridge'
import { actions, state } from '../store'
import QuestionCard from './QuestionCard.vue'
import TaskCard from './TaskCard.vue'

const expandedTaskId = ref('')
const focusedCardId = ref('')
const focusTriedAll = ref(false)
const foldedCardIds = reactive<Record<string, boolean>>({})
const loadedTasks = reactive<Record<string, TaskView>>({})
const taskErrors = reactive<Record<string, string>>({})
const taskLoading = reactive<Record<string, boolean>>({})

const board = computed(() => state.openBoard)
const scope = computed(() => state.openScope)
const showServerTag = computed(() => scope.value === 'all' && state.servers.length > 1)

const sections = computed(() => [
  {
    key: 'waits_for_you',
    title: 'Waits for you',
    count: board.value?.waitingCount ?? 0,
    empty: 'Nothing is waiting for you right now.',
    items: board.value?.waitsForYou ?? [],
  },
  {
    key: 'stuck',
    title: 'Stuck',
    count: board.value?.stuck.length ?? 0,
    empty: '',
    items: board.value?.stuck ?? [],
  },
  {
    key: 'working',
    title: 'Being worked on',
    count: board.value?.working.length ?? 0,
    empty: '',
    items: board.value?.working ?? [],
  },
  {
    key: 'finished_week',
    title: 'Finished this week',
    count: board.value?.finishedWeek.length ?? 0,
    empty: '',
    items: board.value?.finishedWeek ?? [],
  },
])

const AGE_TICK_MS = 15_000
const nowMs = ref(Date.now())
let ageTimer: ReturnType<typeof setInterval> | null = null

function tickAgeClock() {
  if (typeof document !== 'undefined' && document.hidden) return
  nowMs.value = Date.now()
}

function ageOf(iso: string): string {
  const ms = Math.max(0, nowMs.value - Date.parse(iso))
  const mins = Math.floor(ms / 60000)
  if (mins < 1) return 'now'
  if (mins < 60) return `${mins}m`
  const hrs = Math.floor(mins / 60)
  if (hrs < 48) return `${hrs}h`
  return `${Math.floor(hrs / 24)}d`
}

function waitersLabel(n: number): string {
  return n === 1 ? '1 other waits for this' : `${n} others wait for this`
}

function isQuietRow(group: OpenItem['group']): boolean {
  return group === 'working' || group === 'finished_week'
}

async function onRowActivate(item: OpenItem) {
  if (item.kind === 'task') {
    await toggleTask(item)
  } else {
    void actions.openOpenItem(item)
  }
}

async function toggleTask(item: OpenItem) {
  if (item.kind !== 'task') return
  if (expandedTaskId.value === item.id) {
    expandedTaskId.value = ''
    return
  }
  expandedTaskId.value = item.id
  await reloadTask(item.id)
}

async function reloadTask(taskId: string) {
  taskLoading[taskId] = true
  taskErrors[taskId] = ''
  try {
    loadedTasks[taskId] = await api.getTask(taskId)
  } catch (e) {
    taskErrors[taskId] = (e as Error).message || 'Could not load task.'
  } finally {
    taskLoading[taskId] = false
  }
}

function onCardUpdated() {
  void actions.loadMeOpen()
}

function displayTask(item: OpenItem): TaskView | undefined {
  return state.tasks[item.roomId]?.find((t) => t.id === item.id) ?? loadedTasks[item.id]
}

function onTaskJumpSource(item: OpenItem, messageId: string) {
  void actions.openOpenItem({ ...item, sourceMessageId: messageId })
}

function onKey(e: KeyboardEvent) {
  if (e.key !== 'Escape' || e.defaultPrevented) return
  const target = e.target as HTMLElement | null
  if (target) {
    const tag = target.tagName
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable) return
  }
  if (expandedTaskId.value) {
    expandedTaskId.value = ''
    return
  }
  actions.openChat()
}

function findCardOnBoard(cardId: string): OpenItem | undefined {
  const b = board.value
  if (!b || !cardId) return undefined
  const all = [...b.waitsForYou, ...b.stuck, ...b.working, ...b.finishedWeek]
  return all.find((it) => it.kind === 'card' && it.id === cardId)
}

async function resolveFocusCard() {
  const targetId = state.openFocusCardId
  if (!targetId || state.openLoading || !board.value) return
  const found = findCardOnBoard(targetId)
  if (found) {
    delete foldedCardIds[targetId]
    focusedCardId.value = targetId
    state.openFocusNotice = ''
    state.openFocusCardId = ''
    focusTriedAll.value = false
    await nextTick()
    const escaped = typeof CSS !== 'undefined' && typeof CSS.escape === 'function' ? CSS.escape(targetId) : targetId
    const el = document.querySelector<HTMLElement>(`.cm-wait-row[data-card-id="${escaped}"]`)
    if (el) {
      if (typeof el.scrollIntoView === 'function') el.scrollIntoView({ block: 'center' })
      el.focus({ preventScroll: true })
    }
    return
  }
  if (state.openScope === 'server' && !focusTriedAll.value) {
    focusTriedAll.value = true
    state.openScope = 'all'
    await actions.loadMeOpen('all')
    return
  }
  focusedCardId.value = ''
  state.openFocusCardId = ''
  focusTriedAll.value = false
  state.openFocusNotice = 'That question is no longer waiting for you.'
}

watch(
  () => state.openFocusCardId,
  (id) => {
    if (id) {
      focusTriedAll.value = false
      void resolveFocusCard()
    }
  },
)
watch(
  [() => state.openBoard, () => state.openLoading],
  () => {
    if (state.openFocusCardId && !state.openLoading) {
      void resolveFocusCard()
    }
  },
)

onMounted(() => {
  window.addEventListener('keydown', onKey)
  nowMs.value = Date.now()
  ageTimer = setInterval(tickAgeClock, AGE_TICK_MS)
  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', tickAgeClock)
  }
  if (state.openFocusCardId) {
    void resolveFocusCard()
  }
  void actions.loadMeOpen()
})
onUnmounted(() => {
  window.removeEventListener('keydown', onKey)
  if (ageTimer !== null) {
    clearInterval(ageTimer)
    ageTimer = null
  }
  if (typeof document !== 'undefined') {
    document.removeEventListener('visibilitychange', tickAgeClock)
  }
})

const hasAny = computed(() =>
  sections.value.some((s) => s.items.length > 0),
)
const otherServersWaitingCount = computed(() => {
  if (scope.value !== 'server') return 0
  return Math.max(0, state.openAllWaitingCount - (board.value?.waitingCount ?? 0))
})
const otherServersEmptyText = computed(() => {
  const n = otherServersWaitingCount.value
  if (n === 1) return 'Nothing on this server. 1 waits for you on another server.'
  return `Nothing on this server. ${n} wait for you on other servers.`
})
const bridgeBoardWaitingCount = computed(() =>
  state.bridgeEnabled && bridgeDoorState.serverId === state.currentServerId
    ? bridgeDoorState.boardWaitingCount
    : 0,
)
</script>

<template>
  <section class="cm-main cm-waits-view">
    <header class="cm-roomhead cm-waits-head">
      <span class="h cm-waits-inner-title">Waits for me</span>
      <div class="cm-waits-seg" role="group" aria-label="Scope">
        <button
          type="button"
          class="cm-waits-seg-btn"
          :class="{ active: scope === 'server' }"
          :aria-pressed="scope === 'server'"
          @click="actions.setOpenScope('server')"
        >This server</button>
        <button
          type="button"
          class="cm-waits-seg-btn"
          :class="{ active: scope === 'all' }"
          :aria-pressed="scope === 'all'"
          @click="actions.setOpenScope('all')"
        >All</button>
      </div>
      <button type="button" class="cm-waits-back" @click="actions.openChat()">← Back</button>
    </header>

    <div class="cm-msgs cm-waits-body">
      <p v-if="state.openFocusNotice" class="cm-waits-notice" role="status">{{ state.openFocusNotice }}</p>
      <p v-if="state.openLoading && !board" class="cm-empty">Reading your open items…</p>
      <div v-else-if="!hasAny" class="cm-empty cm-waits-other-empty">
        <template v-if="otherServersWaitingCount > 0">
          <span>{{ otherServersEmptyText }}</span>
          <button type="button" class="cm-btn sm cm-waits-show-all" @click="actions.setOpenScope('all')">Show all</button>
        </template>
        <template v-else-if="bridgeBoardWaitingCount > 0">
          <span>Nothing in chat is waiting for you right now.</span>
          <button type="button" class="cm-btn sm cm-waits-show-all cm-waits-bridge-link" @click="actions.openBridge()">
            {{ bridgeBoardWaitingCount }} on the Bridge board
          </button>
        </template>
        <template v-else>Nothing is waiting for you right now.</template>
      </div>

      <template v-else>
        <section
          v-for="sec in sections"
          :key="sec.key"
          v-show="sec.items.length > 0 || sec.key === 'waits_for_you'"
          class="cm-waits-group"
          :class="{ 'is-primary': sec.key === 'waits_for_you' }"
        >
          <h2 class="cm-waits-h">
            <span>{{ sec.title }}</span>
            <span v-if="sec.count > 0" class="cm-waits-cnt">{{ sec.count }}</span>
          </h2>
          <div v-if="!sec.items.length && sec.empty" class="cm-waits-empty cm-waits-other-empty">
            <template v-if="sec.key === 'waits_for_you' && otherServersWaitingCount > 0">
              <span>{{ otherServersEmptyText }}</span>
              <button type="button" class="cm-btn sm cm-waits-show-all" @click="actions.setOpenScope('all')">Show all</button>
            </template>
            <template v-else-if="sec.key === 'waits_for_you' && bridgeBoardWaitingCount > 0">
              <span>Nothing in chat is waiting for you right now.</span>
              <button type="button" class="cm-btn sm cm-waits-show-all cm-waits-bridge-link" @click="actions.openBridge()">
                {{ bridgeBoardWaitingCount }} on the Bridge board
              </button>
            </template>
            <template v-else>{{ sec.empty }}</template>
          </div>

          <article
            v-for="item in sec.items"
            :key="`${item.kind}-${item.id}`"
            :data-card-id="item.kind === 'card' ? item.id : undefined"
            class="cm-wait-row"
            :class="[
              `kind-${item.kind}`,
              `grp-${item.group}`,
              {
                'pending-undo': item.pendingUndo,
                'is-quiet': isQuietRow(item.group),
                'is-focused': item.kind === 'card' && focusedCardId === item.id,
                'is-expanded': item.kind === 'task' && expandedTaskId === item.id,
              },
            ]"
            :tabindex="item.kind === 'card' ? -1 : (isQuietRow(item.group) && !(item.kind === 'task' && expandedTaskId === item.id) ? 0 : undefined)"
            :role="isQuietRow(item.group) && !(item.kind === 'task' && expandedTaskId === item.id) ? 'button' : undefined"
            @click="isQuietRow(item.group) && !(item.kind === 'task' && expandedTaskId === item.id) ? onRowActivate(item) : undefined"
            @keydown.enter.prevent="isQuietRow(item.group) && !(item.kind === 'task' && expandedTaskId === item.id) ? onRowActivate(item) : undefined"
          >
            <!-- Expanded inline task: drop duplicate outer title & status line -->
            <template v-if="item.kind === 'task' && expandedTaskId === item.id">
              <div class="cm-wait-exp-bar">
                <button
                  type="button"
                  class="cm-wait-room-link"
                  :aria-label="`Open in #${item.roomName}`"
                  @click.stop="actions.openOpenItem(item)"
                >{{ item.roomVisibility === 'private' ? '🔒' : '#' }} {{ item.roomName }}</button>
                <span v-if="showServerTag" class="cm-wait-tag">{{ item.serverName }}</span>
                <span v-if="item.roomStopped" class="cm-wait-tag stopped">Stopped</span>
                <button type="button" class="cm-wait-quiet-btn" style="margin-left:auto" @click.stop="expandedTaskId = ''">Close</button>
              </div>
              <div class="cm-wait-inline-task">
                <p v-if="taskLoading[item.id] && !displayTask(item)" class="cm-muted">Loading task…</p>
                <p v-else-if="taskErrors[item.id]" class="cm-err">{{ taskErrors[item.id] }}</p>
                <TaskCard
                  v-else-if="displayTask(item)"
                  :task="displayTask(item)!"
                  :me="state.me"
                  @jump-source="(mid) => onTaskJumpSource(item, mid)"
                />
              </div>
            </template>

            <!-- Normal compact row -->
            <template v-else>
              <div class="cm-wait-top">
                <div class="cm-wait-title-wrap">
                  <button
                    v-if="item.kind === 'task' && !isQuietRow(item.group)"
                    type="button"
                    class="cm-wait-title-btn"
                    :aria-expanded="false"
                    @click.stop="toggleTask(item)"
                  >{{ item.title }}</button>
                  <span v-else class="cm-wait-title">{{ item.title }}</span>
                  <span v-if="item.waiterCount > 0" class="cm-wait-blockers">{{ waitersLabel(item.waiterCount) }}</span>
                  <span v-if="item.roomStopped" class="cm-wait-tag stopped">Stopped</span>
                </div>
                <div class="cm-wait-meta">
                  <span v-if="showServerTag" class="cm-wait-tag">{{ item.serverName }}</span>
                  <button
                    type="button"
                    class="cm-wait-room-link"
                    :aria-label="`Open in #${item.roomName}`"
                    title="Open in room"
                    @click.stop="actions.openOpenItem(item)"
                  >{{ item.roomVisibility === 'private' ? '🔒' : '#' }} {{ item.roomName }}</button>
                  <span class="cm-wait-age">{{ ageOf(item.group === 'finished_week' ? item.updatedAt : item.createdAt) }}</span>
                </div>
              </div>

              <div v-if="!(item.kind === 'card' && item.group === 'waits_for_you' && !item.pendingUndo)" class="cm-wait-sub">
                <span class="cm-wait-needed">{{ item.needed }}</span>
                <button
                  v-if="item.kind === 'task' && !isQuietRow(item.group)"
                  type="button"
                  class="cm-wait-quiet-btn"
                  @click.stop="toggleTask(item)"
                >Open task</button>
              </div>

              <QuestionCard
                v-if="item.kind === 'card' && item.card && (item.group === 'waits_for_you' || item.group === 'finished_week') && !foldedCardIds[item.id]"
                :card="item.card"
                :me="state.me"
                compact
                @click.stop
                @updated="onCardUpdated"
                @later="foldedCardIds[item.id] = true"
              />
              <div v-else-if="item.kind === 'card' && foldedCardIds[item.id]" class="cm-wait-sub">
                <span class="cm-wait-needed">Set aside for now</span>
                <button
                  type="button"
                  class="cm-wait-quiet-btn"
                  @click.stop="delete foldedCardIds[item.id]"
                >Show</button>
              </div>
            </template>
          </article>
        </section>
      </template>
    </div>
  </section>
</template>
