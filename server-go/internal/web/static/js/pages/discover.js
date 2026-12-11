// 推荐 / 发现: /v1/discover sections (tabs by group, one row each) → /v1/discover/{id} grid;
// TMDb work page /v1/media/{type}/{id} (+ /related) with 订阅 / 自动入库 / 搜索资源.
import { api, post, errText } from "../api.js";
import { h, clear, section, mediaPoster, empty, loading, errorState, img, tabs, busy, toast, confirmBox, dialog } from "../ui.js";

export function render(root, parts, query) {
  if (parts[0] === "media") return work(root, parts[1], parts[2]);
  if (parts[1]) return list(root, parts[1]);
  return home(root, query);
}

async function home(root, query) {
  root.append(h("div.head", h("h1.grow", "推荐")));
  const body = h("div");
  root.append(body);
  const r = await api("/v1/discover").catch((e) => { body.append(errorState(e)); return null; });
  if (!r) return;
  const sections = r.sections || [];
  const groups = [...new Set(sections.map((s) => s.group || "其他"))];
  const g = query.get("g") || groups[0];
  body.append(tabs(groups.map((x) => [x, x]), g, (x) => `#/discover?g=${encodeURIComponent(x)}`));
  const rows = h("div", { style: { display: "grid", gap: "14px" } });
  body.append(rows);
  for (const s of sections.filter((x) => (x.group || "其他") === g)) {
    rows.append(section(s.title, () => api(`/v1/discover/${s.id}?page=1`, { timeoutMs: 45000 }), (d) =>
      d.items?.length ? h("div.row-scroll", d.items.map((m, i) => mediaPoster(m, s.ranked ? { tag: `#${i + 1}` } : {}))) : empty(),
    h("a.small", { href: `#/discover/${s.id}` }, "更多")));
  }
}

async function list(root, id) {
  const title = h("h1.grow", "榜单");
  const grid = h("div.posters");
  const more = h("button.btn", "加载更多");
  const state = h("div");
  root.append(h("div.head", h("button.btn", { onclick: () => history.back() }, "返回"), title), grid, state, h("div.actions", { style: { justifyContent: "center", marginTop: "16px" } }, more));
  let page = 0, n = 0;
  const load = async () => {
    page++;
    clear(state, loading());
    try {
      const r = await api(`/v1/discover/${encodeURIComponent(id)}?page=${page}`, { timeoutMs: 45000 });
      title.textContent = r.title || "榜单";
      for (const m of r.items || []) grid.append(mediaPoster(m, r.ranked ? { tag: `#${++n}` } : {}));
      clear(state, !n ? empty() : null);
      more.hidden = !(r.items || []).length || page >= 20;
    } catch (e) {
      page--;
      clear(state, errorState(e, load));
    }
  };
  more.onclick = () => busy(more, load);
  await load();
}

async function work(root, type, id) {
  root.append(loading());
  let d;
  try {
    d = await api(`/v1/media/${type}/${id}`, { timeoutMs: 45000 });
  } catch (e) {
    clear(root, errorState(e, () => { clear(root); work(root, type, id); }));
    return;
  }
  const m = d.media;
  const lib = d.library;
  const subs = d.subscriptions || [];
  const reload = () => { clear(root); work(root, type, id); };
  const seasonsWithEps = (d.seasons || []).filter((s) => s.season > 0);
  const subBtn = h("button.btn", { onclick: () => subscribe(m, seasonsWithEps, reload) }, subs.length ? "再订阅一季" : "订阅");
  if (m.type === "movie" && subs.length) subBtn.hidden = true;
  const autoBtn = h("button.btn", { onclick: () => autoIngest(autoBtn, m, seasonsWithEps) }, "自动入库");
  const res = (season) => `#/resources?tmdbid=${m.tmdbid}&type=${m.type}${season != null ? `&season=${season}` : ""}&title=${encodeURIComponent(m.title)}`;

  const hero = h("div.hero",
    m.backdrop ? h("div.bd", { style: { backgroundImage: `url("${m.backdrop}")` } }) : null,
    h("div.in",
      h("div.pst", img(m.poster, m.title)),
      h("div.info",
        h("h1", m.title, m.year ? h("span.muted", ` (${m.year})`) : null),
        m.originalTitle && m.originalTitle !== m.title ? h("div.muted", m.originalTitle) : null,
        h("div.chips", [m.type === "tv" ? "剧集" : "电影", m.vote ? `★ ${Number(m.vote).toFixed(1)}` : "", m.status, m.date, ...(m.country || []), ...(m.genres || [])].filter(Boolean).map((x) => h("span.chip", x))),
        h("div.actions",
          h("a.btn.primary", { href: res(m.type === "tv" ? seasonsWithEps.at(-1)?.season ?? 1 : null) }, "搜索资源"),
          subBtn, autoBtn,
          lib?.found && lib.id ? h("a.btn", { href: `#/item/${lib.id}` }, "在媒体库打开") : null),
        lib?.found ? h("div.ok.small", `已入库${lib.lib ? `：${lib.lib}` : ""}${lib.seasons ? "，" + Object.entries(lib.seasons).map(([s, e]) => `第 ${s} 季 ${e.length} 集`).join("，") : ""}`) : lib && lib.ok ? h("div.small.muted", "媒体库里还没有") : null,
        subs.length ? h("div.small", "订阅：", subs.map((s) => h("a", { href: `#/subscribe/${s.id}`, style: { marginRight: "8px" } }, `${s.season != null ? `第 ${s.season} 季 ` : ""}${s.state}`))) : null,
        m.tagline ? h("div.muted", m.tagline) : null,
        m.overview ? h("div", m.overview) : null)));

  const seasonsEl = m.type === "tv" && seasonsWithEps.length ? h("div.card", { style: { marginBottom: "14px" } }, h("h2", "季"),
    h("div.list", seasonsWithEps.map((s) => {
      const have = lib?.seasons?.[String(s.season)]?.length ?? 0;
      return h("div.li", h("div.grow", h("div", s.name || `第 ${s.season} 季`), h("div.small.muted", `${s.episodes} 集${s.airDate ? ` · ${s.airDate}` : ""}${have ? ` · 已入库 ${have} 集` : ""}`)),
        h("span.chip" + (have >= s.episodes && have ? ".ok" : have ? ".warn" : ""), have ? `${have}/${s.episodes}` : "未入库"),
        h("a.btn.sm", { href: res(s.season) }, "搜索资源"));
    }))) : null;

  const people = (m.people || []).length ? h("div.card", { style: { marginBottom: "14px" } }, h("h2", "演职员"),
    h("div.row-scroll", { style: { gridAutoColumns: "96px" } }, m.people.slice(0, 20).map((p) => h("div.poster", h("div.img", img(p.photo, p.name)), h("div.t.ellipsis", p.name), h("div.s.ellipsis", p.role))))) : null;

  const related = section("相关推荐", () => api(`/v1/media/${type}/${id}/related`, { timeoutMs: 45000 }), (r) => [
    r.collection ? [h("h3", `合集：${r.collection.name}`), h("div.row-scroll", r.collection.parts.map((x) => mediaPoster(x)))] : null,
    r.recommendations?.length ? h("div.row-scroll", r.recommendations.map((x) => mediaPoster(x))) : empty("没有推荐"),
    r.keywords?.length ? h("div.chips", { style: { marginTop: "10px" } }, r.keywords.map((k) => h("span.chip", k.name))) : null,
  ]);
  clear(root, h("div.head", h("button.btn", { onclick: () => history.back() }, "返回")), hero, seasonsEl, people, related);
}

function pickSeason(title, seasons, allowAll) {
  return new Promise((resolve) => {
    let done = false;
    const d = dialog(title, { onClose: () => { if (!done) resolve(undefined); } });
    const sel = h("select", seasons.map((s) => h("option", { value: s.season }, `${s.name || `第 ${s.season} 季`}（${s.episodes} 集）`)), allowAll ? h("option", { value: "all" }, "全部季") : null);
    sel.value = String(seasons.at(-1)?.season ?? 1);
    d.body.append(h("div.form", h("label", h("span", "季"), sel)));
    d.foot.append(h("button.btn", { onclick: () => d.close() }, "取消"), h("button.btn.primary", { onclick: () => { done = true; resolve(sel.value === "all" ? null : Number(sel.value)); d.close(); } }, "确定"));
  });
}

async function subscribe(m, seasons, reload) {
  let season;
  if (m.type === "tv") {
    season = seasons.length > 1 ? await pickSeason("订阅哪一季", seasons, false) : seasons[0]?.season ?? 1;
    if (season === undefined) return;
  }
  try {
    const r = await post("/v1/subscriptions", { tmdbid: m.tmdbid, type: m.type, title: m.title, year: m.year || "", ...(season != null ? { season } : {}) }, { timeoutMs: 65000 });
    if (r.ok) { toast(r.existing ? "已经订阅过了" : "已订阅"); reload(); } else toast(`未能订阅：${r.message || "原因不明"}`, true);
  } catch (e) { toast(`未能订阅：${errText(e)}`, true); }
}

// 自动入库: aired seasons are searched and picked by the policy; airing ones become a subscription. Polls the job.
async function autoIngest(btn, m, seasons) {
  let seasonList;
  if (m.type === "tv" && seasons.length) {
    const s = await pickSeason("自动入库哪一季", seasons, true);
    if (s === undefined) return;
    if (s != null) seasonList = [s];
  }
  if (!(await confirmBox("自动入库", `按选片规则搜索并下载「${m.title}」${seasonList ? `第 ${seasonList[0]} 季` : ""}。正在播出的季会改为订阅。`, "开始", false))) return;
  await busy(btn, async () => {
    const r = await post("/v1/ingest/auto", { tmdbid: m.tmdbid, type: m.type, ...(seasonList ? { seasons: seasonList } : {}) }, { timeoutMs: 60000 });
    if (!r.ok || !r.job) throw new Error(r.error || "未能开始");
    toast("已开始自动入库，正在搜索资源");
    for (let i = 0; i < 60; i++) {
      await new Promise((res) => setTimeout(res, 5000));
      const j = await api(`/v1/ingest/auto/${r.job}`).catch(() => null);
      if (!j || j.status === "running" || j.status === "queued") continue;
      const lines = (j.results || []).flatMap((x) => x.error ? [x.error] : (x.seasons || []).map((s) => `${s.season != null ? `第 ${s.season} 季：` : ""}${s.action || ""}${s.chosen?.length ? ` ${s.chosen.map((c) => c.title).join("，")}` : ""}`));
      toast(`自动入库已结束${lines.length ? `\n${lines.join("\n")}` : ""}`);
      return;
    }
    toast("自动入库仍在进行，可在入库任务里查看");
  }, "未能自动入库");
}
