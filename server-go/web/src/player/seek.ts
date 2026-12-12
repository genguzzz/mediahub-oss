/**
 * Seek coalescing on the media element itself. Every seek source (progress-bar drag, touch pan, arrow keys,
 * our own code) ends in a `currentTime` write; each write makes the browser abort the open Range request
 * and open a new one on the 115 CDN. A drag fires dozens of writes. Here writes within `ms` of each other
 * collapse into one: reads return the pending target so the UI follows the finger, and only the last
 * position reaches the network.

 */
export function coalesceSeeks(video: HTMLVideoElement, ms = 250): () => void {
  const proto = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'currentTime')!
  let pending: number | null = null
  let timer = 0
  const flush = () => {
    timer = 0
    if (pending == null) return
    const t = pending
    pending = null
    proto.set!.call(video, t)
  }
  Object.defineProperty(video, 'currentTime', {
    configurable: true,
    get: () => (pending ?? proto.get!.call(video)),
    set: (t: number) => {
      pending = t
      clearTimeout(timer)
      timer = window.setTimeout(flush, ms)
    },
  })
  return () => {
    clearTimeout(timer)
    flush()
    delete (video as any).currentTime
  }
}

/** The element's actual position, bypassing a pending coalesced seek. */
export const realTime = (video: HTMLVideoElement): number =>
  Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'currentTime')!.get!.call(video)


/** Seek the element directly, past the coalescer (start positions right after loadedmetadata). */
export const rawSeek = (video: HTMLVideoElement, t: number) =>
  Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'currentTime')!.set!.call(video, t)
