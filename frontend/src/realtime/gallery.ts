import type { Artwork, PublicationEvent } from '../api/types'
import { publishedPayload } from '../api/types.ts'

export const MAX_WALL_ITEMS = 48
export const REVEAL_DURATION_MS = 6000
export const MAX_REVEAL_WAIT_MS = 120000

export interface GalleryState {
  items: Artwork[]
  queue: Artwork[]
  current: Artwork | null
  versions: Map<string, number>
  seenEvents: Set<string>
}

export function createGallery(): GalleryState {
  return {
    items: [],
    queue: [],
    current: null,
    versions: new Map(),
    seenEvents: new Set(),
  }
}

export function putOnWall(state: GalleryState, artwork: Artwork): void {
  state.items = [
    artwork,
    ...state.items.filter((item) => item.id !== artwork.id),
  ].slice(0, MAX_WALL_ITEMS)
}

// 事件去重与版本过滤先于展示调度，撤展可以立即取消当前揭幕及全部排队项。
export function applyEvent(
  state: GalleryState,
  event: PublicationEvent,
): 'WALL' | 'QUEUED' | 'REMOVED' | undefined {
  if (state.seenEvents.has(event.eventId)) return
  state.seenEvents.add(event.eventId)
  if (state.seenEvents.size > 2000)
    state.seenEvents.delete(state.seenEvents.values().next().value!)
  if (event.stateVersion < (state.versions.get(event.artworkId) ?? 0)) return
  state.versions.set(event.artworkId, event.stateVersion)
  if (event.type === 'artwork:removed') {
    state.items = state.items.filter((item) => item.id !== event.artworkId)
    state.queue = state.queue.filter((item) => item.id !== event.artworkId)
    if (state.current?.id === event.artworkId) state.current = null
    return 'REMOVED'
  }
  const artwork = publishedPayload(event)
  if (!['artwork:published', 'artwork:reveal'].includes(event.type) || !artwork)
    return
  if (event.type === 'artwork:published' && artwork.displayMode === 'WALL') {
    putOnWall(state, artwork)
    return 'WALL'
  }
  if (
    event.type === 'artwork:published' &&
    state.items.some((item) => item.id === artwork.id)
  ) {
    putOnWall(state, artwork)
    return
  }
  if (
    state.queue.some((item) => item.id === artwork.id) ||
    state.current?.id === artwork.id
  )
    return
  if (
    (state.queue.length + Number(Boolean(state.current))) * REVEAL_DURATION_MS >
    MAX_REVEAL_WAIT_MS
  ) {
    putOnWall(state, artwork)
    return 'WALL'
  }
  state.queue.push(artwork)
  return 'QUEUED'
}

export function applySnapshot(
  state: GalleryState,
  items: Artwork[],
): Artwork[] {
  const approved = items.filter((item) => item.status === 'APPROVED')
  const allowed = new Set(approved.map((item) => item.id))
  state.queue = state.queue.filter((item) => allowed.has(item.id))
  if (state.current && !allowed.has(state.current.id)) state.current = null
  const queued = new Set(state.queue.map((item) => item.id))
  const overflow: Artwork[] = []
  state.items = approved
    .filter((item) => item.displayMode !== 'QUEUED')
    .slice(0, MAX_WALL_ITEMS)
  for (const item of approved
    .filter((item) => item.displayMode === 'QUEUED')
    .reverse()) {
    if (queued.has(item.id) || state.current?.id === item.id) continue
    if (
      (state.queue.length + Number(Boolean(state.current))) *
        REVEAL_DURATION_MS >
      MAX_REVEAL_WAIT_MS
    ) {
      putOnWall(state, item)
      overflow.push(item)
    } else {
      state.queue.push(item)
    }
  }
  state.versions = new Map(approved.map((item) => [item.id, item.stateVersion]))
  return overflow
}
