import type { SceneDefinition, SceneLayer, SceneLayerStatus, ScenePerson, ScenePlace } from '../api'

// Default 1600 x 900 gray-box room layout with 20 neutral places arranged without
// overlap so chairs, tables, landmarks, and connected figures stay distinct at full
// room fit on both phone and desktop screens.
export function defaultRoomScene(): SceneDefinition {
  return {
    version: 1,
    width: 1600,
    height: 900,
    layers: [
      { name: 'room-base', file: '', z: 1 },
    ],
    places: [
      { name: 'window', kind: 'window', x: 505, y: 20, w: 590, h: 200, z: 5, label: 'Window' },
      { name: 'table-pictures', kind: 'table', x: 20, y: 20, w: 220, h: 200, z: 10, label: 'Pictures', open: false },
      { name: 'table-ideas', kind: 'table', x: 260, y: 20, w: 220, h: 200, z: 10, label: 'Ideas', open: true },
      { name: 'table-building', kind: 'table', x: 1120, y: 20, w: 220, h: 200, z: 10, label: 'Building', open: true },
      { name: 'table-sound', kind: 'table', x: 1360, y: 20, w: 220, h: 200, z: 10, label: 'Sound', open: false },
      { name: 'standing-place', kind: 'floor', x: 680, y: 690, w: 240, h: 175, z: 12, label: 'Standing place' },
      { name: 'intercom', kind: 'figure', x: 1490, y: 780, w: 90, h: 100, z: 14, label: 'Intercom' },
      { name: 'kettle', kind: 'figure', x: 20, y: 814, w: 90, h: 66, z: 14, label: 'Kettle' },
      { name: 'shelf', kind: 'figure', x: 20, y: 760, w: 90, h: 44, z: 14, label: 'Shelf' },
      { name: 'console', kind: 'console', x: 665, y: 455, w: 270, h: 200, z: 15, label: 'Console' },
      { name: 'work-over-console', kind: 'console', x: 685, y: 250, w: 230, h: 175, z: 16, label: 'Work display' },
      { name: 'figure-1', kind: 'figure', x: 185, y: 250, w: 160, h: 145, z: 18, label: 'Figure 1' },
      { name: 'figure-2', kind: 'figure', x: 185, y: 420, w: 160, h: 145, z: 18, label: 'Figure 2' },
      { name: 'figure-3', kind: 'figure', x: 185, y: 590, w: 160, h: 145, z: 18, label: 'Figure 3' },
      { name: 'figure-4', kind: 'figure', x: 1255, y: 250, w: 160, h: 145, z: 18, label: 'Figure 4' },
      { name: 'figure-5', kind: 'figure', x: 1255, y: 420, w: 160, h: 145, z: 18, label: 'Figure 5' },
      { name: 'chair-3', kind: 'chair', x: 375, y: 390, w: 245, h: 220, z: 22, label: 'Chair 3' },
      { name: 'chair-4', kind: 'chair', x: 980, y: 390, w: 245, h: 220, z: 22, label: 'Chair 4' },
      { name: 'chair-1', kind: 'chair', x: 375, y: 645, w: 245, h: 220, z: 24, label: 'Chair 1' },
      { name: 'chair-2', kind: 'chair', x: 980, y: 645, w: 245, h: 220, z: 24, label: 'Chair 2' },
    ],
  }
}

// Upgrade an already-saved unpainted default gray room that still carries the
// original overlapping chair boxes, while leaving painted rooms and custom
// layouts completely untouched.
export function normalizeGrayRoomScene(scene: SceneDefinition): SceneDefinition {
  if (scene.width !== 1600 || scene.height !== 900) return scene
  if (scene.layers.some((l) => Boolean(l.file && l.file.trim()))) return scene

  const byName = new Map<string, ScenePlace>()
  for (const p of scene.places) byName.set(p.name, p)
  const c1 = byName.get('chair-1')
  const c2 = byName.get('chair-2')
  const c3 = byName.get('chair-3')
  const c4 = byName.get('chair-4')
  const isLegacyDefaultChairs = Boolean(
    c1 && c1.x === 353 && c1.y === 588 && c1.w === 235 && c1.h === 245 &&
    c2 && c2.x === 1012 && c2.y === 588 && c2.w === 235 && c2.h === 245 &&
    c3 && c3.x === 430 && c3.y === 443 && c3.w === 178 && c3.h === 205 &&
    c4 && c4.x === 996 && (c4.y === 443 || c4.y === 463) && c4.w === 172 && c4.h === 205,
  )
  if (!isLegacyDefaultChairs) return scene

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

function findOverflowSlot(
  obstacles: BoxRect[],
  sceneW: number,
  sceneH: number,
  overflowIdx: number,
): BoxRect {
  const slotW = Math.min(160, Math.max(72, Math.round(sceneW * 0.1)))
  const slotH = Math.min(145, Math.max(90, Math.round(sceneH * 0.16)))
  const margin = 12
  const pad = 12

  // Preferred open-room positions keep the bottom-right clear of phone zoom controls
  // until all left, upper, and inner-right spots are filled.
  const preferred: Array<[number, number]> = [
    [12, 250],
    [12, 420],
    [12, 590],
    [1255, 590],
    [400, 245],
    [1005, 245],
    [185, 745],
    [1255, 745],
    [1428, 250],
    [1428, 420],
    [1428, 590],
  ]

  for (const [px, py] of preferred) {
    const cand: BoxRect = { x: px, y: py, w: slotW, h: slotH }
    if (cand.x < 0 || cand.y < 0 || cand.x + cand.w > sceneW || cand.y + cand.h > sceneH) {
      continue
    }
    if (!obstacles.some((o) => rectsOverlap(cand, o, pad))) {
      return cand
    }
  }

  // General non-overlapping grid scan for custom room dimensions or very large groups.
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

  // Last resort if the room is completely packed.
  const startX = Math.max(margin, Math.min(sceneW - slotW - margin, margin + overflowIdx * (slotW + pad)))
  const startY = Math.max(margin, Math.min(sceneH - slotH - margin, Math.round(sceneH * 0.28)))
  return { x: startX, y: startY, w: slotW, h: slotH }
}

// Match only REALLY connected personas to figure places. Disconnected agents
// never appear. Connected agents without a painted figure receive a gray figure
// box with their name.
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

  for (const agent of connectedAgents) {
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
      const slot = findOverflowSlot(obstacles, sceneW, sceneH, overflowIdx)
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
