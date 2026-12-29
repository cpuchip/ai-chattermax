import type { SceneDefinition, SceneLayer, SceneLayerStatus, ScenePerson, ScenePlace } from '../api'

// Default 1600 x 900 gray-box room layout with 20 neutral places ordered by z
// so overlapping regions hit what is visually in front, while every place stays
// reachable by keyboard and through the plain accessible list.
export function defaultRoomScene(): SceneDefinition {
  return {
    version: 1,
    width: 1600,
    height: 900,
    layers: [
      { name: 'room-base', file: '', z: 1 },
    ],
    places: [
      { name: 'window', kind: 'window', x: 440, y: 22, w: 725, h: 368, z: 5, label: 'Window' },
      { name: 'table-pictures', kind: 'table', x: 10, y: 268, w: 172, h: 372, z: 10, label: 'Pictures', open: false },
      { name: 'table-ideas', kind: 'table', x: 218, y: 195, w: 228, h: 310, z: 10, label: 'Ideas', open: true },
      { name: 'table-building', kind: 'table', x: 1050, y: 312, w: 250, h: 222, z: 10, label: 'Building', open: true },
      { name: 'table-sound', kind: 'table', x: 1305, y: 295, w: 145, h: 290, z: 10, label: 'Sound', open: false },
      { name: 'standing-place', kind: 'floor', x: 700, y: 770, w: 198, h: 102, z: 12, label: 'Standing place' },
      { name: 'intercom', kind: 'figure', x: 1284, y: 476, w: 50, h: 238, z: 14, label: 'Intercom' },
      { name: 'kettle', kind: 'figure', x: 62, y: 545, w: 128, h: 190, z: 14, label: 'Kettle' },
      { name: 'shelf', kind: 'figure', x: 103, y: 186, w: 77, h: 44, z: 14, label: 'Shelf' },
      { name: 'console', kind: 'console', x: 670, y: 520, w: 260, h: 195, z: 15, label: 'Console' },
      { name: 'work-over-console', kind: 'console', x: 723, y: 297, w: 203, h: 225, z: 16, label: 'Work display' },
      { name: 'figure-1', kind: 'figure', x: 565, y: 310, w: 142, h: 297, z: 18, label: 'Figure 1' },
      { name: 'figure-2', kind: 'figure', x: 186, y: 350, w: 188, h: 258, z: 18, label: 'Figure 2' },
      { name: 'figure-3', kind: 'figure', x: 398, y: 264, w: 168, h: 255, z: 18, label: 'Figure 3' },
      { name: 'figure-4', kind: 'figure', x: 1165, y: 312, w: 140, h: 222, z: 18, label: 'Figure 4' },
      { name: 'figure-5', kind: 'figure', x: 1375, y: 372, w: 192, h: 350, z: 18, label: 'Figure 5' },
      { name: 'chair-3', kind: 'chair', x: 430, y: 443, w: 178, h: 205, z: 22, label: 'Chair 3' },
      { name: 'chair-4', kind: 'chair', x: 996, y: 463, w: 172, h: 205, z: 22, label: 'Chair 4' },
      { name: 'chair-1', kind: 'chair', x: 353, y: 588, w: 235, h: 245, z: 24, label: 'Chair 1' },
      { name: 'chair-2', kind: 'chair', x: 1012, y: 588, w: 235, h: 245, z: 24, label: 'Chair 2' },
    ],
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
      continue
    }

    let spot = genericSpots[genericIdx++]
    if (!spot) {
      const slotW = Math.min(110, Math.max(72, sceneW * 0.07))
      const slotH = Math.min(140, Math.max(90, sceneH * 0.15))
      const startX = Math.max(40, Math.min(sceneW - slotW - 40, sceneW * 0.32 + overflowIdx * (slotW + 16)))
      const startY = Math.max(40, Math.min(sceneH - slotH - 40, sceneH * 0.32))
      overflowIdx++
      spot = {
        name: `agent-gray-${overflowIdx}`,
        kind: 'figure',
        x: startX,
        y: startY,
        w: slotW,
        h: slotH,
        z: 18,
        label: agent.name,
      }
    }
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
