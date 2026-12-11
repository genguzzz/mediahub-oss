// Emby 管理 (/v1/embyadmin/...): 概览 (server, sessions, activity) / 媒体库 / 用户 / 计划任务 / 日志.
import { api, post, embyImg, fmtTicks, fmtDate, fmtAgo } from "../api.js";
import { h, clear, into, section, tabs, empty, busy, toast, confirmBox, dialog, loading, errorState, img, bar } from "../ui.js";

const TABS = [["overview", "概览"], ["libraries", "媒体库"], ["users", "用户"], ["tasks", "计划任务"], ["log", "日志"]];

export function render(root, parts) {
  const tab = parts[1] || "overview";
  root.append(h("div.head", h("h1.grow", "Emby 管理")), tabs(TABS, tab, (t) => `#/admin/${t}`));
  const body = h("div");
  root.append(body);
  return ({ overview, libraries, users, tasks, log }[tab] || overview)(body);
}

export function sessionRow(s) {
  const it = s.item || {};
  const pct = it.runtime ? (100 * (s.position || 0)) / it.runtime : null;
  const tr = s.transcode;
  const what = it.type === "Episode" ? `${it.series} S${it.season ?? "?"}E${it.episode ?? "?"} ${it.name}` : it.name;
  return h("div.li",
    h("div", { style: { width: "46px", flex: "none", aspectRatio: "2/3", borderRadius: "6px", overflow: "hidden", background: "var(--panel2)" } }, img(embyImg(it.image, 120), "")),
    h("div.grow",
      h("div.ellipsis", what),
      h("div.small.muted", [s.user, s.client, s.device, s.paused ? "已暂停" : "播放中", it.runtime ? `${fmtTicks(s.position)} / ${fmtTicks(it.runtime)}` : ""].filter(Boolean).join(" · ")),
      h("div.small.muted", tr ? `转码：${tr.video || "?"}/${tr.audio || "?"}${tr.videoDirect ? "（视频直通）" : ""}${tr.reasons?.length ? `，原因 ${tr.reasons.join("、")}` : ""}` : s.method === "DirectPlay" || s.method === "DirectStream" || !s.method ? "直接播放" : s.method),
      pct != null ? bar(pct) : null));
}

function overview(body) {
  const info = section("服务器", () => api("/v1/embyadmin/info"), (r) => [
    h("div", h("b", r.ServerName), ` · Emby ${r.Version}`),
    h("div.small.muted", r.OperatingSystemDisplayName),
    r.HasPendingRestart ? h("div.warn.small", "需要重启 Emby") : null,
    r.HasUpdateAvailable ? h("div.small", "有可用更新") : null,
    h("div.small.muted", r.userConfigured ? "服务端已登录 Emby 用户（播放进度会记录）" : "服务端未登录 Emby 用户（不记录播放进度）"),
  ]);
  const sessions = section("正在播放", () => api("/v1/embyadmin/sessions"), (r) => (r.sessions?.length ? h("div.list", r.sessions.map(sessionRow)) : empty("没有人在播放")));
  const running = section("运行中的任务", () => api("/v1/embyadmin/tasks"), (r) => {
    const list = (r.tasks || []).filter((t) => t.state !== "Idle");
    return list.length ? h("div.list", list.map((t) => h("div.li", h("div.grow", h("div", t.name), bar(t.progress)), h("span.small", t.progress != null ? `${Math.round(t.progress)}%` : t.state)))) : empty("没有运行中的任务");
  });
  const act = section("最近活动", () => api("/v1/embyadmin/activity?limit=15"), (r) => activityList(r.items));
  act.style.gridColumn = "1 / -1";
  body.append(h("div.grid", info, sessions, running, act));
  const timer = setInterval(() => { if (!document.hidden) { sessions.reload(); running.reload(); } }, 10000);
  return () => clearInterval(timer);
}

function activityList(items) {
  if (!items?.length) return empty("没有记录");
  return h("div.list", items.map((e) => h("div.li",
    h("span.chip" + (e.severity === "Error" ? ".err" : e.severity === "Warn" ? ".warn" : ""), e.severity === "Error" ? "错误" : e.severity === "Warn" ? "警告" : "信息"),
    h("div.grow", h("div", e.name), e.overview ? h("div.small.muted", e.overview) : null),
    h("span.small.muted", { title: fmtDate(e.date) }, fmtAgo(e.date)))));
}

function libraries(body) {
  const list = h("div");
  const scanAll = h("button.btn.primary", { onclick: () => busy(scanAll, async () => { await post("/v1/embyadmin/libraries/scan", {}); toast("已开始扫描全部媒体库"); load(); }, "未能扫描") }, "扫描全部媒体库");
  body.append(h("div.actions", { style: { marginBottom: "12px" } }, scanAll), list);
  const load = () => into(list, () => api("/v1/embyadmin/libraries", { timeoutMs: 60000 }), (r) => (r.libraries?.length ? h("div.grid", r.libraries.map((l) => {
    const scan = h("button.btn.sm", { onclick: () => busy(scan, async () => { await post("/v1/embyadmin/libraries/scan", { id: l.id }); toast(`已开始扫描「${l.name}」`); }, "未能扫描") }, "扫描");
    return h("div.card",
      h("h2", h("span", l.name), h("span.chip", typeName(l.type))),
      h("div.stat", l.movies ? h("div", h("b", l.movies), "电影") : null, l.series ? h("div", h("b", l.series), "剧集") : null, l.episodes ? h("div", h("b", l.episodes), "集") : null),
      l.refreshProgress != null ? [h("div.small", `正在扫描 ${Math.round(l.refreshProgress)}%`), bar(l.refreshProgress)] : null,
      h("div.small.muted.mono", { style: { margin: "8px 0" } }, (l.paths || []).join("\n")),
      h("div.actions", scan,
        h("button.btn.sm", { onclick: () => import("../embytools.js").then((m) => m.refreshDialog({ id: l.id, name: l.name })) }, "刷新元数据"),
        h("a.btn.sm", { href: `#/library/${l.id}` }, "浏览")));
  })) : empty("没有媒体库")));
  load();
}

const typeName = (t) => ({ movies: "电影", tvshows: "剧集", music: "音乐", homevideos: "视频", boxsets: "合集", mixed: "混合" })[t] || t || "混合";

function users(body) {
  into(body, () => api("/v1/embyadmin/users"), (r) => (r.users?.length ? h("div.tablewrap", h("table",
    h("thead", h("tr", h("th", "用户"), h("th", "身份"), h("th", "可见媒体库"), h("th", "最近活动"), h("th", ""))),
    h("tbody", r.users.map((u) => h("tr",
      h("td", u.name), h("td", [u.admin ? "管理员" : "普通用户", u.disabled ? "已禁用" : ""].filter(Boolean).join("，")),
      h("td", u.allFolders ? "全部" : `${u.folders} 个`), h("td.small.muted", fmtAgo(u.lastActivity) || "从未"),
      h("td", h("button.btn.sm", { onclick: () => userLibs(u, () => users(clear(body))) }, "可见媒体库")))))) ) : empty("没有用户")));
}

async function userLibs(u, after) {
  const d = dialog(`可见媒体库：${u.name}`);
  d.body.append(loading());
  let r;
  try { r = await api(`/v1/embyadmin/users/${u.id}/libraries`); } catch (e) { clear(d.body, errorState(e)); return; }
  const all = h("input", { type: "checkbox", checked: r.all });
  const boxes = r.folders.map((f) => ({ f, el: h("input", { type: "checkbox", checked: f.enabled, disabled: r.all }) }));
  all.addEventListener("change", () => boxes.forEach((b) => { b.el.disabled = all.checked; }));
  clear(d.body, h("div.form", h("label.check", all, h("b", "全部媒体库")), boxes.map((b) => h("label.check", { style: { paddingLeft: "20px" } }, b.el, b.f.name))));
  const save = h("button.btn.primary", {
    onclick: async () => {
      const folders = boxes.filter((b) => b.el.checked).map((b) => b.f.id);
      if (!all.checked && !folders.length && !(await confirmBox("不选任何媒体库", `「${u.name}」将看不到任何媒体库，确定？`, "确定"))) return;
      busy(save, async () => {
        await post(`/v1/embyadmin/users/${u.id}/libraries`, { all: all.checked, folders });
        toast("已保存");
        d.close();
        after();
      }, "未能保存");
    },
  }, "保存");
  d.foot.append(h("button.btn", { onclick: () => d.close() }, "取消"), save);
}

function tasks(body) {
  let timer = null;
  const load = async () => {
    let r;
    try { r = await api("/v1/embyadmin/tasks"); } catch (e) { clear(body, errorState(e, load)); return; }
    const byCat = new Map();
    for (const t of r.tasks || []) byCat.set(t.category || "其他", [...(byCat.get(t.category || "其他") || []), t]);
    clear(body, [...byCat].map(([cat, list]) => h("div.card", { style: { marginBottom: "12px" } }, h("h2", cat), h("div.list", list.map((t) => {
      const running = t.state !== "Idle";
      const btn = h("button.btn.sm" + (running ? ".danger" : ""), {
        onclick: () => busy(btn, async () => {
          await post(`/v1/embyadmin/tasks/${t.id}/${running ? "stop" : "run"}`, {});
          toast(running ? `已停止「${t.name}」` : `已开始「${t.name}」`);
          load();
        }, running ? "未能停止" : "未能运行"),
      }, running ? "停止" : "运行");
      const last = t.last;
      return h("div.li",
        h("div.grow", h("div", t.name), h("div.small.muted", t.description),
          running ? [h("div.small", `${t.state === "Cancelling" ? "正在停止" : "运行中"} ${t.progress != null ? `${Math.round(t.progress)}%` : ""}`), bar(t.progress)] :
            last ? h("div.small" + (last.status === "Completed" ? ".muted" : ".warn"), `上次 ${fmtAgo(last.end)}：${{ Completed: "完成", Failed: "失败", Cancelled: "已取消", Aborted: "中止" }[last.status] || last.status}${last.error ? `，${last.error}` : ""}`) : null),
        btn);
    })))));
    clearTimeout(timer);
    // Poll every 2 s only while a task is running.
    if ((r.tasks || []).some((t) => t.state !== "Idle")) timer = setTimeout(() => { if (body.isConnected) load(); }, 2000);
  };
  body.append(loading());
  load();
  return () => clearTimeout(timer);
}

function log(body) {
  let start = 0;
  const LIMIT = 50;
  const list = h("div");
  const nav = h("div.actions", { style: { justifyContent: "center", marginTop: "12px" } });
  body.append(h("div.card", list), nav);
  const load = () => into(list, () => api(`/v1/embyadmin/activity?start=${start}&limit=${LIMIT}`), (r) => {
    clear(nav,
      start > 0 ? h("button.btn", { onclick: () => { start = Math.max(0, start - LIMIT); load(); } }, "上一页") : null,
      h("span.muted", `${start + 1}–${start + (r.items || []).length} / ${r.total}`),
      start + LIMIT < r.total ? h("button.btn", { onclick: () => { start += LIMIT; load(); } }, "下一页") : null);
    return activityList(r.items);
  });
  load();
}
