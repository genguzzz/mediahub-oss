// 资源搜索: SSE /v1/search/stream (smart: tmdbid/type/season; raw: kw + src repeated). Events: job → update
// (results only when they changed, tasks per source, more) → error. 加载更多 = POST /v1/search/stream/more {job}.
// Row → 入库 dialog: POST /v1/ingest dryRun first, then the real submit.
import { api, post, sse, pref, fmtSize, fmtAgo, errText } from "../api.js";
import { h, clear, dialog, busy, toast, loading, empty, field, img } from "../ui.js";

const TASK_STATE = { queued: "排队", running: "搜索中", more: "有下一页", end: "完成", error: "出错", timeout: "超时", cancelled: "已取消" };
const COLS = [
  ["title", "标题"], ["se", "季集"], ["res", "分辨率"], ["size", "大小"], ["seeders", "做种"], ["source", "来源"], ["score", "评分"], ["pubdate", "发布"],
];

export function render(root, parts, query) {
  const tmdbid = Number(query.get("tmdbid")) || null;
  const smart = !!tmdbid;
  const type = query.get("type") || "tv";
  const st = {
    job: null, data: null, tasks: [], busy: false, more: false, open: false, error: null, ctrl: null,
    sort: "", desc: true, group: "", source: "", hideExcluded: false, filter: "",
  };

  // ---- query form ----
  const seasonIn = h("input", { type: "number", min: 0, value: query.get("season") ?? "", placeholder: "季", style: { width: "80px" } });
  const kwIn = h("input", { type: "text", value: query.getAll("kw").join(" | "), placeholder: "关键词，多个用 | 分隔", style: { flex: 1, minWidth: "220px" } });
  const typeSel = h("select", h("option", { value: "tv", selected: type === "tv" }, "剧集"), h("option", { value: "movie", selected: type === "movie" }, "电影"));
  const srcBox = h("div.chips");
  let sources = [];
  const chosen = new Set(query.getAll("src").length ? query.getAll("src") : JSON.parse(localStorage.getItem("mh_sources") || "null") || []);
  const startBtn = h("button.btn.primary", { onclick: () => start(false) }, "开始搜索");
  const againBtn = h("button.btn", { onclick: () => start(true) }, "重新搜索");
  const stopBtn = h("button.btn", { onclick: () => stop() }, "停止");
  const title = query.get("title") || "";
  root.append(h("div.head", h("h1.grow", smart ? `搜索资源：${title || `TMDb ${tmdbid}`}` : "按关键词搜索资源"),
    smart ? [typeSel, type === "tv" ? seasonIn : null] : [kwIn, typeSel], startBtn, againBtn, stopBtn));
  if (!smart) {
    root.append(h("div.card", { style: { marginBottom: "12px" } }, h("div.small.muted", { style: { marginBottom: "6px" } }, "来源（点击切换）"), srcBox));
    api("/v1/sources").then((r) => {
      sources = (r.sources || []).filter((s) => pref.adult() || s.kind !== "adult");
      if (!chosen.size) sources.filter((s) => s.enabled).forEach((s) => chosen.add(s.id));
      drawSources();
    }).catch((e) => clear(srcBox, h("span.err", `未能读取来源：${errText(e)}`)));
  }
  function drawSources() {
    clear(srcBox, sources.map((s) => h("span.chip" + (chosen.has(s.id) ? ".on" : ""), { style: { cursor: "pointer" }, title: s.note || s.desc || "",
      onclick: () => { chosen.has(s.id) ? chosen.delete(s.id) : chosen.add(s.id); localStorage.setItem("mh_sources", JSON.stringify([...chosen])); drawSources(); } }, s.name)));
  }

  const status = h("div", { style: { margin: "6px 0 10px" } });
  const filters = h("div.actions", { style: { marginBottom: "10px", alignItems: "center" } });
  const table = h("div");
  const moreBtn = h("button.btn", { onclick: () => more() }, "加载更多");
  const foot = h("div.actions", { style: { justifyContent: "center", marginTop: "12px" } }, moreBtn);
  root.append(status, filters, table, foot);

  function start(force) {
    stop();
    const p = new URLSearchParams();
    if (smart) {
      p.set("mode", "smart"); p.set("tmdbid", String(tmdbid)); p.set("type", typeSel.value);
      if (typeSel.value === "tv" && seasonIn.value !== "") p.set("season", seasonIn.value);
    } else {
      const kws = kwIn.value.split("|").map((s) => s.trim()).filter(Boolean).slice(0, 4);
      if (!kws.length) return toast("请输入关键词", true);
      if (!chosen.size) return toast("请至少选择一个来源", true);
      p.set("mode", "raw"); p.set("type", typeSel.value);
      kws.forEach((k) => p.append("kw", k));
      [...chosen].forEach((s) => p.append("src", s));
    }
    if (force) p.set("force", "1");
    Object.assign(st, { job: null, data: null, tasks: [], busy: true, more: false, open: true, error: null, ctrl: new AbortController() });
    draw();
    const ctrl = st.ctrl;
    sse(`/v1/search/stream?${p}`, (ev) => {
      if (ctrl.signal.aborted) return;
      if (ev.type === "job") st.job = ev.job;
      else if (ev.type === "error") { st.error = ev.error || "搜索出错"; st.busy = false; }
      else if (ev.type === "update") {
        if (ev.results) st.data = ev;
        else if (st.data) st.data = { ...st.data, elapsed: ev.elapsed, error: ev.error ?? st.data.error };
        else if (!ev.busy && ev.error) st.error = ev.error;
        st.tasks = ev.tasks || st.tasks; st.busy = ev.busy; st.more = ev.more;
      }
      draw();
    }, ctrl.signal).catch((e) => { if (!ctrl.signal.aborted) st.error = errText(e); })
      .finally(() => { if (!ctrl.signal.aborted) { st.open = false; st.busy = false; st.more = false; draw(); } });
  }

  function stop() {
    if (st.ctrl) st.ctrl.abort();
    st.ctrl = null;
    st.open = false; st.busy = false; st.more = false;
    draw();
  }

  async function more() {
    if (!st.job || st.busy || !st.more || !st.open) return;
    st.busy = true; draw();
    try {
      const r = await post("/v1/search/stream/more", { job: st.job });
      if (!r.ok) { st.more = false; st.busy = false; st.error = r.error || "未能加载下一页"; }
      else if (!r.started) { st.more = false; st.busy = false; }
    } catch (e) { st.more = false; st.busy = false; st.error = `未能加载下一页：${errText(e)}`; }
    draw();
  }

  function draw() {
    startBtn.hidden = st.open;
    stopBtn.hidden = !st.open;
    againBtn.hidden = st.open || !st.data;
    moreBtn.hidden = !(st.open && st.more);
    moreBtn.disabled = st.busy;
    const d = st.data;
    const done = st.tasks.filter((t) => t.state !== "running" && t.state !== "queued").length;
    clear(status,
      st.open && st.busy ? [h("span.spin"), " "] : null,
      st.tasks.length ? h("span", `已完成 ${done}/${st.tasks.length} 个来源`) : st.open ? "正在开始搜索…" : null,
      d ? h("span.muted", `，共 ${d.results.length} 条${d.elapsed ? `，用时 ${Math.round(d.elapsed)} 秒` : ""}`) : null,
      d?.media ? h("div.small", `识别为：${d.media.title} (${d.media.year})${d.season != null ? ` 第 ${d.season} 季` : ""}${d.library?.have?.length ? `，库里已有 ${d.library.have.length} 集` : ""}`) : null,
      st.tasks.length ? h("div.chips", { style: { marginTop: "6px" } }, st.tasks.map((t) => h("span.chip" + (t.state === "error" || t.state === "timeout" ? ".err" : t.state === "end" || t.state === "more" ? ".ok" : ""),
        { title: t.error || `${t.pages} 页，原始 ${t.raw} 条，保留 ${t.kept} 条` }, `${t.name} ${TASK_STATE[t.state] || t.state}${t.kept ? ` ${t.kept}` : ""}`))) : null,
      d?.notice ? h("div.small.muted", d.notice) : null,
      st.error || d?.error ? h("div.err", st.error || d.error) : null);
    drawFilters();
    drawTable();
  }

  function drawFilters() {
    const d = st.data;
    if (!d) return clear(filters);
    const gSel = h("select", { onchange: () => { st.group = gSel.value; drawTable(); } }, h("option", { value: "" }, "全部制作组"), (d.groups || []).map(([g, n]) => h("option", { value: g, selected: g === st.group }, `${g || "未知"} (${n})`)));
    const sSel = h("select", { onchange: () => { st.source = sSel.value; drawTable(); } }, h("option", { value: "" }, "全部来源"), (d.sources || []).map(([s, n]) => h("option", { value: s, selected: s === st.source }, `${s} (${n})`)));
    const ex = h("input", { type: "checkbox", checked: st.hideExcluded, onchange: () => { st.hideExcluded = ex.checked; drawTable(); } });
    const txt = h("input", { type: "search", placeholder: "筛选标题", value: st.filter, oninput: () => { st.filter = txt.value; drawTable(); } });
    clear(filters, gSel, sSel, txt, h("label.check", ex, "隐藏被排除的"));
  }

  function drawTable() {
    const d = st.data;
    if (!d) return clear(table, st.open ? loading("正在搜索…") : empty(smart ? "点击开始搜索" : "输入关键词并选择来源，然后开始搜索"));
    let rows = d.results.slice();
    if (st.group) rows = rows.filter((r) => r.group === st.group);
    if (st.source) rows = rows.filter((r) => r.source === st.source);
    if (st.hideExcluded) rows = rows.filter((r) => !r.excluded);
    if (st.filter) { const f = st.filter.toLowerCase(); rows = rows.filter((r) => r.title.toLowerCase().includes(f)); }
    if (st.sort) {
      const k = st.sort, dir = st.desc ? -1 : 1;
      rows.sort((a, b) => {
        const x = a[k] ?? "", y = b[k] ?? "";
        return (typeof x === "number" && typeof y === "number" ? x - y : String(x).localeCompare(String(y))) * dir;
      });
    }
    if (!rows.length) return clear(table, empty(d.results.length ? "没有符合筛选的结果" : st.open ? "还没有结果" : "没有找到资源"));
    const head = h("tr", COLS.map(([k, l]) => h("th.sort", { onclick: () => { if (st.sort === k) st.desc = !st.desc; else { st.sort = k; st.desc = true; } drawTable(); } },
      l, st.sort === k ? (st.desc ? " ↓" : " ↑") : "")));
    const body = rows.slice(0, 500).map((r) => h("tr.click" + (r.excluded ? ".dim" : ""), { onclick: () => ingestDialog(r, d, { tmdbid, type: typeSel.value, season: seasonIn.value }) },
      h("td", { style: { minWidth: "320px" } },
        h("div", r.recommended ? h("span.chip.ok", { style: { marginRight: "6px" } }, "推荐") : null, r.title),
        h("div.chips", { style: { marginTop: "3px" } }, [r.group, r.codec, r.effect, ...(r.tags || [])].filter(Boolean).map((t) => h("span.chip", t)),
          r.have ? h("span.chip.warn", `已有 ${r.have} 集`) : null),
        r.excluded ? h("div.small.err", `排除：${r.excluded}`) : null,
        r.why?.length ? h("div.small.muted", { title: r.why.join("\n") }, r.why.slice(0, 3).join("；")) : null),
      h("td", r.se), h("td", r.res), h("td.num", fmtSize(r.size)), h("td.num", r.seeders), h("td", r.source || r.indexer),
      h("td.num", r.score != null ? Number(r.score).toFixed(0) : ""), h("td.small.muted", fmtAgo(r.pubdate))));
    clear(table, h("div.tablewrap", h("table", h("thead", head), h("tbody", body))), rows.length > 500 ? h("div.small.muted", `只显示前 500 条，共 ${rows.length} 条`) : null);
  }

  draw();
  let wait = null;
  if (smart || (query.getAll("kw").length && query.getAll("src").length)) start(false);
  else if (!smart && query.getAll("kw").length) {
    // keywords from the global search: wait for the sources list, then start
    wait = setInterval(() => { if (sources.length) { clearInterval(wait); start(false); } }, 200);
    setTimeout(() => clearInterval(wait), 10000);
  }
  return () => { clearInterval(wait); stop(); };
}

// 入库 dialog: pick the work (smart search knows it), dry run, then confirm.
function ingestDialog(r, data, ctx) {
  const d = dialog("入库", { wide: true });
  const media = data.media;
  const tmdbIn = h("input", { type: "number", value: media?.tmdbid ?? ctx.tmdbid ?? "" });
  const typeSel = h("select", h("option", { value: "tv" }, "剧集"), h("option", { value: "movie" }, "电影"));
  typeSel.value = media?.type || ctx.type || "tv";
  const seasonIn = h("input", { type: "number", min: 0, value: data.season ?? r.season ?? ctx.season ?? "" });
  const kindSel = h("select", h("option", { value: "media" }, "影视"), pref.adult() ? [h("option", { value: "av" }, "AV"), h("option", { value: "hentai" }, "里番")] : null);
  const workLabel = h("div.small.muted", media ? `作品：${media.title} (${media.year})` : "");
  const findIn = h("input", { type: "search", placeholder: "按片名查找作品" });
  const found = h("div");
  findIn.addEventListener("keydown", async (e) => {
    if (e.key !== "Enter" || !findIn.value.trim()) return;
    clear(found, loading("正在查找…"));
    try {
      const res = await api(`/v1/media/search?q=${encodeURIComponent(findIn.value.trim())}`);
      clear(found, h("div.list", (res.items || []).slice(0, 8).map((m) => h("div.li", { style: { cursor: "pointer" }, onclick: () => {
        tmdbIn.value = m.tmdbid; typeSel.value = m.type; workLabel.textContent = `作品：${m.title} (${m.year})`; clear(found);
      } }, h("div", { style: { width: "34px", flex: "none" } }, img(m.poster, "")), h("div.grow", `${m.title} (${m.year}) · ${m.type === "tv" ? "剧集" : "电影"}`)))));
    } catch (err) { clear(found, h("div.err", errText(err))); }
  });
  const result = h("div", { style: { marginTop: "12px" } });
  d.body.append(
    h("div", h("b", r.title)), h("div.small.muted", [fmtSize(r.size), `做种 ${r.seeders}`, r.source, r.se].filter(Boolean).join(" · ")),
    h("div.form", { style: { gridTemplateColumns: "repeat(auto-fill, minmax(160px, 1fr))", marginTop: "12px" } },
      field("类型", kindSel), field("TMDb 编号", tmdbIn), field("影视类型", typeSel), field("季", seasonIn)),
    workLabel, h("div", { style: { marginTop: "8px" } }, findIn), found, result);
  const body = (dryRun) => {
    const b = { kind: kindSel.value, magnet: r.magnet, title: r.title, type: typeSel.value, dryRun };
    if (tmdbIn.value) b.tmdbid = Number(tmdbIn.value);
    if (typeSel.value === "tv" && seasonIn.value !== "") b.season = Number(seasonIn.value);
    return b;
  };
  const planBtn = h("button.btn", {
    onclick: () => busy(planBtn, async () => {
      if (kindSel.value === "media" && !tmdbIn.value) throw new Error("影视入库需要先选定作品");
      clear(result, loading("正在生成入库计划…"));
      const res = await post("/v1/ingest", body(true), { timeoutMs: 95000 });
      clear(result, h("h3", res.ok ? "入库计划" : "未能入库"), planView(res));
      okBtn.disabled = !res.ok;
    }, "未能生成入库计划"),
  }, "预览入库");
  const okBtn = h("button.btn.primary", {
    disabled: true,
    onclick: () => busy(okBtn, async () => {
      const res = await post("/v1/ingest", body(false), { timeoutMs: 95000 });
      if (!res.ok) { clear(result, h("h3.err", "未能入库"), planView(res)); return; }
      toast("已提交入库，可在入库任务里查看进度");
      d.close();
    }, "未能入库"),
  }, "确认入库");
  d.foot.append(h("button.btn", { onclick: () => d.close() }, "取消"), planBtn, okBtn);
}

function planView(res) {
  const meta = res.meta && typeof res.meta === "object" ? Object.entries(res.meta) : [];
  return [
    res.error ? h("div.err", res.error) : null,
    res.dir ? h("div", "目标目录：", h("span.mono", res.dir)) : null,
    meta.length ? h("table", h("tbody", meta.map(([k, v]) => h("tr", h("td.muted", k), h("td.mono", typeof v === "object" ? JSON.stringify(v) : String(v)))))) : null,
    (res.warnings || []).map((w) => h("div.warn", w)),
  ];
}
