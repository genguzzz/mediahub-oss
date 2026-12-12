/**
 * What this browser can play natively, and the Emby HLS request when it can't.
 *
 * Direct play is the default: the <video> element follows the gateway's 307 once and then reads the 115
 * CDN itself (Range requests, no server in the path). HLS makes Emby's ffmpeg read the whole file from 115
 * and restart on far seeks, so it is used only when needed, and as narrowly as possible:
 *   - audio the browser can't decode (AC3/EAC3/DTS/TrueHD…) or a non-default audio track → copy video,
 *     transcode audio only;
 *   - video it can't decode, or an image subtitle (PGS/DVD) to burn in → full transcode to H.264.
 */
export interface Stream { Type: string; Index: number; Codec?: string; Language?: string; DisplayTitle?: string; Title?: string; IsDefault?: boolean; IsExternal?: boolean; DeliveryUrl?: string; Width?: number; Height?: number; Channels?: number; VideoRange?: string; ExtendedVideoSubType?: string }
export interface Source { Id: string; Name?: string; Container?: string; Size?: number; MediaStreams?: Stream[]; DefaultAudioStreamIndex?: number; DefaultSubtitleStreamIndex?: number; RunTimeTicks?: number }

// remux: the picture plays as is, the server converts only the audio (/v1/remux); hls: Emby re-encodes the picture.
export type Route = { kind: 'direct' } | { kind: 'remux'; audioIndex?: number; why: string; split?: boolean } | { kind: 'hls'; videoCopy: boolean; audioIndex?: number; burnSub?: number; why: string }

const CONTAINER: Record<string, string> = { mkv: 'video/x-matroska', matroska: 'video/x-matroska', webm: 'video/webm', mp4: 'video/mp4', m4v: 'video/mp4', mov: 'video/mp4' }
const VIDEO: Record<string, string> = { h264: 'avc1.640028', avc: 'avc1.640028', hevc: 'hvc1.1.6.L120.90', h265: 'hvc1.1.6.L120.90', av1: 'av01.0.08M.08', vp9: 'vp09.00.40.08', vp8: 'vp8' }
const AUDIO: Record<string, string> = { aac: 'audio/mp4; codecs="mp4a.40.2"', mp3: 'audio/mpeg', flac: 'audio/flac', opus: 'audio/webm; codecs="opus"', vorbis: 'audio/webm; codecs="vorbis"', alac: 'audio/mp4; codecs="alac"', ac3: 'audio/mp4; codecs="ac-3"', eac3: 'audio/mp4; codecs="ec-3"', pcm_s16le: 'audio/wav', pcm_s24le: 'audio/wav' }
export const TEXT_SUBS = new Set(['ass', 'ssa', 'srt', 'subrip', 'vtt', 'webvtt', 'mov_text', 'text', 'smi'])

const probe = document.createElement('video')
const can = (type: string) => probe.canPlayType(type) !== ''
const lc = (s?: string) => String(s || '').toLowerCase()

export const streams = (s: Source, type: string) => (s.MediaStreams || []).filter(m => m.Type === type)
export const defaultAudio = (s: Source) => {
  const a = streams(s, 'Audio')
  return a.find(m => m.Index === s.DefaultAudioStreamIndex) || a.find(m => m.IsDefault) || a[0]
}

export function videoOk(s: Source) {
  const v = streams(s, 'Video')[0]
  // Not probed yet (a .strm Emby hasn't read, container "strm", no streams): try the file itself; if the
  // browser can't play it the error card offers Emby transcoding.
  if (!v) return true
  const box = CONTAINER[lc(s.Container).split(',')[0]]
  if (!box || !can(box)) return false
  const codec = VIDEO[lc(v.Codec)]
  return !!codec && can(`${box === 'video/x-matroska' ? 'video/mp4' : box}; codecs="${codec}"`)
}
/** Dolby Vision profile 5 has no HDR10 or SDR base layer: its colours are in Dolby's own IPT encoding, which a
 *  browser decodes as ordinary HEVC and shows green and purple. Emby's transcode here only scales (no Dolby Vision
 *  reshaping or tone mapping), and doing it ourselves needs a GPU, so the player plays it and says so. */
export const dolbyVisionOnly = (s: Source) => /^DoviProfile5/i.test(streams(s, 'Video')[0]?.ExtendedVideoSubType || '')
export const audioOk = (a?: Stream) => !a || (!!AUDIO[lc(a.Codec)] && can(AUDIO[lc(a.Codec)]))

/**
 * A badly interleaved file: the audio for a moment sits far from its video in the file (an MP4 seen with the audio
 * 175 MB behind). A browser reads the file in order, so to play one second it downloads minutes ahead and stalls
 * with a spinner while data keeps arriving. Emby does not report it; the player spots it while playing (see
 * Player.vue) and remembers the file here, so the next play goes straight to the server, which reads the video and
 * the audio apart and plays them as one stream (remux split).
 */
const SPLIT_KEY = 'mh.interleaved'
function splitSet(): string[] { try { return JSON.parse(localStorage.getItem(SPLIT_KEY) || '[]') } catch { return [] } }
export const badlyInterleaved = (s: Source) => splitSet().includes(s.Id)
export function markInterleaved(s: Source) {
  const l = splitSet().filter(x => x !== s.Id)
  l.push(s.Id)
  localStorage.setItem(SPLIT_KEY, JSON.stringify(l.slice(-200)))
}
export const SPLIT_WHY = '文件的声音和画面在文件里相距很远'

/** The route for this source, audio track and burned-in subtitle (image subtitles only). */
export function route(s: Source, audioIndex?: number, burnSub?: number): Route {
  const def = defaultAudio(s)
  const audio = audioIndex == null ? def : streams(s, 'Audio').find(m => m.Index === audioIndex)
  const vOk = videoOk(s)
  if (burnSub != null) return { kind: 'hls', videoCopy: false, audioIndex: audio?.Index, burnSub, why: '图形字幕需合成到画面' }
  if (!vOk) return { kind: 'hls', videoCopy: false, audioIndex: audio?.Index, why: '浏览器不支持该视频格式' }
  const split = badlyInterleaved(s)
  if (!audioOk(audio)) return { kind: 'remux', audioIndex: audio?.Index, why: `浏览器不支持 ${audio?.Codec?.toUpperCase()} 音频`, split }
  if (split) return { kind: 'remux', audioIndex: audio?.Index, why: SPLIT_WHY, split }
  if (audio && def && audio.Index !== def.Index) return { kind: 'remux', audioIndex: audio.Index, why: '所选音轨需要转换' }
  return { kind: 'direct' }
}

/** Emby master playlist for an HLS route. fMP4 segments: HEVC copy works in hls.js and Safari. */
export function hlsPath(itemId: string, s: Source, r: Extract<Route, { kind: 'hls' }>, session: string, device: string) {
  const v = lc(streams(s, 'Video')[0]?.Codec)
  const q = new URLSearchParams({
    MediaSourceId: s.Id, PlaySessionId: session, DeviceId: device,
    VideoCodec: r.videoCopy ? `${v === 'h265' ? 'hevc' : v},h264` : 'h264', AllowVideoStreamCopy: String(r.videoCopy),
    AudioCodec: 'aac', AllowAudioStreamCopy: 'false', TranscodingMaxAudioChannels: '2', AudioBitrate: '256000',
    SegmentContainer: 'mp4', MaxStreamingBitrate: '200000000', BreakOnNonKeyFrames: 'True',
  })
  // re-encoding: 1080p at most, so a 4K source transcodes fast enough on a CPU
  if (!r.videoCopy) { q.set('VideoBitrate', '16000000'); q.set('MaxHeight', '1080') }
  if (r.audioIndex != null) q.set('AudioStreamIndex', String(r.audioIndex))
  if (r.burnSub != null) { q.set('SubtitleStreamIndex', String(r.burnSub)); q.set('SubtitleMethod', 'Encode') }
  return `/emby/Videos/${itemId}/master.m3u8?${q}`
}

export function streamLabel(m: Stream) {
  return m.DisplayTitle || m.Title || [m.Language, m.Codec?.toUpperCase()].filter(Boolean).join(' ') || `#${m.Index}`
}
