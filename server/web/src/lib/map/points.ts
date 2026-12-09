// Shared country mapping for the world and live maps: points sized by
// visitors, arcs converging on the home country. Pure data only, so
// importing this never pulls the map renderer into a chunk.
import { countryCentroid } from '../format'
import type { Row } from '../api'
import type { Arc } from './Arcs.svelte'

export interface MapPoint {
  cc: string
  visitors: number
  at: [number, number]
}

export interface MapTip {
  cc: string
  visitors: number
  x: number
  y: number
}

export function mapPoints(rows: Row[]): MapPoint[] {
  return rows
    .map((r) => ({ cc: r.key, visitors: r.visitors, at: countryCentroid(r.key) }))
    .filter((p): p is MapPoint => p.at !== null)
}

export function mapMax(points: MapPoint[]): number {
  return Math.max(1, ...points.map((p) => p.visitors))
}

export function mapHub(points: MapPoint[], home: string): [number, number] | null {
  return countryCentroid(home) ?? points[0]?.at ?? null
}

export function mapArcs(points: MapPoint[], home: string, hub: [number, number] | null, max: number): Arc[] {
  return hub ? points.filter((p) => p.cc !== home).map((p) => ({ id: p.cc, from: p.at, to: hub, weight: p.visitors / max })) : []
}

/** Tooltip anchor for a map point, centred above its marker element. */
export function tipFor(p: { cc: string; visitors: number }, el: HTMLElement): MapTip {
  const r = el.getBoundingClientRect()
  return { cc: p.cc, visitors: p.visitors, x: r.left + r.width / 2, y: r.top }
}
