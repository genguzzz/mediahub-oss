// 仪表盘: independent cards; each loads and fails on its own.
import { api, pref } from "../api.js";
import { h, section, embyPoster, empty, stepBar, bar } from "../ui.js";
import { sessionRow } from "./admin.js";

export function render(root) {
  const adult = pref.adult() ? "&adult=1" : "";
  const refresh = h("button.btn", { onclick: () => cards.forEach((c) => c.reload()) }, "刷新");
  root.append(h("div.head", h("h1.grow", "仪表盘"), refresh));

  const resume = section("继续观看", () => api(`/v1/emby/played?kind=resume&limit=20${adult}`), (r) =>
    r.items?.length ? h("div.row-scroll", r.items.map((it) => embyPoster(it, { progress: it.progress, href: `#/play/${it.id}` }))) : empty("没有看到一半的内容"));
  const latest = section("最新入库", () => api(`/v1/emby/latest?limit=24${adult}`), (r) =>
    r.items?.length ? h("div.row-scroll", r.items.map((it) => embyPoster(it))) : empty("没有新内容"));
  resume.style.gridColumn = latest.style.gridColumn = "1 / -1";

  const stats = section("媒体统计", () => api("/v1/stats", { timeoutMs: 30000 }), (s) => {
    if (s.ok === false && s.error) return h("div.err", s.error);
    const libs = (s.libraries || []).filter((l) => pref.adult() || !l.adult);
    const sum = (k) => libs.reduce((a, l) => a + (l[k] || 0), 0);
    const st = s.storage || {};
    return [
      h("div.stat", h("div", h("b", sum("movies")), "电影"), h("div", h("b", sum("series")), "剧集"), h("div", h("b", sum("episodes")), "集"), h("div", h("b", sum("new7d")), "7 天新增")),
      st.c115 ? h("div", { style: { marginTop: "10px" } }, h("div.small.muted", `115 已用 ${gb(st.c115.used)} / ${gb(st.c115.total)}`), bar(st.c115.total ? (st.c115.used / st.c115.total) * 100 : 0)) : null,
      st.nas ? h("div.small.muted", `NAS 可用 ${gb(st.nas.free)}`) : null,
      s.ingest?.done7d != null ? h("div.small.muted", `7 天完成入库 ${s.ingest.done7d} 个`) : null,
      (s.errors || []).length ? h("div.small.warn", s.errors.join("；")) : null,
      s.at ? h("div.small.muted", `统计于 ${new Date(s.at * 1000).toLocaleString()}${s.refreshing ? "，正在更新" : ""}`) : null,
    ];
  });

  const tasks = section("进行中任务", async () => {
    const [ov, pipe] = await Promise.allSettled([api("/v1/overview", { timeoutMs: 45000 }), api("/v1/pipeline?limit=40", { timeoutMs: 45000 })]);
    if (ov.status === "rejected" && pipe.status === "rejected") throw pipe.reason;
    return { ov: ov.value, pipe: pipe.value };
  }, ({ ov, pipe }) => {
    const p = ov?.pipeline;
    const running = (pipe?.tasks || []).filter((t) => !t.failed && t.status !== "done").slice(0, 5);
    return [
      p ? h("div.stat", h("div", h("b", p.downloading), "下载中"), h("div", h("b", p.waiting), "等待入库"), h("div", h("b.err", p.failed), "失败"), ov.subscriptions != null ? h("div", h("b", ov.subscriptions), "订阅") : null) : null,
      ov?.emby?.running?.length ? h("div.small.muted", "Emby：" + ov.emby.running.map((r) => `${r.name}${r.progress != null ? ` ${Math.round(r.progress)}%` : ""}`).join("，")) : null,
      running.length ? h("div.list", running.map((t) => h("a.li", { href: "#/tasks", style: { display: "block", color: "inherit" } },
        h("div.ellipsis", t.title || t.name, t.percent != null ? h("span.muted", ` ${Math.round(t.percent)}%`) : null), stepBar(t.steps)))) : h("div.muted.small", "没有进行中的任务"),
      (ov?.errors || []).length ? h("div.small.warn", ov.errors.join("；")) : null,
    ];
  }, h("a.small", { href: "#/tasks" }, "全部"));

  const playing = section("正在播放", () => api("/v1/embyadmin/sessions"), (r) =>
    r.sessions?.length ? h("div.list", r.sessions.map(sessionRow)) : empty("没有人在播放"));

  const health = section("健康摘要", () => api("/v1/health"), (r) => {
    if (!r.checks) return h("div.muted", r.error || "还没有检查结果");
    const by = { error: 0, warn: 0, info: 0 };
    for (const c of r.checks) if (c.count) by[c.severity] = (by[c.severity] || 0) + c.count;
    return [
      h("div.stat", h("div", h("b.err", by.error), "错误"), h("div", h("b.warn", by.warn), "警告"), h("div", h("b", by.info), "提示")),
      h("div.list", r.checks.filter((c) => c.count).slice(0, 5).map((c) => h("div.li", h("span.chip." + (c.severity === "error" ? "err" : c.severity === "warn" ? "warn" : "ok"), c.count), h("div.grow.ellipsis", c.title)))),
    ];
  }, h("a.small", { href: "#/health" }, "详情"));

  const cards = [resume, latest, tasks, playing, stats, health];
  root.append(h("div.grid", cards));
  const timer = setInterval(() => { if (!document.hidden) { tasks.reload(); playing.reload(); } }, 30000);
  return () => clearInterval(timer);
}

const gb = (n) => (n == null ? "" : `${(n / 1024 ** 3).toFixed(0)} GB`);
