// Player: /v1/embyadmin/play/{id} (PlaybackInfo + resume) → direct stream through /emby (the gateway answers 302
// to the 115 CDN, the browser follows it) or Emby HLS transcoding via hls.js. Progress goes to
// /v1/embyadmin/playing as the app's Emby user.
import { api, post, getToken, fmtTicks, fmtSize, errText } from "../api.js";
import { h, clear, loading, errorState } from "../ui.js";

const TEXT_SUBS = new Set(["srt", "subrip", "ass", "ssa", "vtt", "webvtt", "mov_text", "text", "smi"]);
const DEVICE_ID = (() => {
  let d = localStorage.getItem("mh_device");
  if (!d) { d = "web-" + Math.random().toString(36).slice(2, 12); localStorage.setItem("mh_device", d); }
  return d;
})();

let hlsLoading = null;
function loadHls() {
  if (window.Hls) return Promise.resolve(window.Hls);
  hlsLoading ??= new Promise((resolve, reject) => {
    const s = document.createElement("script");
    s.src = "/web/vendor/hls.light.min.js";
    s.onload = () => resolve(window.Hls);
    s.onerror = () => { hlsLoading = null; reject(new Error("未能加载 hls.js")); };
    document.head.append(s);
  });
  return hlsLoading;
}

// Guess whether this browser plays the file as is.
function directLikely(video, src) {
  const streams = src.MediaStreams || [];
  const v = streams.find((s) => s.Type === "Video");
  const a = streams.find((s) => s.Type === "Audio");
  const cont = String(src.Container || "").toLowerCase();
  const mime = cont.includes("webm") ? "video/webm" : cont.includes("mp4") || cont.includes("mov") || cont.includes("m4v") ? "video/mp4" : null;
  if (!mime) return false; // mkv, avi, ts, strm of those: transcoding is the safe default
  const vc = { h264: "avc1.640028", hevc: "hvc1.1.6.L120.90", h265: "hvc1.1.6.L120.90", av1: "av01.0.08M.08", vp9: "vp09.00.40.08" }[String(v?.Codec || "").toLowerCase()];
  const ac = { aac: "mp4a.40.2", mp3: "mp4a.69", opus: "opus", flac: "flac", ac3: "ac-3", eac3: "ec-3" }[String(a?.Codec || "").toLowerCase()];
  if (v && !vc) return false;
  const codecs = [vc, a ? ac || "unknown" : null].filter(Boolean).join(", ");
  return video.canPlayType(`${mime}; codecs="${codecs}"`) !== "";
}

export async function render(root, parts) {
  const id = parts[1];
  root.append(loading("正在读取播放信息…"));
  let info;
  try {
    info = await api(`/v1/embyadmin/play/${encodeURIComponent(id)}`, { timeoutMs: 45000 });
  } catch (e) {
    clear(root, errorState(e));
    return;
  }
  const it = info.item;
  const sources = info.sources || [];
  if (!sources.length) { clear(root, errorState(new Error("Emby 没有返回可播放的文件"))); return; }

  const video = h("video", { controls: true, playsinline: true, preload: "metadata" });
  const status = h("div.small.muted");
  const notice = h("div");
  let src = sources[0];
  let mode = "direct";
  let offset = 0; // seconds: HLS starts at StartTimeTicks, so currentTime is relative to it
  let hls = null;
  let started = false;
  let reportTimer = null;
  let playSession = info.playSession || "";
  const pos = () => offset + (video.currentTime || 0);
  const ticks = () => Math.round(pos() * 1e7);

  const report = (event, extra = {}) => {
    if (!info.report) return;
    const body = { event, itemId: it.id, mediaSourceId: src.Id, positionTicks: ticks(), paused: video.paused, playSession, ...extra };
    if (event === "stop") {
      fetch("/v1/embyadmin/playing", { method: "POST", keepalive: true, headers: { authorization: `Bearer ${getToken()}`, "content-type": "application/json" }, body: JSON.stringify(body) }).catch(() => {});
      return;
    }
    post("/v1/embyadmin/playing", body).catch((e) => console.warn("progress report failed", errText(e)));
  };

  function teardown() {
    if (started) report("stop");
    started = false;
    clearInterval(reportTimer);
    if (hls) { hls.destroy(); hls = null; }
    if (mode === "hls") fetch(`/emby/Videos/ActiveEncodings?DeviceId=${DEVICE_ID}&PlaySessionId=${encodeURIComponent(playSession)}`, { method: "DELETE", keepalive: true }).catch(() => {});
    video.removeAttribute("src");
    video.querySelectorAll("track").forEach((t) => t.remove());
    video.load();
  }

  function addSubs(startTicks) {
    const subs = (src.MediaStreams || []).filter((s) => s.Type === "Subtitle" && TEXT_SUBS.has(String(s.Codec || "").toLowerCase()));
    subs.forEach((s) => {
      const at = startTicks ? `/${startTicks}` : "";
      video.append(h("track", { kind: "subtitles", label: s.DisplayTitle || s.Title || s.Language || `字幕 ${s.Index}`, srclang: s.Language || "und",
        src: `/emby/Videos/${it.id}/${src.Id}/Subtitles/${s.Index}${at}/Stream.vtt`, default: s.Index === src.DefaultSubtitleStreamIndex }));
    });
    return subs.length;
  }

  async function start(m, at) {
    teardown();
    mode = m;
    const startAt = at ?? 0;
    clear(notice);
    if (m === "direct") {
      offset = 0;
      video.src = `/emby/Videos/${it.id}/stream?static=true&MediaSourceId=${encodeURIComponent(src.Id)}`;
      addSubs(0);
      video.addEventListener("loadedmetadata", () => { if (startAt > 0) video.currentTime = startAt; }, { once: true });
    } else {
      offset = startAt;
      const startTicks = Math.round(startAt * 1e7);
      playSession = playSession || `web${Date.now()}`;
      const q = new URLSearchParams({ MediaSourceId: src.Id, PlaySessionId: playSession, DeviceId: DEVICE_ID, VideoCodec: "h264", AudioCodec: "aac,mp3",
        MaxStreamingBitrate: "20000000", VideoBitrate: "16000000", AudioBitrate: "192000", TranscodingMaxAudioChannels: "2", SegmentContainer: "ts",
        MinSegments: "1", BreakOnNonKeyFrames: "True", StartTimeTicks: String(startTicks) });
      const url = `/emby/Videos/${it.id}/master.m3u8?${q}`;
      addSubs(startTicks);
      if (video.canPlayType("application/vnd.apple.mpegurl")) {
        video.src = url;
      } else {
        let Hls;
        try { Hls = await loadHls(); } catch (e) { notice.append(h("div.err", errText(e))); return; }
        if (!Hls.isSupported()) { notice.append(h("div.err", "这个浏览器不支持 HLS 播放")); return; }
        hls = new Hls({ xhrSetup: (xhr) => { xhr.withCredentials = true; } });
        hls.on(Hls.Events.ERROR, (_, d) => { if (d.fatal) { notice.replaceChildren(h("div.err", `转码播放出错：${d.details}`)); hls?.destroy(); hls = null; } });
        hls.loadSource(url);
        hls.attachMedia(video);
      }
    }
    status.textContent = describe();
    video.play().catch(() => { /* autoplay blocked: the user presses play */ });
  }

  const describe = () => {
    const v = (src.MediaStreams || []).find((s) => s.Type === "Video");
    const a = (src.MediaStreams || []).find((s) => s.Type === "Audio");
    return [mode === "direct" ? "直接播放" : "转码播放", src.Container, v && `${v.Codec} ${v.Width || ""}x${v.Height || ""}`, a && `${a.Codec} ${a.Channels || ""}ch`, src.Size && fmtSize(src.Size)].filter(Boolean).join(" · ");
  };

  const offerTranscode = (why, tryDirect) => {
    clear(notice, h("div.card", { style: { marginTop: "10px" } }, h("div", why), h("div.actions", { style: { marginTop: "8px" } },
      h("button.btn.primary", { onclick: () => start("hls", pos() || resumeAt()) }, "转码播放"),
      tryDirect ? h("button.btn", { onclick: () => start("direct", pos() || resumeAt()) }, "尝试直接播放") : null)));
  };
  let resumeChoice = null;
  const resumeAt = () => resumeChoice ?? 0;

  video.addEventListener("error", () => {
    if (!video.getAttribute("src") && !hls) return;
    if (mode === "direct") offerTranscode("这个浏览器无法直接播放该文件（常见于 MKV 或 HEVC）。可以让 Emby 转码后播放。", false);
  });
  video.addEventListener("playing", () => {
    if (!started) { started = true; report("start"); clearInterval(reportTimer); reportTimer = setInterval(() => { if (!video.paused) report("progress"); }, 10000); }
  });
  video.addEventListener("pause", () => { if (started) report("progress"); });
  video.addEventListener("ended", () => { report("stop"); started = false; clearInterval(reportTimer); });

  const onKey = (e) => {
    if (e.target instanceof HTMLInputElement || e.target instanceof HTMLSelectElement) return;
    if (e.key === " ") { e.preventDefault(); video.paused ? video.play() : video.pause(); }
    else if (e.key === "ArrowLeft") video.currentTime = Math.max(0, video.currentTime - 10);
    else if (e.key === "ArrowRight") video.currentTime = video.currentTime + 10;
    else if (e.key === "f" || e.key === "F") document.fullscreenElement ? document.exitFullscreen() : video.requestFullscreen?.();
    else if (e.key === "m" || e.key === "M") video.muted = !video.muted;
  };
  document.addEventListener("keydown", onKey);
  const onHide = () => { if (started) report("stop"); };
  window.addEventListener("pagehide", onHide);

  const title = it.type === "Episode" ? `${it.series} S${it.season ?? "?"}E${it.episode ?? "?"} ${it.name}` : `${it.name}${it.year ? ` (${it.year})` : ""}`;
  const srcSel = sources.length > 1 ? h("select", { onchange: () => { src = sources[Number(srcSel.value)]; start(mode, pos()); } },
    sources.map((s, i) => h("option", { value: i }, s.Name || `版本 ${i + 1}`))) : null;
  const nextBtn = h("span");
  clear(root,
    h("div.head", h("button.btn", { onclick: () => history.back() }, "返回"), h("h1.grow.ellipsis", title), srcSel,
      h("button.btn", { onclick: () => start(mode === "direct" ? "hls" : "direct", pos()) }, "切换直接/转码"), nextBtn),
    h("div.player", video), status, notice,
    !info.report ? h("div.small.muted", "服务端未登录 Emby 用户，不记录播放进度。") : null,
    h("div.small.muted", "快捷键：空格 播放/暂停 · ←/→ 10 秒 · F 全屏 · M 静音"));

  const resume = (info.position || 0) / 1e7;
  const likely = directLikely(video, src);
  const begin = (at) => {
    resumeChoice = at;
    if (likely) start("direct", at);
    else offerTranscode(`该文件（${src.Container || "未知格式"}）浏览器多半不能直接播放，建议转码播放。`, true);
  };
  if (resume > 30) {
    notice.append(h("div.card", { style: { marginTop: "10px" } }, `上次看到 ${fmtTicks(info.position)}`, " ",
      h("button.btn.sm.primary", { onclick: () => begin(resume) }, "继续播放"), " ",
      h("button.btn.sm", { onclick: () => begin(0) }, "从头播放")));
  } else begin(0);

  if (it.type === "Episode" && it.seriesId) {
    api(`/v1/emby/item/${it.seriesId}`).then((r) => {
      const eps = (r.seasons || []).flatMap((s) => s.episodes);
      const i = eps.findIndex((e) => e.id === it.id);
      if (i >= 0 && eps[i + 1]) nextBtn.replaceWith(h("a.btn", { href: `#/play/${eps[i + 1].id}` }, "下一集"));
    }).catch(() => {});
  }

  return () => {
    teardown();
    document.removeEventListener("keydown", onKey);
    window.removeEventListener("pagehide", onHide);
  };
}

