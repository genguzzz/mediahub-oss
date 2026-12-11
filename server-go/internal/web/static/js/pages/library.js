// 媒体库: views → paged grid (/v1/emby/items) → item detail (/v1/emby/item/{id}) with seasons and tools.
import { api, pref, embyImg, fmtDate } from "../api.js";
import { h, clear, into, embyPoster, empty, loading, errorState, img, tabs } from "../ui.js";
import { refreshDialog, identifyDialog, deleteItem } from "../embytools.js";

const PAGE = 48;
const SORTS = [["added", "添加时间"], ["name", "名称"], ["year", "年份"]];

export function render(root, parts, query) {
  if (parts[0] === "item") return detail(root, parts[1]);
  return browse(root, parts[1] || "", query);
}

async function browse(root, parent, query) {
  const sort = query.get("sort") || "added";
  const q = query.get("q") || "";
  const start = Math.max(0, Number(query.get("start")) || 0);
  const href = (o = {}) => {
    const par = o.parent !== undefined ? o.parent : parent;
    const s = o.sort ?? sort, qq = o.q ?? q, st = o.start ?? "0";
    const p = new URLSearchParams();
    if (s !== "added") p.set("sort", s);
    if (qq) p.set("q", qq);
    if (st !== "0") p.set("start", st);
    const tail = String(p);
    return `#/library${par ? `/${par}` : ""}${tail ? `?${tail}` : ""}`;
  };
  const viewsEl = h("div");
  const qIn = h("input", { type: "search", placeholder: "在媒体库中搜索", value: q, onkeydown: (e) => { if (e.key === "Enter") location.hash = href({ q: qIn.value.trim() }); } });
  const sortSel = h("select", { onchange: () => { location.hash = href({ sort: sortSel.value }); } }, SORTS.map(([v, l]) => h("option", { value: v, selected: v === sort }, l)));
  root.append(h("div.head", h("h1.grow", "媒体库"), qIn, sortSel), viewsEl);
  const grid = h("div");
  root.append(grid);

  api("/v1/emby/views").then((r) => {
    const views = (r.views || []).filter((v) => pref.adult() || !v.adult);
    clear(viewsEl, tabs([["", "全部"], ...views.map((v) => [v.id, v.name])], parent, (id) => href({ parent: id })));
  }).catch((e) => clear(viewsEl, errorState(e)));

  const qs = new URLSearchParams({ sort, start: String(start), limit: String(PAGE) });
  if (parent) qs.set("parent", parent);
  if (q) qs.set("q", q);
  if (!pref.adult()) qs.set("noAdult", "1");
  into(grid, () => api(`/v1/emby/items?${qs}`), (r) => {
    if (!r.items?.length) return empty(q ? "没有匹配的条目" : "这个媒体库是空的");
    const pages = Math.ceil((r.total || 0) / PAGE), cur = Math.floor(start / PAGE);
    return [
      h("div.posters", r.items.map((it) => embyPoster(it, { sub: [it.year, it.count != null && it.type === "Series" ? `${it.count} 集` : ""].filter(Boolean).join(" · "), tagR: it.scraped ? null : "未刮削" }))),
      pages > 1 ? h("div.actions", { style: { justifyContent: "center", marginTop: "18px", alignItems: "center" } },
        h("a.btn", { href: href({ start: String(Math.max(0, start - PAGE)) }), style: { visibility: cur ? "visible" : "hidden" } }, "上一页"),
        h("span.muted", `第 ${cur + 1} / ${pages} 页，共 ${r.total} 项`),
        h("a.btn", { href: href({ start: String(start + PAGE) }), style: { visibility: cur + 1 < pages ? "visible" : "hidden" } }, "下一页")) : h("div.muted.small", { style: { marginTop: "12px" } }, `共 ${r.total} 项`),
    ];
  });
}

async function detail(root, id) {
  root.append(loading());
  let r;
  try {
    r = await api(`/v1/emby/item/${encodeURIComponent(id)}`);
  } catch (e) {
    clear(root, errorState(e, () => { clear(root); detail(root, id); }));
    return;
  }
  const it = r.item;
  const reload = () => { clear(root); detail(root, id); };
  const ref = { id: it.id, name: it.name };
  const playable = it.type !== "Series";
  const firstEp = r.seasons?.flatMap((s) => s.episodes)[0];
  const tm = it.providers?.Tmdb;
  const kind = it.type === "Series" ? "tv" : "movie";
  const hero = h("div.hero",
    it.backdrop ? h("div.bd", { style: { backgroundImage: `url("${embyImg(it.backdrop, 1280, "Backdrop")}")` } }) : null,
    h("div.in",
      h("div.pst", img(embyImg(it.image, 400), it.name)),
      h("div.info",
        h("h1", it.name, it.year ? h("span.muted", ` (${it.year})`) : null),
        h("div.chips", [it.type === "Series" ? "剧集" : it.type === "Movie" ? "电影" : it.type, it.rating ? `★ ${Number(it.rating).toFixed(1)}` : "", it.status, ...(it.genres || [])].filter(Boolean).map((g) => h("span.chip", g))),
        h("div.actions",
          playable ? h("a.btn.primary", { href: `#/play/${it.id}` }, "播放") : firstEp ? h("a.btn.primary", { href: `#/play/${firstEp.id}` }, "播放第一集") : null,
          h("button.btn", { onclick: () => refreshDialog(ref, reload) }, "刷新元数据"),
          it.type === "Movie" || it.type === "Series" ? h("button.btn", { onclick: () => identifyDialog(ref, reload) }, "识别") : null,
          tm ? h("a.btn", { href: `#/media/${kind}/${tm}` }, "TMDb 详情") : null,
          h("button.btn.danger", { onclick: () => deleteItem(ref, () => { location.hash = "#/library"; }) }, "删除")),
        it.overview ? h("div", it.overview) : null,
        h("div.small.muted.mono", it.path),
        Object.keys(it.providers || {}).length ? h("div.small.muted", Object.entries(it.providers).map(([k, v]) => `${k}: ${v}`).join("  ")) : null,
        it.added ? h("div.small.muted", `入库于 ${fmtDate(it.added)}`) : null)));
  const seasons = (r.seasons || []).map((s) => h("div", { style: { marginTop: "18px" } },
    h("h2", s.season === 0 ? "特别篇" : `第 ${s.season} 季`, h("span.muted.small", ` ${s.episodes.length} 集`)),
    h("div.eps", s.episodes.map((e) => h("div.ep",
      h("a", { href: `#/play/${e.id}` }, img(embyImg(e.image, 240), "")),
      h("div.grow", { style: { minWidth: 0 } },
        h("div.ellipsis", `${e.episode != null ? `${e.episode}. ` : ""}${e.name}`),
        h("div.small.muted", e.scraped ? fmtDate(e.added).slice(0, 10) : "未刮削"),
        h("div.actions", { style: { marginTop: "4px" } },
          h("a.btn.sm", { href: `#/play/${e.id}` }, "播放"),
          h("button.btn.sm", { onclick: () => refreshDialog({ id: e.id, name: e.name }, reload) }, "刷新"),
          h("button.btn.sm.danger", { onclick: () => deleteItem({ id: e.id, name: e.name }, reload) }, "删除"))))))));
  clear(root, hero, seasons);
}
