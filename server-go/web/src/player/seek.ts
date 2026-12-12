/**
 * Seek coalescing on the media element itself. Every seek source (progress-bar drag, touch pan, arrow keys,
 * our own code) ends in a `currentTime` write; each write makes the browser abort the open Range request
 * and open a new one on the 115 CDN. A drag fires dozens of writes. Here writes within `ms` of each other
 * collapse into one: reads return the pending target so the UI follows the finger, and only the last
 * position reaches the network.
 *
 * `far` handles a target outside the buffer (return true when it did): the player reopens the source there
 * instead of seeking (see Player.vue reopen), so the browser closes its old connections first.
 */
export function coalesceSeeks(video: HTMLVideoElement, ms = 250, far?: (t: number) => boolean): () => void {
  const proto = Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'currentTime')!
  let pending: number | null = null
  let timer = 0
  const flush = () => {
    timer = 0
    if (pending == null) return
    const t = pending
    pending = null
    if (far && !buffered(video, t) && far(t)) return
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


/** Whether t is inside (or within 1 s of the end of) a buffered range: a seek there needs no new request. */
export function buffered(video: HTMLVideoElement, t: number) {
  const b = video.buffered
  for (let i = 0; i < b.length; i++) if (t >= b.start(i) - 0.5 && t <= b.end(i) - 1) return true
  return false
}

/** Seek the element directly, past the coalescer (start positions right after loadedmetadata). */
export const rawSeek = (video: HTMLVideoElement, t: number) =>
  Object.getOwnPropertyDescriptor(HTMLMediaElement.prototype, 'currentTime')!.set!.call(video, t)
