// 入库任务: /v1/pipeline (refreshed every 5 s while the tab is visible). A card opens its events, files and
// candidates; actions: 重试 (strm / buffer / offline), 取消, 删除, 换资源 (reselect).
import { api, post, fmtSize, fmtAgo, fmtDate, fmtSecs } from "../api.js";
import { h, clear, stepBar, bar, empty, loading, errorState, busy, toast, confirmBox, dialog, tabs } from "../ui.js";

const FILTERS = [["active", "进行中"], ["failed", "失败"], ["done", "已完成"], ["all", "全部"]];
const isDone = (t) => t.status === "done" && !t.failed;
const match = { active: (t) => !t.failed && !isDone(t), failed: (t) => t.failed, done: isDone, all: () => true };

export function render(root, parts, query) {
  const filter = query.get("f") || (query.get("hash") ? "all" : "active");
  const open = new Set(query.get("hash") ? [query.get("hash")] : []);
  const panels = new Map();
  const list = h("div", { style: { display: "grid", gap: "10px" } });
  const info = h("span.small.muted");
  const runBtn = h("button.btn", { onclick: () => busy(runBtn, async () => { await post("/v1/pipeline/run", {}); toast("已触发一次处理"); load(); }, "未能触发") }, "立即处理");
  root.append(h("div.head", h("h1.grow", "入库任务"), info, runBtn), tabs(FILTERS, filter, (f) => `#/tasks?f=${f}`), list);
  list.append(loading());
  let shown = false;

  async function load() {
    try {
      const r = await api("/v1/pipeline?limit=80", { timeoutMs: 45000 });
      const tasks = (r.tasks || []).filter(match[filter]);
      const adult = (r.adult || []).filter((a) => filter === "all" || (filter === "failed" ? a.failed : filter === "done" ? a.done && !a.failed : !a.done && !a.failed));
      info.textContent = `更新于 ${new Date().toLocaleTimeString()}`;
      clear(list, tasks.length || adult.length ? [tasks.map((t) => taskCard(t)), adult.map(adultCard)] : empty("没有任务"));
      shown = true;
    } catch (e) {
      if (!shown) clear(list, errorState(e, load));
      else info.textContent = `刷新失败，当前显示上次数据：${e.message}`;
    }
  }

  function taskCard(t) {
    const pct = t.percent != null ? Math.round(t.percent) : null;
    const head = h("div", { style: { display: "flex", gap: "10px", alignItems: "center", cursor: "pointer" }, onclick: () => toggle(t) },
      h("div.grow", { style: { minWidth: 0 } },
        h("div.ellipsis", h("b", t.title || t.name), t.year ? h("span.muted", ` (${t.year})`) : null, t.season != null ? h("span.muted", ` 第 ${t.season} 季`) : null,
          t.episodes?.length ? h("span.muted", ` 第 ${t.episodes.join(",")} 集`) : null),
        h("div.small.muted.ellipsis", [t.stage, t.source, t.size ? fmtSize(t.size) : "", t.rate ? `${fmtSize(t.rate)}/s` : "", t.eta ? `剩余 ${fmtSecs(t.eta)}` : "", `添加于 ${fmtAgo(t.added)}`].filter(Boolean).join(" · "))),
      t.failed ? h("span.chip.err", "失败") : isDone(t) ? h("span.chip.ok", "已完成") : pct != null ? h("span.chip", `${pct}%`) : h("span.chip", t.status));
    const card = h("div.card", head, stepBar(t.steps), pct != null && !isDone(t) ? bar(pct) : null,
      t.stalled ? h("div.small.warn", `下载停滞（${fmtAgo(t.stalled)}标记）${t.bufferAt ? `，${fmtDate(t.bufferAt)} 后改用 NAS 缓冲` : ""}`) : null);
    if (open.has(t.hash)) card.append(panel(t));
    return card;
  }

  function toggle(t) {
    if (open.has(t.hash)) open.delete(t.hash); else open.add(t.hash);
    load();
  }

  // Expanded part; kept across refreshes so loaded events/files stay.
  function panel(t) {
    let p = panels.get(t.hash);
    if (p) return p;
    const ev = h("div"), files = h("div"), cands = h("div");
    const retryMode = h("select", h("option", { value: "strm" }, "重新生成 strm"), h("option", { value: "buffer" }, "改用 NAS 缓冲"), h("option", { value: "offline" }, "重新提交 115 离线"));
    const retryBtn = h("button.btn.sm", { onclick: () => busy(retryBtn, async () => { const r = await post(`/v1/pipeline/${t.hash}/retry`, { mode: retryMode.value }); toast(r.ok === false ? `未能重试：${r.error || ""}` : "已重试", r.ok === false); load(); }, "未能重试") }, "重试");
    const cancelBtn = h("button.btn.sm.danger", { onclick: async () => {
      if (!(await confirmBox("取消任务", `取消「${t.title || t.name}」的下载？`, "取消任务"))) return;
      busy(cancelBtn, async () => { await post(`/v1/pipeline/${t.hash}/cancel`, {}, { timeoutMs: 65000 }); toast("已取消"); load(); }, "未能取消");
    } }, "取消");
    const delBtn = h("button.btn.sm.danger", { onclick: () => deleteTask(t, load) }, "删除");
    const loadEv = () => loadInto(ev, () => api(`/v1/pipeline/${t.hash}/events`), (r) => {
      const list = (r.events || []).slice(-80).reverse();
      return list.length ? h("pre.box", list.map((e) => `${fmtDate(e.at).slice(5)} [${e.step}] ${e.level === "info" ? "" : e.level + " "}${e.msg}`).join("\n")) : h("div.muted.small", "没有日志");
    });
    const loadFiles = () => loadInto(files, () => api(`/v1/pipeline/${t.hash}/files`, { timeoutMs: 45000 }), (r) => [
      r.error ? h("div.err.small", r.error) : null,
      r.note ? h("div.small.muted", r.note) : null,
      r.offline ? h("div.small", `115 离线：${r.offline.percent}%，${fmtSize(r.offline.size)}，${r.offline.peers} 个来源，${fmtSize(r.offline.rate)}/s`) : null,
      r.qb ? h("div.small", `qBittorrent：${r.qb.state}，做种 ${r.qb.seeds}/${r.qb.swarmSeeds}，${fmtSize(r.qb.rate)}/s`) : null,
      (r.files || []).length ? h("div.list", r.files.map((f) => h("div.li", h("div.grow.ellipsis.small", f.name), h("span.small.muted", fmtSize(f.size)), h("span.small", `${Math.round((f.progress || 0) * 100)}%`), f.uploaded ? h("span.chip.ok", "已上传") : null))) : null,
    ]);
    const candBtn = h("button.btn.sm", { onclick: () => loadInto(cands, () => api(`/v1/pipeline/${t.hash}/candidates`, { timeoutMs: 95000 }), (r) => candidates(t, r)) }, "查看其他资源");
    p = h("div", { style: { marginTop: "10px", borderTop: "1px solid var(--line)", paddingTop: "10px" } },
      h("div.actions", retryMode, retryBtn, candBtn, isDone(t) || t.failed ? null : cancelBtn, delBtn,
        h("button.btn.sm", { onclick: () => { loadEv(); loadFiles(); } }, "刷新详情")),
      t.dir ? h("div.small.muted.mono", { style: { marginTop: "6px" } }, t.dir) : null,
      h("h3", { style: { marginTop: "10px" } }, "文件"), files, h("h3", { style: { marginTop: "10px" } }, "日志"), ev, cands);
    panels.set(t.hash, p);
    loadEv();
    loadFiles();
    return p;
  }

  function candidates(t, r) {
    if (r.ok === false) return h("div.err", r.error || "未能读取");
    const list = r.results || [];
    if (!list.length) return empty("没有其他资源");
    return [h("h3", { style: { marginTop: "10px" } }, "其他资源"), h("div.tablewrap", h("table",
      h("thead", h("tr", h("th", "标题"), h("th", "大小"), h("th", "做种"), h("th", "评分"), h("th", ""))),
      h("tbody", list.map((c) => h("tr" + (c.blacklisted ? ".dim" : ""),
        h("td", c.recommended ? h("span.chip.ok", "推荐 ") : null, c.current ? h("span.chip", "当前 ") : null, c.title, c.blacklisted ? h("div.small.err", `已拉黑：${c.blacklisted}`) : null),
        h("td.num", fmtSize(c.size)), h("td.num", c.seeders), h("td.num", c.score ?? ""),
        h("td", c.current || c.blacklisted ? null : h("button.btn.sm", { onclick: (e) => reselect(e.currentTarget, t, c) }, "换成这个")))))))];
  }

  async function reselect(btn, t, c) {
    const d = await new Promise((resolve) => {
      let done = false;
      const dl = dialog("换资源", { onClose: () => { if (!done) resolve(null); } });
      const buf = h("input", { type: "checkbox" });
      dl.body.append(h("div", `取消并拉黑当前资源，改为下载：\n${c.title}`), h("label.check", { style: { marginTop: "10px" } }, buf, "直接用 NAS 缓冲下载"));
      dl.foot.append(h("button.btn", { onclick: () => dl.close() }, "取消"), h("button.btn.danger.solid", { onclick: () => { done = true; resolve({ buffer: buf.checked }); dl.close(); } }, "换资源"));
    });
    if (!d) return;
    busy(btn, async () => {
      const r = await post(`/v1/pipeline/${t.hash}/reselect`, { magnet: c.magnet, title: c.title, buffer: d.buffer }, { timeoutMs: 125000 });
      if (!r.ok) throw new Error(r.error || "原因不明");
      toast(r.warning ? `已换资源：${r.warning}` : "已换资源");
      load();
    }, "未能换资源");
  }

  load();
  const timer = setInterval(() => { if (!document.hidden) load(); }, 5000);
  return () => clearInterval(timer);
}

async function loadInto(el, fn, render) {
  clear(el, loading());
  try { clear(el, render(await fn())); } catch (e) { clear(el, errorState(e)); }
}

function deleteTask(t, after) {
  const d = dialog(`删除任务「${t.title || t.name}」`);
  d.body.append(h("div", "仅删除记录会保留已下载的文件；连同文件会删除 115 上的文件、strm 和缓冲。正在下载的任务会先停止。"));
  const go = (files) => async (e) => {
    const btn = e.currentTarget;
    await busy(btn, async () => {
      const r = await post(`/v1/pipeline/${t.hash}/delete`, { files }, { timeoutMs: 130000 });
      if (r.ok === false) throw new Error(r.error || "原因不明");
      toast("已删除");
      d.close();
      after();
    }, "未能删除");
  };
  d.foot.append(h("button.btn", { onclick: () => d.close() }, "取消"), h("button.btn.danger", { onclick: go(false) }, "仅删除记录"), h("button.btn.danger.solid", { onclick: go(true) }, "连同文件删除"));
}

function adultCard(a) {
  return h("div.card", h("div", { style: { display: "flex", gap: "10px" } }, h("div.grow.ellipsis", h("b", a.code || a.name), h("span.muted", ` ${a.name !== a.code ? a.name : ""}`)),
    a.failed ? h("span.chip.err", "失败") : a.done ? h("span.chip.ok", "已完成") : h("span.chip", a.percent != null ? `${Math.round(a.percent)}%` : a.stage)),
  stepBar(a.steps), h("div.small.muted", [a.stage, fmtAgo(a.at)].filter(Boolean).join(" · ")), a.error ? h("div.small.err", a.error) : null);
}
