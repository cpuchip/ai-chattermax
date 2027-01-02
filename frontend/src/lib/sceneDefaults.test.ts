import { describe, expect, it } from 'vitest'
import {
  defaultPortraitGrayRoomScene,
  defaultRoomScene,
  normalizeGrayRoomScene,
  resolveVisibleFigures,
} from './sceneDefaults'
import { fitCamera } from './sceneCamera'
import type { SceneDefinition, ScenePerson, ScenePlace } from '../api'

function overlapArea(a: Pick<ScenePlace, 'x' | 'y' | 'w' | 'h'>, b: Pick<ScenePlace, 'x' | 'y' | 'w' | 'h'>): number {
  const ox = Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x)
  const oy = Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y)
  return ox > 0 && oy > 0 ? ox * oy : 0
}

function isPropFigure(p: ScenePlace): boolean {
  const n = p.name.toLowerCase()
  return p.kind === 'figure' && (n === 'intercom' || n === 'kettle' || n === 'shelf')
}

describe('defaultRoomScene gray-room geometry', () => {
  it('places all four chairs without overlapping each other or any visible room place', () => {
    const scene = defaultRoomScene()
    const visiblePlaces = scene.places.filter((p) => !isPropFigure(p))
    const chairs = visiblePlaces.filter((p) => p.kind === 'chair')
    expect(chairs.map((c) => c.name).sort()).toEqual(['chair-1', 'chair-2', 'chair-3', 'chair-4'])

    for (let i = 0; i < visiblePlaces.length; i++) {
      const a = visiblePlaces[i]
      expect(a.x).toBeGreaterThanOrEqual(0)
      expect(a.y).toBeGreaterThanOrEqual(0)
      expect(a.x + a.w).toBeLessThanOrEqual(scene.width)
      expect(a.y + a.h).toBeLessThanOrEqual(scene.height)
      for (let j = i + 1; j < visiblePlaces.length; j++) {
        const b = visiblePlaces[j]
        expect(
          overlapArea(a, b),
          `${a.name} overlaps ${b.name}`,
        ).toBe(0)
      }
    }
  })

  it('sizes chairs so each remains at least 44px on screen when fitted to portrait and sideways phones', () => {
    const scene = defaultRoomScene()
    const chairs = scene.places.filter((p) => p.kind === 'chair')
    const phoneViewports = [
      { name: '360x601 portrait', width: 360, height: 433 },
      { name: '411x687 portrait', width: 411, height: 519 },
      { name: '601x360 sideways', width: 601, height: 192 },
    ]
    for (const vp of phoneViewports) {
      const cam = fitCamera(scene.width, scene.height, vp, {
        minScale: 0.1,
        maxScale: 3.0,
        maxFps: 30,
        easeMs: 220,
        paddingPx: 6,
      })
      for (const c of chairs) {
        expect(c.w * cam.scale, `${c.name} width on ${vp.name}`).toBeGreaterThanOrEqual(44)
        expect(c.h * cam.scale, `${c.name} height on ${vp.name}`).toBeGreaterThanOrEqual(44)
      }
    }
  })

  it('places 1, 4, and 9 people (including overflow agents) without overlapping chairs, tables, or other figures', () => {
    const scene = defaultRoomScene()
    const staticVisible = scene.places.filter((p) => p.kind !== 'figure')

    const makeAgents = (count: number): ScenePerson[] =>
      Array.from({ length: count }, (_, idx) => ({
        id: `agent-${idx + 1}`,
        name: `Helper ${idx + 1}`,
        kind: 'persona',
        status: 'working',
      }))

    const cases: Array<{ label: string; here: ScenePerson[] }> = [
      { label: '1 person', here: [{ id: 'u-1', name: 'Alice', kind: 'human' }] },
      {
        label: '4 people',
        here: [
          { id: 'u-1', name: 'Alice', kind: 'human' },
          { id: 'u-2', name: 'Bob', kind: 'human' },
          { id: 'u-3', name: 'Cara', kind: 'human' },
          { id: 'u-4', name: 'Erin', kind: 'human' },
        ],
      },
      {
        label: '9 people (4 humans + 5 agents)',
        here: [
          { id: 'u-1', name: 'Alice', kind: 'human' },
          { id: 'u-2', name: 'Bob', kind: 'human' },
          { id: 'u-3', name: 'Cara', kind: 'human' },
          { id: 'u-4', name: 'Erin', kind: 'human' },
          ...makeAgents(5),
        ],
      },
      {
        label: '9 people (1 human + 8 agents overflow)',
        here: [
          { id: 'u-1', name: 'Alice', kind: 'human' },
          ...makeAgents(8),
        ],
      },
    ]

    for (const tc of cases) {
      const figs = resolveVisibleFigures(
        scene.places,
        tc.here,
        new Map(),
        new Set(),
        scene.width,
        scene.height,
      )
      for (let i = 0; i < figs.length; i++) {
        const fp = figs[i].place
        expect(fp.x, `${tc.label} ${fp.name} x`).toBeGreaterThanOrEqual(0)
        expect(fp.y, `${tc.label} ${fp.name} y`).toBeGreaterThanOrEqual(0)
        expect(fp.x + fp.w, `${tc.label} ${fp.name} right`).toBeLessThanOrEqual(scene.width)
        expect(fp.y + fp.h, `${tc.label} ${fp.name} bottom`).toBeLessThanOrEqual(scene.height)
        for (const s of staticVisible) {
          expect(
            overlapArea(fp, s),
            `${tc.label}: ${fp.name} overlaps ${s.name}`,
          ).toBe(0)
        }
        for (let j = i + 1; j < figs.length; j++) {
          expect(
            overlapArea(fp, figs[j].place),
            `${tc.label}: ${fp.name} overlaps ${figs[j].place.name}`,
          ).toBe(0)
        }
      }
    }
  })

  it('upgrades legacy unpainted default gray scenes only when all 20 places match the legacy default', () => {
    const legacy: SceneDefinition = {
      version: 1,
      width: 1600,
      height: 900,
      layers: [{ name: 'room-base', file: '', z: 1 }],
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
        { name: 'chair-3', kind: 'chair', x: 430, y: 443, w: 178, h: 205, z: 22, label: 'West Chair' },
        { name: 'chair-4', kind: 'chair', x: 996, y: 443, w: 172, h: 205, z: 22, label: 'East Chair' },
        { name: 'chair-1', kind: 'chair', x: 353, y: 588, w: 235, h: 245, z: 24, label: 'Chair 1' },
        { name: 'chair-2', kind: 'chair', x: 1012, y: 588, w: 235, h: 245, z: 24, label: 'Chair 2' },
      ],
    }

    const upgraded = normalizeGrayRoomScene(legacy)
    const upChairs = upgraded.places.filter((p) => p.kind === 'chair')
    expect(upChairs.find((c) => c.name === 'chair-3')?.label).toBe('West Chair')
    for (let i = 0; i < upChairs.length; i++) {
      for (let j = i + 1; j < upChairs.length; j++) {
        expect(overlapArea(upChairs[i], upChairs[j])).toBe(0)
      }
    }

    const painted: SceneDefinition = {
      ...legacy,
      layers: [{ name: 'room-base', file: 'file-art-1', z: 1 }],
    }
    expect(normalizeGrayRoomScene(painted)).toBe(painted)

    // Moving even a single table leaves the entire custom layout untouched.
    const movedTable: SceneDefinition = {
      ...legacy,
      places: legacy.places.map((p) => (p.name === 'table-ideas' ? { ...p, x: 250 } : p)),
    }
    expect(normalizeGrayRoomScene(movedTable)).toBe(movedTable)

    const movedChair: SceneDefinition = {
      ...legacy,
      places: legacy.places.map((p) => (p.name === 'chair-1' ? { ...p, x: 100 } : p)),
    }
    expect(normalizeGrayRoomScene(movedChair)).toBe(movedChair)
  })

  it('builds a nearly-square upright gray room (900x900) that grows downwards for >4 agents and summarizes 9+ agents without overlapping chairs', () => {
    const portrait = defaultPortraitGrayRoomScene()
    expect(portrait.width).toBe(900)
    expect(portrait.height).toBe(900)
    const visiblePlaces = portrait.places.filter((p) => !isPropFigure(p))
    for (let i = 0; i < visiblePlaces.length; i++) {
      const a = visiblePlaces[i]
      expect(a.x).toBeGreaterThanOrEqual(0)
      expect(a.y).toBeGreaterThanOrEqual(0)
      expect(a.x + a.w).toBeLessThanOrEqual(portrait.width)
      expect(a.y + a.h).toBeLessThanOrEqual(portrait.height)
      for (let j = i + 1; j < visiblePlaces.length; j++) {
        expect(overlapArea(a, visiblePlaces[j]), `${a.name} overlaps ${visiblePlaces[j].name}`).toBe(0)
      }
    }

    const portraitTall = defaultPortraitGrayRoomScene(undefined, 8)
    expect(portraitTall.width).toBe(900)
    expect(portraitTall.height).toBe(1060)

    const makeAgents = (n: number): ScenePerson[] =>
      Array.from({ length: n }, (_, idx) => ({
        id: `a-${idx + 1}`,
        name: `Helper ${idx + 1}`,
        kind: 'persona',
        status: 'working',
      }))

    for (const count of [4, 8, 12, 14]) {
      const sc = defaultPortraitGrayRoomScene(undefined, count)
      const figs = resolveVisibleFigures(
        sc.places,
        [{ id: 'u-1', name: 'Alice', kind: 'human' }, ...makeAgents(count)],
        new Map(),
        new Set(),
        sc.width,
        sc.height,
      )
      if (count <= 8) {
        expect(figs.length).toBe(count)
      } else {
        expect(figs.length).toBe(8)
        expect(figs[7].persona.name).toBe(`+ ${count - 7} more`)
      }
      const staticVisible = sc.places.filter((p) => p.kind !== 'figure')
      for (let i = 0; i < figs.length; i++) {
        const fp = figs[i].place
        expect(fp.y + fp.h).toBeLessThanOrEqual(sc.height - 150)
        for (const s of staticVisible) {
          expect(overlapArea(fp, s), `${count} agents: ${fp.name} overlaps ${s.name}`).toBe(0)
        }
        for (let j = i + 1; j < figs.length; j++) {
          expect(overlapArea(fp, figs[j].place), `${count} agents: ${fp.name} overlaps ${figs[j].place.name}`).toBe(0)
        }
      }
    }
  })
})
