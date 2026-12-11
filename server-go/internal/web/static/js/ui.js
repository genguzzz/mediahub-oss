// DOM helpers: h() builds elements (text is always set as text, never HTML), toasts, dialogs, cards.
import { embyImg, errText, isExternal } from "./api.js";

export function h(tag, attrs, ...kids) {
  const [name, ...cls] = tag.split(".");
  const el = document.createElement(name || "div");
  if (cls.length) el.className = cls.join(" ");
  if (attrs && (typeof attrs !== "object" || attrs instanceof Node || Array.isArray(attrs))) { kids.unshift(attrs); attrs = null; }
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on") && typeof v === "function") el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className += (el.className ? " " : "") + v;
    else if (k === "style" && typeof v === "object") Object.assign(el.style, v);
    else if (k === "value" || k === "checked" || k === "disabled" || k === "selected") el[k] = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  append(el, kids);
  return el;
}

function append(el, kids) {
  for (const k of kids.flat(Infinity)) {
    if (k == null || k === false || k === "") continue;
    el.append(k instanceof Node ? k : document.createTextNode(String(k)));
  }
}

export const clear = (el, ...kids) => { el.replaceChildren(); append(el, kids); return el; };

export function toast(msg, error = false) {
  const t = h("div.toast" + (error ? ".error" : ""), msg);
  document.getElementById("toasts").append(t);
  setTimeout(() => t.remove(), error ? 7000 : 3500);
}
export const toastError = (what, e) => toast(`${what}：${errText(e)}`, true);

// Modal dialog. Returns {el, body, foot, close}. onClose runs once.
export function dialog(title, { wide = false, onClose } = {}) {
  const body = h("div.db");
  const foot = h("div.df");
  const box = h("div.dialog" + (wide ? ".wide" : ""), h("div.dh", h("h2", { style: { margin: 0 } }, title), h("button.x", { onclick: () => close(), "aria-label": "关闭" }, "×")), body, foot);
  const mask = h("div.mask", { onclick: (e) => { if (e.target === mask) close(); } }, box);
  const onKey = (e) => { if (e.key === "Escape") close(); };
  let closed = false;
  function close() {
    if (closed) return;
    closed = true;
    mask.remove();
    document.removeEventListener("keydown", onKey);
    onClose?.();
  }
  document.addEventListener("keydown", onKey);
  mask.close = close; // the router closes open dialogs on navigation
  document.body.append(mask);
  return { el: box, body, foot, close };
}

// Confirm before a destructive or important action. Resolves true/false.
export function confirmBox(title, message, okLabel = "确定", danger = true) {
  return new Promise((resolve) => {
    let answered = false;
    const d = dialog(title, { onClose: () => { if (!answered) resolve(false); } });
    d.body.append(typeof message === "string" ? h("div", { style: { whiteSpace: "pre-wrap" } }, message) : message);
    d.foot.append(
      h("button.btn", { onclick: () => d.close() }, "取消"),
      h("button.btn" + (danger ? ".danger.solid" : ".primary"), { onclick: () => { answered = true; resolve(true); d.close(); } }, okLabel),
    );
  });
}

// Runs fn with the button disabled and a spinner; toasts the error.
export async function busy(btn, fn, failText = "操作未能完成") {
  const label = btn.textContent;
  btn.disabled = true;
  btn.replaceChildren(h("span.spin"), " ", label);
  try { return await fn(); } catch (e) { toastError(failText, e); return undefined; } finally { btn.disabled = false; btn.textContent = label; }
}

export const loading = (text = "正在加载…") => h("div.state", h("span.spin"), " ", text);
export const errorState = (e, retry) => h("div.state.error", `未能加载：${errText(e)}`, retry ? [" ", h("button.btn.sm", { onclick: retry }, "重试")] : null);
export const empty = (text = "没有内容") => h("div.state", text);

// Load async data into a container with loading / error states; render(data) returns nodes.
export async function into(el, load, render) {
  clear(el, loading());
  try {
    const data = await load();
    clear(el, render(data));
    return data;
  } catch (e) {
    clear(el, errorState(e, () => into(el, load, render)));
    return undefined;
  }
}

export function img(src, alt = "") {
  if (!src) return h("div.noimg", alt);
  const el = h("img", { src, alt, loading: "lazy", decoding: "async" });
  if (isExternal(src)) el.referrerPolicy = "no-referrer";
  el.addEventListener("error", () => el.replaceWith(h("div.noimg", alt)), { once: true });
  return el;
}

// Poster card. o: {src, title, sub, href|onclick, tag, tagR, lib, progress, wide}
export function poster(o) {
  const card = h("div.poster" + (o.wide ? ".wide" : ""), { onclick: o.onclick || (() => { location.hash = o.href; }), title: o.title },
    h("div.img", img(o.src, o.title),
      o.tag ? h("span.tag", o.tag) : null,
      o.lib ? h("span.tag.r.lib", "已入库") : o.tagR ? h("span.tag.r", o.tagR) : null,
      o.progress != null ? h("div.prog", h("i", { style: { width: `${Math.min(100, o.progress)}%` } })) : null),
    h("div.t.ellipsis", o.title),
    o.sub ? h("div.s.ellipsis", o.sub) : null);
  return card;
}

export function embyPoster(it, extra = {}) {
  const ep = it.type === "Episode";
  return poster({
    src: embyImg(it.image, 300),
    title: ep && it.series ? it.series : it.name,
    sub: ep ? `${it.season != null ? `S${it.season}E${it.episode ?? "?"} ` : ""}${it.name}` : it.year || "",
    href: `#/item/${it.type === "Episode" && it.seriesId ? it.seriesId : it.id}`,
    ...extra,
  });
}

export function mediaPoster(m, extra = {}) {
  return poster({
    src: m.poster, title: m.title, sub: [m.year, m.vote ? `★ ${Number(m.vote).toFixed(1)}` : ""].filter(Boolean).join(" · "),
    lib: !!m.library, href: m.tmdbid ? `#/media/${m.type}/${m.tmdbid}` : undefined,
    onclick: m.tmdbid ? undefined : () => resolveAndOpen(m), ...extra,
  });
}

async function resolveAndOpen(m) {
  const { api } = await import("./api.js");
  try {
    const r = await api(`/v1/media/resolve?title=${encodeURIComponent(m.title)}&year=${encodeURIComponent(m.year || "")}&type=${m.type}`);
    if (r && r.tmdbid) location.hash = `#/media/${r.type || m.type}/${r.tmdbid}`;
    else toast("未能在 TMDb 找到这部作品", true);
  } catch (e) { toastError("未能打开", e); }
}

export function tabs(items, current, hrefOf) {
  return h("div.tabs", items.map(([id, label]) => h("a" + (id === current ? ".on" : ""), { href: hrefOf(id) }, label)));
}

const STEP_STATE = { done: "已完成", active: "进行中", pending: "等待", error: "失败", skipped: "跳过" };
export function stepBar(steps) {
  if (!steps || !steps.length) return null;
  return h("div.steps", steps.map((s) => h("div.st." + (s.state || "pending"), { title: `${s.label}：${STEP_STATE[s.state] || s.state}${s.last ? `\n${s.last}` : ""}` }, h("i"), h("span", s.label))));
}

export const bar = (pct) => h("div.bar", h("i", { style: { width: `${Math.max(0, Math.min(100, pct || 0))}%` } }));

// A card section that loads on its own; failures stay inside the card.
export function section(title, load, render, actions) {
  const body = h("div");
  const card = h("div.card", h("h2", h("span", title), actions || null), body);
  let shown = false;
  const note = h("div.small.warn");
  const run = async () => {
    if (!shown) { shown = !!(await into(body, load, render)); return; }
    try { clear(body, render(await load())); note.remove(); } catch (e) { note.textContent = `刷新失败，当前显示上次数据：${errText(e)}`; card.append(note); }
  };
  run();
  card.reload = run;
  return card;
}

export function field(label, input) {
  return h("label", h("span", label), input);
}
