<script setup lang="ts">
// The Bridge: a room that draws the shared list. Every place in it has a job:
// the boards hold the cards, the chairs show who is being waited for, the
// characters show who owns what, and the big screen says how things stand.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { BRIDGE_FETCH_TIMEOUT_MS, crewOf, includesName, isCalm, loadBridge, sameName, UNREADABLE, waitersOf, type BridgeItem, type BridgeLevel, type BridgeList } from '../lib/bridge'
import { actions, state } from '../store'
import roomImg from '../assets/bridge/room.webp'
import leftWork from '../assets/bridge/left-work.webp'
import leftUp from '../assets/bridge/left-up.webp'
import rightWork from '../assets/bridge/right-work.webp'
import rightUp from '../assets/bridge/right-up.webp'

type Pt = [number, number]
type PlaceId = 'roadblock' | 'needs_answer' | 'none' | 'waiting' | 'screen'
interface Place { id: PlaceId; name: string; job: string; tag: Pt; quad: Pt[]; flat?: Pt }

// Positions in the picture (1600 x 1080), measured when the room was rendered.
const PLACES: Place[] = [
  { id: 'roadblock', name: 'Roadblocks', job: 'Work has stopped here until someone answers.', tag: [191, 340], flat: [520, 502], quad: [[132.2, 433.6], [250.9, 344.7], [250.9, 488], [132.2, 577]] },
  { id: 'needs_answer', name: 'Needs an answer', job: 'Nothing has stopped, but someone has a question.', tag: [356, 217], flat: [520, 502], quad: [[296.5, 310.4], [415.2, 221.5], [415.2, 364.8], [296.5, 453.7]] },
  { id: 'none', name: 'No rush', job: 'Moving along, or free to take.', tag: [520, 94], flat: [520, 502], quad: [[460.9, 187.2], [579.6, 98.3], [579.6, 241.6], [460.9, 330.5]] },
  { id: 'screen', name: 'The big screen', job: 'How things stand right now.', tag: [1180, 130], flat: [1000, 378], quad: [[745.7, 53.4], [1386.6, 307], [1386.6, 549.4], [745.7, 295.7]] },
  { id: 'waiting', name: "The captain's chairs", job: 'Everything that waits for a person.', tag: [812, 432], quad: [[650, 440], [980, 470], [980, 700], [650, 670]] },
]
const BOARDS = PLACES.filter((p) => p.quad && p.flat && p.id !== 'screen') as (Place & { id: BridgeLevel })[]
const SCREEN = PLACES.find((p) => p.id === 'screen')!

// Where a character stands, and how each picture sits on that spot.
const SPOTS: { side: 'left' | 'right'; at: Pt }[] = [
  { side: 'left', at: [603, 387.8] }, { side: 'right', at: [1248.8, 619.8] },
  { side: 'left', at: [491.2, 471.7] }, { side: 'right', at: [1270.6, 733] },
  { side: 'left', at: [379.3, 555.5] }, { side: 'right', at: [1061.6, 760.1] },
  { side: 'left', at: [267.5, 639.4] }, { side: 'right', at: [1083.4, 873.3] },
]
const POSES = {
  left: { work: { src: leftWork, off: [-41, -117] }, up: { src: leftUp, off: [-41, -148] } },
  right: { work: { src: rightWork, off: [-42, -117] }, up: { src: rightUp, off: [-42, -127] } },
}
// The two chairs: the one looking sits first, then whoever else is waited for.
const CHAIRS: { tag: Pt; quad: Pt[] }[] = [
  { tag: [741, 616], quad: [[684, 455], [798, 455], [798, 612], [684, 612]] },
  { tag: [897, 680], quad: [[838, 518], [952, 518], [952, 676], [838, 676]] },
]
const LEVEL_NAME: Record<BridgeLevel, string> = { roadblock: 'Roadblock', needs_answer: 'Needs an answer', none: 'No rush' }

const list = ref<BridgeList | null>(null)
const placeId = ref<PlaceId | ''>('')
const crewName = ref('')
const waiterName = ref('')
const itemId = ref('')

const items = computed(() => list.value?.items ?? [])
const at = (id: PlaceId) => {
  if (id === 'waiting') return items.value.filter((i) => i.waitingOn)
  return id === 'screen' ? [] : items.value.filter((i) => i.level === id)
}
const place = computed(() => PLACES.find((p) => p.id === placeId.value))
const item = computed(() => items.value.find((i) => i.id === itemId.value))
const waiters = computed(() => (list.value ? waitersOf(list.value) : []))
const waiter = computed(() => waiters.value.find((w) => sameName(w.name, waiterName.value)))
const shown = computed(() => {
  if (crewName.value) return items.value.filter((i) => i.owner === crewName.value)
  if (waiterName.value) return items.value.filter((i) => includesName(i.waitingOn, waiterName.value))
  return placeId.value ? at(placeId.value) : []
})
const title = computed(() => {
  if (waiterName.value) return waiter.value?.me ? 'Your chair' : `${waiterName.value}'s chair`
  return crewName.value || place.value?.name || headline.value
})
const hint = computed(() => {
  if (waiter.value) return waiter.value.count ? `${count(waiter.value.count, 'card')} waiting for ${waiter.value.me ? 'you' : waiter.value.name}.` : ''
  if (crewName.value) return crew.value.find((m) => m.name === crewName.value)?.handUp ? 'Hand up: waiting for someone.' : 'These cards are theirs.'
  return place.value ? place.value.job : footnote.value
})
const crew = computed(() => crewOf(items.value))
const seated = computed(() => crew.value.slice(0, SPOTS.length).map((m, i) => {
  const spot = SPOTS[i]
  const pose = POSES[spot.side][m.handUp ? 'up' : 'work']
  return { ...m, src: pose.src, at: spot.at, x: spot.at[0] + pose.off[0], y: spot.at[1] + pose.off[1] }
}).sort((a, b) => a.at[1] - b.at[1]))

const count = (n: number, one: string, many = one + 's') => `${n} ${n === 1 ? one : many}`
const when = (ts: string) => (ts ? new Date(ts).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '')
function age(ts: string) {
  const min = Math.max(0, Math.round((Date.now() - Date.parse(ts)) / 60000))
  if (min < 60) return count(min, 'minute')
  return min < 2880 ? count(Math.round(min / 60), 'hour') : count(Math.round(min / 1440), 'day')
}
const headline = computed(() => {
  const l = list.value
  if (!l) return 'Reading the list'
  if (l.status === 'unknown') return "We can't read the list"
  if (isCalm(l)) return 'All calm'
  const parts = [
    at('roadblock').length && count(at('roadblock').length, 'roadblock'),
    at('needs_answer').length && count(at('needs_answer').length, 'question'),
  ].filter(Boolean)
  if (!parts.length && at('waiting').length) parts.push(count(at('waiting').length, 'card') + ' waiting for someone')
  if (!parts.length) return 'More cards than we can show'
  return (l.hasMore ? 'At least ' : '') + parts.join(', ')
})
const footnote = computed(() => {
  const l = list.value
  if (!l) return ''
  if (l.sample) return 'The cards and the people here are made up, so you can try the room.'
  if (l.status === 'unknown') return "So we can't tell how things stand. What you see may be missing something."
  const more = l.hasMore ? ' There are more cards than you see here.' : ''
  if (l.status === 'stale') return `This is the last list we had. It is ${age(l.asOf)} old.${more}`
  return `As of ${when(l.asOf)}${more && '.' + more}`
})
const site = (link: string) => new URL(link).host
const waitsForMe = (i: BridgeItem) => includesName(i.waitingOn, list.value?.me ?? '')
const canAnswerInChat = (i: BridgeItem) => Boolean(i.ownerSlug && i.ownerRoomId)
function answerInChat(i: BridgeItem) {
  if (!canAnswerInChat(i)) return
  actions.openDraftInChat(`@${i.ownerSlug}, about "${i.title}": `, i.ownerRoomId)
}
const flag = (id: PlaceId) => (id === 'screen' ? '' : at(id).length ? String(at(id).length) : '')

// --- walking around -------------------------------------------------------
const room = ref<HTMLElement | null>(null)
const panel = ref<HTMLElement | null>(null)
const view = ref({ transform: '', scale: 1 })
function camera() {
  const w = room.value?.clientWidth || 800
  const h = room.value?.clientHeight || 540
  let [x0, y0, x1, y1] = [40, 0, 1530, 1060]
  const who = seated.value.find((m) => m.name === crewName.value)
  if (who) [x0, y0, x1, y1] = [who.at[0] - 170, who.at[1] - 210, who.at[0] + 190, who.at[1] + 80]
  else if (place.value) {
    const xs = place.value.quad.map((p) => p[0]), ys = place.value.quad.map((p) => p[1])
    const m = (Math.max(...xs) - Math.min(...xs)) * 0.12
    ;[x0, y0, x1, y1] = [Math.min(...xs) - m, Math.min(...ys) - m, Math.max(...xs) + m, Math.max(...ys) + m]
  }
  if (itemId.value) {
    const sxs = SCREEN.quad.map((p) => p[0]), sys = SCREEN.quad.map((p) => p[1])
    ;[x0, y0, x1, y1] = [Math.min(x0, ...sxs) - 30, Math.min(y0, ...sys) - 30, Math.max(x1, ...sxs) + 30, Math.max(y1, ...sys) + 30]
  }
  const k = Math.min(w / (x1 - x0), h / (y1 - y0), 4)
  view.value = { scale: k, transform: `translate(${w / 2 - (k * (x0 + x1)) / 2}px, ${h / 2 - (k * (y0 + y1)) / 2}px) scale(${k})` }
}
/** Lays a flat box onto its board in the picture. */
function onto(p: Place) {
  const [w, h] = p.flat!, [a, b, , d] = p.quad
  const m = [(b[0] - a[0]) / w, (b[1] - a[1]) / w, (d[0] - a[0]) / h, (d[1] - a[1]) / h, a[0], a[1]]
  return { width: w + 'px', height: h + 'px', transform: `matrix(${m.join()})` }
}
async function go(to: { place?: PlaceId; crew?: string; waiter?: string; item?: string } = {}) {
  placeId.value = to.place ?? ''
  crewName.value = to.crew ?? ''
  waiterName.value = to.waiter ?? ''
  itemId.value = to.item ?? ''
  camera()
  await nextTick()
  panel.value?.scrollTo?.(0, 0)
  panel.value?.querySelector<HTMLElement>('h2')?.focus()
}
const open = (i: BridgeItem) => go({ place: placeId.value || (crewName.value ? undefined : i.level), crew: crewName.value, waiter: waiterName.value, item: i.id })
function back() {
  if (item.value) go({ place: placeId.value || undefined, crew: crewName.value, waiter: waiterName.value })
  else if (waiterName.value) go({ place: 'waiting' })
  else if (placeId.value || crewName.value) go()
}

// --- staying current ------------------------------------------------------
// A room left open must not keep saying what was true an hour ago. So it reads
// again every minute while someone can see it, and at once when they come back.
const EVERY = 60_000
let reads = 0
let activeController: AbortController | null = null
async function read() {
  const mine = ++reads
  const serverId = state.currentServerId
  activeController?.abort()
  const controller = new AbortController()
  activeController = controller
  let timer: ReturnType<typeof setTimeout> | undefined
  const tooSlow = new Promise<BridgeList>((done) => {
    timer = setTimeout(() => {
      controller.abort()
      done(UNREADABLE)
    }, BRIDGE_FETCH_TIMEOUT_MS)
  })
  const next = await Promise.race([loadBridge(controller.signal).catch(() => UNREADABLE), tooSlow])
  clearTimeout(timer)
  if (mine !== reads || state.currentServerId !== serverId) return // a newer read or server switch won
  list.value = next
  if (crewName.value) camera()
}
const readIfSeen = () => { if (document.visibilityState === 'visible') read() }

watch(() => state.currentServerId, () => {
  list.value = null
  placeId.value = ''
  crewName.value = ''
  waiterName.value = ''
  itemId.value = ''
  camera()
  read()
})

let clock: ReturnType<typeof setInterval> | undefined
let sizes: ResizeObserver | undefined
onMounted(() => {
  camera()
  if (typeof ResizeObserver !== 'undefined' && room.value) {
    sizes = new ResizeObserver(camera)
    sizes.observe(room.value)
  }
  read()
  clock = setInterval(readIfSeen, EVERY)
  document.addEventListener('visibilitychange', readIfSeen)
})
onBeforeUnmount(() => {
  reads++
  activeController?.abort()
  activeController = null
  clearInterval(clock)
  document.removeEventListener('visibilitychange', readIfSeen)
  sizes?.disconnect()
})
</script>

<template>
  <section class="cm-main cm-bridge" @keydown.esc="back">
    <header class="cm-roomhead">
      <span class="h">✦ Bridge</span>
      <span v-if="list?.sample" class="topic">Made-up cards and people</span>
    </header>

    <div class="cm-bridge-grid">
      <!-- The picture. Everything in it is in the panel too, which is what keyboards and screen readers use. -->
      <div ref="room" class="cm-bridge-room" :class="[list?.status, { near: placeId || crewName }]" role="img" :aria-label="'The bridge. ' + headline">
        <div class="cm-bridge-stage" :style="{ transform: view.transform, '--k': 1 / view.scale }">
          <img class="cm-bridge-pic" :src="roomImg" width="1600" height="1080" alt="" />
          <svg viewBox="0 0 1600 1080" aria-hidden="true">
            <polygon v-for="p in PLACES" :key="p.id" :points="p.quad.map((q) => q.join()).join(' ')" @click="go({ place: p.id })" />
            <polygon v-for="(w, n) in waiters.slice(0, CHAIRS.length)" :key="'c' + w.name" :points="CHAIRS[n].quad.map((q) => q.join()).join(' ')" @click="go({ place: 'waiting', waiter: w.name })" />
          </svg>

          <div class="cm-bridge-flat screen" :class="{ calm: list && isCalm(list) }" :style="onto(SCREEN)" @click="go({ place: 'screen' })">
            <strong>{{ headline }}</strong><span>{{ footnote }}</span>
          </div>
          <div v-for="p in BOARDS" :key="p.id" class="cm-bridge-flat board" :class="[p.id, { some: at(p.id).length }]" :style="onto(p)" @click="go({ place: p.id })">
            <button v-for="i in at(p.id).slice(0, at(p.id).length > 4 ? 3 : 4)" :key="i.id" type="button" tabindex="-1" class="cm-bridge-note" :class="i.level" @click.stop="go({ place: p.id, item: i.id })">{{ i.title }}</button>
            <span v-if="at(p.id).length > 4" class="cm-bridge-more">+{{ at(p.id).length - 3 }} more</span>
          </div>

          <img v-for="m in seated" :key="m.name" class="cm-bridge-who" :src="m.src" alt="" :style="{ left: m.x + 'px', top: m.y + 'px' }" @click="go({ crew: m.name })" />
          <span v-for="m in seated" :key="'n' + m.name" class="cm-bridge-name" :class="{ up: m.handUp }" :style="{ left: m.at[0] + 'px', top: m.at[1] + 'px' }">{{ m.name }}</span>
          <span v-if="crew.length > SPOTS.length" class="cm-bridge-name" :style="{ left: '820px', top: '930px' }">+{{ crew.length - SPOTS.length }} more</span>
          <span v-for="(w, n) in waiters.slice(0, CHAIRS.length)" :key="'w' + w.name" class="cm-bridge-name" :class="{ up: w.count }" :style="{ left: CHAIRS[n].tag[0] + 'px', top: CHAIRS[n].tag[1] + 'px' }">{{ w.me ? 'you' : w.name }}</span>
          <button v-for="p in PLACES" :key="'t' + p.id" type="button" tabindex="-1" class="cm-bridge-tag" :class="[p.id, { some: flag(p.id) }]" :style="{ left: p.tag[0] + 'px', top: p.tag[1] + 'px' }" @click="go({ place: p.id })">
            {{ p.name }}<b v-if="flag(p.id)">{{ flag(p.id) }}</b>
          </button>
        </div>
      </div>

      <div ref="panel" class="cm-bridge-panel">
        <button v-if="placeId || crewName" type="button" class="cm-btn xs alt" @click="back">{{ itemId ? 'Back' : 'Step back' }}</button>

        <template v-if="item">
          <h2 tabindex="-1">{{ item.title }}</h2>
          <p class="cm-bridge-level" :class="item.level">{{ LEVEL_NAME[item.level] }}</p>
          <p v-if="item.level === 'roadblock'" class="cm-bridge-stop"><strong>What has stopped:</strong> {{ item.stopped || "The card doesn't say." }}</p>
          <p v-if="item.text" class="cm-bridge-text">{{ item.text }}</p>
          <p v-if="item.shortened" class="cm-hint">This text was shortened.</p>
          <dl>
            <dt>Whose it is</dt><dd>{{ item.owner || 'Nobody has taken it yet' }}</dd>
            <template v-if="item.waitingOn"><dt>Waiting for</dt><dd>{{ sameName(item.waitingOn, list?.me ?? '') ? 'You' : item.waitingOn }}<span v-if="item.waitingKnown === false && !sameName(item.waitingOn, list?.me ?? '')" class="cm-hint"> (not in this chat)</span></dd></template>
            <template v-if="item.updatedAt"><dt>Last change</dt><dd>{{ when(item.updatedAt) }}</dd></template>
          </dl>
          <button v-if="waitsForMe(item) && canAnswerInChat(item)" type="button" class="cm-btn cm-bridge-answer" @click="answerInChat(item)">Answer in the chat</button>
          <p v-else-if="waitsForMe(item)" class="cm-hint">{{ item.owner ? `No agent named ${item.owner} is in this chat.` : 'No agent has taken this card yet.' }}</p>
          <a v-if="item.link" class="cm-bridge-agent-link" :href="item.link" target="_blank" rel="noopener noreferrer">For agents: the task on {{ site(item.link) }}</a>
        </template>

        <template v-else>
          <h2 tabindex="-1">{{ title }}</h2>
          <p class="cm-hint" :role="placeId || crewName ? undefined : 'status'">{{ hint }}</p>
          <p v-if="placeId === 'screen'"><strong>{{ headline }}.</strong> {{ footnote }}</p>

          <template v-if="!placeId && !crewName">
            <button v-for="p in PLACES.filter((q) => q.id !== 'screen')" :key="p.id" type="button" class="cm-bridge-row" :class="[p.id, { some: at(p.id).length }]" @click="go({ place: p.id })">
              <strong>{{ p.name }}</strong><span>{{ count(at(p.id).length, 'card') }}</span>
            </button>
            <h3 v-if="crew.length">Who has a card</h3>
            <button v-for="m in crew" :key="m.name" type="button" class="cm-bridge-row" @click="go({ crew: m.name })">
              <strong>{{ m.name }}</strong><span>{{ m.handUp ? 'hand up' : count(items.filter((i) => i.owner === m.name).length, 'card') }}</span>
            </button>
          </template>
          <template v-else-if="placeId === 'waiting' && !waiterName && waiters.length">
            <button v-for="w in waiters" :key="w.name" type="button" class="cm-bridge-row" :class="{ needs_answer: w.count, some: w.count }" @click="go({ place: 'waiting', waiter: w.name })">
              <strong>{{ w.me ? 'You' : w.name }}</strong><span>{{ count(w.count, 'card') }}</span>
            </button>
          </template>
          <template v-else>
            <button v-for="i in shown" :key="i.id" type="button" class="cm-bridge-row" :class="[i.level, 'some']" @click="open(i)">
              <strong>{{ i.title }}</strong><span v-if="i.waitingOn && !waiterName">waiting for {{ sameName(i.waitingOn, list?.me ?? '') ? 'you' : i.waitingOn }}</span><span v-else-if="i.owner">{{ i.owner }}</span><span v-else>free to take</span>
            </button>
            <p v-if="!shown.length && placeId !== 'screen'" class="cm-hint">{{ list?.status !== 'ok' ? 'Nothing here that we can read.' : list.hasMore ? 'Nothing here among the cards we can show.' : waiter?.me ? 'Nothing waits for you.' : 'Nothing here.' }}</p>
          </template>
        </template>
      </div>
    </div>
  </section>
</template>
