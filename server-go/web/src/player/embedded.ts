import { getToken, post } from '../api'
import { apiUrl } from '../native'

/**
 * An embedded (in-file) subtitle track, read by the server (internal/web/subs.go) from where the player is:
 * GET /v1/remux/sub/{id} answers the ASS header, every event read so far, then new events as they are read,
 * and ends when the track is complete. A seek tells the server where the player went (POST …/at), so the
 * reading moves there when that part hasn't been read. Times are film time.
 */
export interface EmbeddedHandlers {
  header(text: string): void
  lines(lines: string[]): void
  error(message: string): void
}

export interface Embedded { at(t: number): void; close(): void }

export function openEmbedded(itemId: string, sourceId: string, index: number, t: number, h: EmbeddedHandlers): Embedded {
  const q = (extra: Record<string, string> = {}) => new URLSearchParams({ source: sourceId, index: String(index), ...extra })
  const ctrl = new AbortController()
  let open = true
  void (async () => {
    try {
      const token = getToken()
      const res = await fetch(apiUrl(`/v1/remux/sub/${encodeURIComponent(itemId)}?${q({ t: t.toFixed(1) })}`), {
        credentials: 'same-origin', headers: token ? { authorization: `Bearer ${token}` } : {}, signal: ctrl.signal,
      })
      if (!res.ok) {
        const body = await res.json().catch(() => ({}))
        throw new Error(body.error || `服务器返回 ${res.status}`)
      }
      const reader = res.body!.getReader()
      const dec = new TextDecoder()
      let buf = '', head = '', inHead = true, events = false
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        buf += dec.decode(value, { stream: true })
        const cut = buf.lastIndexOf('\n')
        if (cut < 0) continue
        const rows = buf.slice(0, cut).split('\n')
        buf = buf.slice(cut + 1)
        const out: string[] = []
        for (const row of rows) {
          if (inHead) {
            head += row + '\n'
            if (row === '[Events]') events = true
            else if (events && row.startsWith('Format:')) { inHead = false; h.header(head) }
          } else if (row.startsWith('Dialogue:')) out.push(row)
          else if (row.startsWith('; error: ')) throw new Error(row.slice(9))
        }
        if (out.length) h.lines(out)
      }
      if (inHead) throw new Error('服务器没有返回字幕')
    } catch (e: any) {
      if (ctrl.signal.aborted) return
      console.warn('embedded subtitle', itemId, index, e)
      h.error(e?.message || String(e))
    } finally { open = false }
  })()
  return {
    at(t: number) {
      if (!open) return
      post(`/v1/remux/sub/${encodeURIComponent(itemId)}/at?${q({ t: t.toFixed(1) })}`).catch(e => console.warn('embedded subtitle seek report failed', e))
    },
    close() { open = false; ctrl.abort() },
  }
}
