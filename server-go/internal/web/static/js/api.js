// Backend client: Bearer token on every /v1 call; the mh_token cookie is only for <img>/<video>/<track> and /emby.

export class ApiError extends Error {
  constructor(message, status, code) { super(message); this.status = status; this.code = code; }
}

export const getToken = () => localStorage.getItem("mh_token") || "";

export function setToken(t) {
  if (t) {
    localStorage.setItem("mh_token", t);
    const secure = location.protocol === "https:" ? "; Secure" : "";
    document.cookie = `mh_token=${encodeURIComponent(t)}; path=/; max-age=31536000; SameSite=Strict${secure}`;
  } else {
    localStorage.removeItem("mh_token");
    document.cookie = "mh_token=; path=/; max-age=0; SameSite=Strict";
  }
}

export const pref = {
  adult: () => localStorage.getItem("mh_adult") === "1",
  setAdult: (on) => localStorage.setItem("mh_adult", on ? "1" : "0"),
  theme: () => localStorage.getItem("mh_theme") || "dark",
  setTheme: (t) => { localStorage.setItem("mh_theme", t); document.documentElement.dataset.theme = t; },
};

const rid = () => Math.random().toString(36).slice(2, 10);

let onUnauthorized = () => {};
export const setUnauthorizedHandler = (fn) => { onUnauthorized = fn; };

export async function api(path, opts = {}) {
  const token = getToken();
  if (!token) throw new ApiError("还没有设置访问令牌", 0);
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), opts.timeoutMs ?? 30000);
  if (opts.signal) opts.signal.addEventListener("abort", () => ctrl.abort(), { once: true });
  const hasBody = opts.body !== undefined;
  try {
    const res = await fetch(path, {
      method: opts.method ?? (hasBody ? "POST" : "GET"),
      headers: { authorization: `Bearer ${token}`, "x-request-id": rid(), ...(hasBody ? { "content-type": "application/json" } : {}) },
      body: hasBody ? JSON.stringify(opts.body) : undefined,
      signal: ctrl.signal,
    });
    const text = await res.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch { data = text; }
    if (!res.ok) {
      if (res.status === 401) { if (!opts.quiet401) onUnauthorized(); throw new ApiError("访问令牌不正确", 401); }
      const msg = (data && typeof data === "object" && data.error) ? String(data.error) : `服务器返回 ${res.status}`;
      throw new ApiError(msg, res.status, data && data.code);
    }
    return data;
  } catch (e) {
    if (e instanceof ApiError) throw e;
    if (e.name === "AbortError") throw new ApiError(opts.signal?.aborted ? "已取消" : "请求超时", 0);
    throw new ApiError("无法连接服务器", 0);
  } finally {
    clearTimeout(timer);
  }
}

export const post = (path, body = {}, opts = {}) => api(path, { ...opts, body });
export const errText = (e) => (e && e.message) || String(e);

// Server-sent events over fetch (Bearer header); onEvent gets each parsed `data:` JSON. Returns when the stream ends.
export async function sse(path, onEvent, signal) {
  const res = await fetch(path, { headers: { authorization: `Bearer ${getToken()}`, accept: "text/event-stream" }, signal });
  if (!res.ok) {
    const body = await res.json().catch(() => ({}));
    if (res.status === 401) onUnauthorized();
    throw new ApiError(body.error || `服务器返回 ${res.status}`, res.status);
  }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = "";
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buf += dec.decode(value, { stream: true });
    let i;
    while ((i = buf.indexOf("\n\n")) >= 0) {
      const chunk = buf.slice(0, i);
      buf = buf.slice(i + 2);
      const data = chunk.split("\n").filter((l) => l.startsWith("data:")).map((l) => l.slice(5).trimStart()).join("\n");
      if (!data) continue;
      try { onEvent(JSON.parse(data)); } catch { /* malformed event: skip */ }
    }
  }
}

// ---------- images ----------

export function embyImg(ref, w = 300, type = "Primary") {
  if (!ref || !ref.id) return null;
  return `/v1/img/emby/${encodeURIComponent(ref.id)}?type=${type}&w=${w}${ref.tag ? `&tag=${encodeURIComponent(ref.tag)}` : ""}`;
}

// TMDb paths from /v1 are either /v1/img/... (served here, cookie auth) or absolute URLs loaded directly.
export const imgUrl = (p) => (!p ? null : p);
export const isExternal = (u) => /^https?:\/\//.test(u || "");

// ---------- formatting ----------

export function fmtSize(n) {
  if (n == null || isNaN(n)) return "";
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  let v = Number(n);
  while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
  return `${v.toFixed(v >= 100 || i === 0 ? 0 : 1)} ${u[i]}`;
}

export function fmtTicks(t) {
  if (!t) return "";
  const s = Math.floor(t / 1e7);
  return fmtSecs(s);
}

export function fmtSecs(s) {
  s = Math.max(0, Math.floor(s));
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), x = s % 60;
  const p = (n) => String(n).padStart(2, "0");
  return h ? `${h}:${p(m)}:${p(x)}` : `${m}:${p(x)}`;
}

export function fmtDate(v) {
  if (v == null || v === "") return "";
  const d = typeof v === "number" ? new Date(v < 1e12 ? v * 1000 : v) : new Date(v);
  if (isNaN(d)) return String(v);
  const p = (n) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

export function fmtAgo(v) {
  if (!v) return "";
  const d = typeof v === "number" ? new Date(v < 1e12 ? v * 1000 : v) : new Date(v);
  const s = (Date.now() - d.getTime()) / 1000;
  if (isNaN(s)) return "";
  if (s < 60) return "刚刚";
  if (s < 3600) return `${Math.floor(s / 60)} 分钟前`;
  if (s < 86400) return `${Math.floor(s / 3600)} 小时前`;
  if (s < 86400 * 30) return `${Math.floor(s / 86400)} 天前`;
  return fmtDate(v).slice(0, 10);
}

export const epLabel = (it) => (it.season != null && it.episode != null ? `S${String(it.season).padStart(2, "0")}E${String(it.episode).padStart(2, "0")}` : "");
