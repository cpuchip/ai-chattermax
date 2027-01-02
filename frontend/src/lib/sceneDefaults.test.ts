import { describe, expect, it } from 'vitest'
import { defaultRoomScene, normalizeGrayRoomScene, resolveVisibleFigures } from './sceneDefaults'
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

  it('upgrades legacy unpainted default gray scenes while leaving painted and custom scenes untouched', () => {
    const legacy: SceneDefinition = {
      version: 1,
      width: 1600,
      height: 900,
      layers: [{ name: 'room-base', file: '', z: 1 }],
      places: [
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

    const custom: SceneDefinition = {
      ...legacy,
      places: legacy.places.map((p) => (p.name === 'chair-1' ? { ...p, x: 100 } : p)),
    }
    expect(normalizeGrayRoomScene(custom)).toBe(custom)
  })
})
