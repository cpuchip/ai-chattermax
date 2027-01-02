import type { SceneDefinition, SceneLayer, SceneLayerStatus, ScenePerson, ScenePlace } from '../api'

type PlaceRect = {
  name: string
  kind: ScenePlace['kind']
  x: number
  y: number
  w: number
  h: number
}

const LEGACY_DEFAULT_PLACES: PlaceRect[] = [
  { name: 'window', kind: 'window', x: 440, y: 22, w: 725, h: 368 },
  { name: 'table-pictures', kind: 'table', x: 10, y: 268, w: 172, h: 372 },
  { name: 'table-ideas', kind: 'table', x: 218, y: 195, w: 228, h: 310 },
  { name: 'table-building', kind: 'table', x: 1050, y: 312, w: 250, h: 222 },
  { name: 'table-sound', kind: 'table', x: 1305, y: 295, w: 145, h: 290 },
  { name: 'standing-place', kind: 'floor', x: 700, y: 770, w: 198, h: 102 },
  { name: 'intercom', kind: 'figure', x: 1284, y: 476, w: 50, h: 238 },
  { name: 'kettle', kind: 'figure', x: 62, y: 545, w: 128, h: 190 },
  { name: 'shelf', kind: 'figure', x: 103, y: 186, w: 77, h: 44 },
  { name: 'console', kind: 'console', x: 670, y: 520, w: 260, h: 195 },
  { name: 'work-over-console', kind: 'console', x: 723, y: 297, w: 203, h: 225 },
  { name: 'figure-1', kind: 'figure', x: 565, y: 310, w: 142, h: 297 },
  { name: 'figure-2', kind: 'figure', x: 186, y: 350, w: 188, h: 258 },
  { name: 'figure-3', kind: 'figure', x: 398, y: 264, w: 168, h: 255 },
  { name: 'figure-4', kind: 'figure', x: 1165, y: 312, w: 140, h: 222 },
  { name: 'figure-5', kind: 'figure', x: 1375, y: 372, w: 192, h: 350 },
  { name: 'chair-3', kind: 'chair', x: 430, y: 443, w: 178, h: 205 },
  { name: 'chair-4', kind: 'chair', x: 996, y: 463, w: 172, h: 205 },
  { name: 'chair-1', kind: 'chair', x: 353, y: 588, w: 235, h: 245 },
  { name: 'chair-2', kind: 'chair', x: 1012, y: 588, w: 235, h: 245 },
]

// Default 1600 x 900 gray-box room layout with 20 neutral places arranged without
// overlap so chairs, tables, landmarks, and connected figures stay distinct at full
// room fit on both desktop and landscape phone screens.
export function defaultRoomScene(): SceneDefinition {
  return {
    version: 1,
    width: 1600,
    height: 900,
    layers: [
      { name: 'room-base', file: '', z: 1 },
    ],
    places: [
      { name: 'window', kind: 'window', x: 456, y: 16, w: 688, h: 170, z: 5, label: 'Window' },
      { name: 'table-pictures', kind: 'table', x: 20, y: 16, w: 200, h: 170, z: 10, label: 'Pictures', open: false },
      { name: 'table-ideas', kind: 'table', x: 236, y: 16, w: 200, h: 170, z: 10, label: 'Ideas', open: true },
      { name: 'table-building', kind: 'table', x: 1164, y: 16, w: 200, h: 170, z: 10, label: 'Building', open: true },
      { name: 'table-sound', kind: 'table', x: 1380, y: 16, w: 200, h: 170, z: 10, label: 'Sound', open: false },
      { name: 'standing-place', kind: 'floor', x: 690, y: 616, w: 220, h: 165, z: 12, label: 'Standing place' },
      { name: 'intercom', kind: 'figure', x: 1498, y: 780, w: 90, h: 100, z: 14, label: 'Intercom' },
      { name: 'kettle', kind: 'figure', x: 12, y: 814, w: 90, h: 66, z: 14, label: 'Kettle' },
      { name: 'shelf', kind: 'figure', x: 12, y: 760, w: 90, h: 44, z: 14, label: 'Shelf' },
      { name: 'console', kind: 'console', x: 690, y: 398, w: 220, h: 195, z: 15, label: 'Console' },
      { name: 'work-over-console', kind: 'console', x: 695, y: 210, w: 210, h: 165, z: 16, label: 'Work display' },
      { name: 'figure-1', kind: 'figure', x: 175, y: 215, w: 150, h: 150, z: 18, label: 'Figure 1' },
      { name: 'figure-2', kind: 'figure', x: 175, y: 385, w: 150, h: 150, z: 18, label: 'Figure 2' },
      { name: 'figure-3', kind: 'figure', x: 175, y: 555, w: 150, h: 150, z: 18, label: 'Figure 3' },
      { name: 'figure-4', kind: 'figure', x: 1275, y: 215, w: 150, h: 150, z: 18, label: 'Figure 4' },
      { name: 'figure-5', kind: 'figure', x: 1275, y: 385, w: 150, h: 150, z: 18, label: 'Figure 5' },
      { name: 'chair-3', kind: 'chair', x: 345, y: 300, w: 325, h: 265, z: 22, label: 'Chair 3' },
      { name: 'chair-4', kind: 'chair', x: 930, y: 300, w: 325, h: 265, z: 22, label: 'Chair 4' },
      { name: 'chair-1', kind: 'chair', x: 345, y: 590, w: 325, h: 265, z: 24, label: 'Chair 1' },
      { name: 'chair-2', kind: 'chair', x: 930, y: 590, w: 325, h: 265, z: 24, label: 'Chair 2' },
    ],
  }
}

// Upright gray-room display arrangement for narrow/nearly-square phone viewports.
// Starts at 900 x 900 for up to 4 connected agents and grows downwards to 900 x 1060
// only when more than 4 agents are present so a second 4-card figure row sits clear
// above the bottom zoom controls. Chosen by viewport shape at display time and never
// saved over the room's stored 1600 x 900 scene.
export function defaultPortraitGrayRoomScene(source?: SceneDefinition, agentCount = 0): SceneDefinition {
  const height = agentCount > 4 ? 1060 : 900
  const portraitPlaces: ScenePlace[] = [
    { name: 'window', kind: 'window', x: 16, y: 8, w: 868, h: 58, z: 5, label: 'Window' },
    { name: 'table-pictures', kind: 'table', x: 16, y: 72, w: 208, h: 136, z: 10, label: 'Pictures', open: false },
    { name: 'table-ideas', kind: 'table', x: 236, y: 72, w: 208, h: 136, z: 10, label: 'Ideas', open: true },
    { name: 'table-building', kind: 'table', x: 456, y: 72, w: 208, h: 136, z: 10, label: 'Building', open: true },
    { name: 'table-sound', kind: 'table', x: 676, y: 72, w: 208, h: 136, z: 10, label: 'Sound', open: false },
    { name: 'work-over-console', kind: 'console', x: 16, y: 214, w: 281, h: 64, z: 16, label: 'Work display' },
    { name: 'console', kind: 'console', x: 309, y: 214, w: 282, h: 64, z: 15, label: 'Console' },
    { name: 'standing-place', kind: 'floor', x: 603, y: 214, w: 281, h: 64, z: 12, label: 'Standing place' },
    { name: 'chair-3', kind: 'chair', x: 16, y: 286, w: 428, h: 176, z: 22, label: 'Chair 3' },
    { name: 'chair-4', kind: 'chair', x: 456, y: 286, w: 428, h: 176, z: 22, label: 'Chair 4' },
    { name: 'chair-1', kind: 'chair', x: 16, y: 470, w: 428, h: 176, z: 24, label: 'Chair 1' },
    { name: 'chair-2', kind: 'chair', x: 456, y: 470, w: 428, h: 176, z: 24, label: 'Chair 2' },
    { name: 'figure-1', kind: 'figure', x: 16, y: 654, w: 208, h: 86, z: 18, label: 'Figure 1' },
    { name: 'figure-2', kind: 'figure', x: 236, y: 654, w: 208, h: 86, z: 18, label: 'Figure 2' },
    { name: 'figure-3', kind: 'figure', x: 456, y: 654, w: 208, h: 86, z: 18, label: 'Figure 3' },
    { name: 'figure-4', kind: 'figure', x: 676, y: 654, w: 208, h: 86, z: 18, label: 'Figure 4' },
    { name: 'figure-5', kind: 'figure', x: 16, y: 748, w: 208, h: 86, z: 18, label: 'Figure 5' },
    { name: 'shelf', kind: 'figure', x: 16, y: height - 110, w: 90, h: 40, z: 14, label: 'Shelf' },
    { name: 'kettle', kind: 'figure', x: 16, y: height - 64, w: 90, h: 52, z: 14, label: 'Kettle' },
    { name: 'intercom', kind: 'figure', x: 350, y: height - 96, w: 90, h: 84, z: 14, label: 'Intercom' },
  ]

  if (!source) {
    return {
      version: 1,
      width: 900,
      height,
      layers: [{ name: 'room-base', file: '', z: 1 }],
      places: portraitPlaces,
    }
  }

  const byName = new Map<string, ScenePlace>()
  for (const p of portraitPlaces) byName.set(p.name, p)

  return {
    ...source,
    width: 900,
    height,
    places: source.places.map((p) => {
      const mapped = byName.get(p.name)
      if (!mapped || mapped.kind !== p.kind) return p
      return { ...p, x: mapped.x, y: mapped.y, w: mapped.w, h: mapped.h }
    }),
  }
}

function matchesAllPlaces(
  scene: SceneDefinition,
  expected: PlaceRect[],
  allowLegacyChair4Y = false,
): boolean {
  if (scene.width !== 1600 || scene.height !== 900) return false
  if (scene.layers.some((l) => Boolean(l.file && l.file.trim()))) return false
  if (scene.places.length !== expected.length) return false

  const byName = new Map<string, ScenePlace>()
  for (const p of scene.places) {
    if (byName.has(p.name)) return false
    byName.set(p.name, p)
  }

  for (const exp of expected) {
    const got = byName.get(exp.name)
    if (!got || got.kind !== exp.kind) return false
    const yOk = allowLegacyChair4Y && exp.name === 'chair-4'
      ? (got.y === 443 || got.y === 463)
      : got.y === exp.y
    if (got.x !== exp.x || !yOk || got.w !== exp.w || got.h !== exp.h) {
      return false
    }
  }
  return true
}

export function isLegacyDefaultGrayScene(scene: SceneDefinition): boolean {
  return matchesAllPlaces(scene, LEGACY_DEFAULT_PLACES, true)
}

export function isDefaultGrayRoomScene(scene: SceneDefinition): boolean {
  if (isLegacyDefaultGrayScene(scene)) return true
  const current = defaultRoomScene().places.map((p) => ({
    name: p.name,
    kind: p.kind,
    x: p.x,
    y: p.y,
    w: p.w,
    h: p.h,
  }))
  return matchesAllPlaces(scene, current, false)
}

// Upgrade an already-saved unpainted default gray room ONLY when all 20 places
// still sit at the exact legacy default positions. Any painted room or any
// custom move (even a single table) is left completely untouched.
export function normalizeGrayRoomScene(scene: SceneDefinition): SceneDefinition {
  if (!isLegacyDefaultGrayScene(scene)) return scene

  const freshByName = new Map<string, ScenePlace>()
  for (const p of defaultRoomScene().places) freshByName.set(p.name, p)

  return {
    ...scene,
    places: scene.places.map((p) => {
      const upgraded = freshByName.get(p.name)
      if (!upgraded || upgraded.kind !== p.kind) return p
      return {
        ...p,
        x: upgraded.x,
        y: upgraded.y,
        w: upgraded.w,
        h: upgraded.h,
      }
    }),
  }
}

export interface VisibleFigure {
  key: string
  persona: ScenePerson
  place: ScenePlace
  painted: boolean
  layerName: string
}

function isPropFigure(name: string): boolean {
  const n = name.toLowerCase()
  return n === 'intercom' || n === 'kettle' || n === 'shelf'
}

interface BoxRect {
  x: number
  y: number
  w: number
  h: number
}

function rectsOverlap(a: BoxRect, b: BoxRect, pad = 0): boolean {
  return (
    a.x < b.x + b.w + pad &&
    a.x + a.w + pad > b.x &&
    a.y < b.y + b.h + pad &&
    a.y + a.h + pad > b.y
  )
}

function isUprightGraySceneSize(sceneW: number, sceneH: number): boolean {
  return sceneW === 900 && (sceneH === 900 || sceneH === 1060)
}

function findOverflowSlot(
  obstacles: BoxRect[],
  sceneW: number,
  sceneH: number,
): BoxRect | null {
  const isUpright = isUprightGraySceneSize(sceneW, sceneH)
  const slotW = isUpright ? 208 : Math.min(150, Math.max(72, Math.round(sceneW * 0.095)))
  const slotH = isUpright ? 86 : Math.min(150, Math.max(90, Math.round(sceneH * 0.165)))
  const margin = 12
  const pad = isUpright ? 8 : 12

  // Preferred open-room positions keep the bottom-right clear of phone zoom controls
  // and never touch chairs or tables.
  const preferred: Array<[number, number]> = isUpright
    ? [
        [236, 748],
        [456, 748],
        [676, 748],
      ]
    : [
        [12, 215],
        [12, 385],
        [12, 555],
        [1275, 555],
        [1438, 215],
        [1438, 385],
        [1438, 555],
        [175, 725],
        [1275, 725],
      ]

  const maxBottom = isUpright ? sceneH - 200 : sceneH - margin
  for (const [px, py] of preferred) {
    const cand: BoxRect = { x: px, y: py, w: slotW, h: slotH }
    if (cand.x < 0 || cand.y < 0 || cand.x + cand.w > sceneW || cand.y + cand.h > maxBottom) {
      continue
    }
    if (!obstacles.some((o) => rectsOverlap(cand, o, pad))) {
      return cand
    }
  }

  // In the upright gray layout, cap cleanly at the two figure rows so overflow
  // collapses into a "+ N more" card instead of encroaching on chairs or controls.
  if (isUpright) return null

  // General non-overlapping grid scan for custom room dimensions.
  const stepX = Math.max(24, Math.floor((slotW + pad) / 2))
  const stepY = Math.max(24, Math.floor((slotH + pad) / 2))
  for (let y = margin; y + slotH <= sceneH - margin; y += stepY) {
    for (let x = margin; x + slotW <= sceneW - margin; x += stepX) {
      const cand: BoxRect = { x, y, w: slotW, h: slotH }
      if (!obstacles.some((o) => rectsOverlap(cand, o, pad))) {
        return cand
      }
    }
  }

  return null
}

// Match only REALLY connected personas to figure places. Disconnected agents
// never appear. Connected agents without a painted figure receive a gray figure
// box with their name. When no non-overlapping figure slots remain, the last
// gray card summarizes the remaining count as "+ N more".
export function resolveVisibleFigures(
  places: ScenePlace[],
  here: ScenePerson[],
  layerStatusByName: Map<string, SceneLayerStatus>,
  brokenLayers: Set<string>,
  sceneW: number,
  sceneH: number,
): VisibleFigure[] {
  const connectedAgents = here.filter((p) => p.kind === 'persona')
  if (!connectedAgents.length) return []

  const figurePlaces = places.filter((p) => p.kind === 'figure')
  const byPersona = new Map<string, ScenePlace>()
  const genericSpots: ScenePlace[] = []
  for (const fp of figurePlaces) {
    if (fp.personaId) {
      byPersona.set(fp.personaId, fp)
    } else if (!isPropFigure(fp.name)) {
      genericSpots.push(fp)
    }
  }

  const obstacles: BoxRect[] = places
    .filter((p) => p.kind !== 'figure')
    .map((p) => ({ x: p.x, y: p.y, w: p.w, h: p.h }))

  const out: VisibleFigure[] = []
  let genericIdx = 0
  let overflowIdx = 0

  for (let idx = 0; idx < connectedAgents.length; idx++) {
    const agent = connectedAgents[idx]
    const dedicated = byPersona.get(agent.id)
    if (dedicated) {
      const layerName = dedicated.layer || ''
      const st = layerName ? layerStatusByName.get(layerName.toLowerCase()) : undefined
      const painted = Boolean(st && !st.missing && st.url && !brokenLayers.has(st.name))
      out.push({
        key: `fig-${agent.id}`,
        persona: agent,
        place: dedicated,
        painted,
        layerName,
      })
      obstacles.push({ x: dedicated.x, y: dedicated.y, w: dedicated.w, h: dedicated.h })
      continue
    }

    let spot = genericSpots[genericIdx++]
    if (!spot) {
      const slot = findOverflowSlot(obstacles, sceneW, sceneH)
      if (!slot) {
        // Collapse this agent and all remaining agents into the last gray figure card.
        const remaining = connectedAgents.length - idx
        const lastIdx = out.length - 1
        if (lastIdx >= 0 && !out[lastIdx].painted) {
          const totalHidden = remaining + 1
          const summaryLabel = `+ ${totalHidden} more`
          const prev = out[lastIdx]
          out[lastIdx] = {
            key: 'fig-more',
            persona: { id: '__more__', name: summaryLabel, kind: 'persona' },
            place: { ...prev.place, label: summaryLabel },
            painted: false,
            layerName: '',
          }
        }
        break
      }
      overflowIdx++
      spot = {
        name: `agent-gray-${overflowIdx}`,
        kind: 'figure',
        x: slot.x,
        y: slot.y,
        w: slot.w,
        h: slot.h,
        z: 18,
        label: agent.name,
      }
    }
    obstacles.push({ x: spot.x, y: spot.y, w: spot.w, h: spot.h })
    out.push({
      key: `fig-${agent.id}`,
      persona: agent,
      place: { ...spot, label: agent.name },
      painted: false,
      layerName: '',
    })
  }

  return out
}

export interface RenderedLayer {
  layer: SceneLayer
  status: SceneLayerStatus
  showImage: boolean
  isFigureLayer: boolean
}

export function resolveRenderedLayers(
  scene: SceneDefinition,
  statuses: SceneLayerStatus[],
  brokenLayers: Set<string>,
  connectedFigureLayers: Set<string>,
): RenderedLayer[] {
  const statusMap = new Map<string, SceneLayerStatus>()
  for (const s of statuses) {
    statusMap.set(s.name.toLowerCase(), s)
  }

  // Layers bound to a figure place are only rendered when that figure's persona
  // is currently connected.
  const figureOwnedLayers = new Set<string>()
  for (const p of scene.places) {
    if (p.kind === 'figure' && p.layer) {
      figureOwnedLayers.add(p.layer.toLowerCase())
    }
  }

  const sorted = [...scene.layers].sort((a, b) => a.z - b.z)
  const out: RenderedLayer[] = []
  for (const layer of sorted) {
    const key = layer.name.toLowerCase()
    const isFigureLayer = figureOwnedLayers.has(key)
    if (isFigureLayer && !connectedFigureLayers.has(key)) {
      continue
    }
    const status = statusMap.get(key) ?? {
      name: layer.name,
      file: layer.file,
      missing: true,
    }
    const showImage = Boolean(!status.missing && status.url && !brokenLayers.has(layer.name))
    out.push({ layer, status, showImage, isFigureLayer })
  }
  return out
}
