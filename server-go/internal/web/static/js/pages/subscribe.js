// 订阅: /v1/subscriptions cards → /v1/subscriptions/{id} per-episode states; 立即搜索, 删除.
import { api, post, fmtAgo } from "../api.js";
import { h, clear, into, poster, empty, loading, errorState, busy, toast, confirmBox, bar, img, tabs } from "../ui.js";

const EP_CLASS = { 已入库: "ok", 下载中: "", 入库中: "", 已提交: "", 缺: "warn", 卡住: "err", 失败: "err", 已取消: "warn", 未播: "" };

export function render(root, parts, query) {
  if (parts[1]) return detail(root, parts[1]);
  const kind = query.get("type") || "all";
  const nameIn = h("input", { type: "search", placeholder: "按名称筛选" });
  root.append(h("div.head", h("h1.grow", "订阅"), nameIn), tabs([["all", "全部"], ["tv", "剧集"], ["movie", "电影"]], kind, (k) => `#/subscribe${k === "all" ? "" : `?type=${k}`}`));
  const body = h("div");
  root.append(body);
  let items = [];
  const draw = () => {
    const f = nameIn.value.trim().toLowerCase();
    const list = items.filter((s) => (kind === "all" || s.type === kind) && (!f || s.title.toLowerCase().includes(f)));
    clear(body, list.length ? h("div.posters", list.map(card)) : empty("没有订阅"));
  };
  nameIn.addEventListener("input", draw);
  into(body, () => api("/v1/subscriptions", { timeoutMs: 45000 }), (r) => { items = r.items || []; queueMicrotask(draw); return loading(); });
}

function card(s) {
  const total = s.total || 0, lack = s.lack ?? 0;
  const got = total ? Math.max(0, total - lack) : 0;
  const el = poster({ src: s.poster, title: s.title, sub: `${s.season != null ? `第 ${s.season} 季 · ` : ""}${s.state}${total ? ` · ${got}/${total} 集` : ""}`, href: `#/subscribe/${s.id}`,
    tag: s.type === "tv" ? "剧集" : "电影" });
  if (total) el.append(bar((got / total) * 100));
  return el;
}

async function detail(root, id) {
  root.append(loading());
  let r;
  try {
    r = await api(`/v1/subscriptions/${encodeURIComponent(id)}`, { timeoutMs: 65000 });
  } catch (e) { clear(root, h("div.head", h("a.btn", { href: "#/subscribe" }, "返回")), errorState(e)); return; }
  const s = r.sub || {};
  const searchBtn = h("button.btn.primary", {
    onclick: () => busy(searchBtn, async () => {
      const x = await post(`/v1/subscriptions/${id}/search`, {});
      toast(x.ok ? "已开始搜索" : `未能搜索：${x.message || ""}`, !x.ok);
    }, "未能搜索"),
  }, "立即搜索");
  const delBtn = h("button.btn.danger", {
    onclick: async () => {
      if (!(await confirmBox("取消订阅", `取消订阅「${s.name}」${s.season != null ? `第 ${s.season} 季` : ""}？已入库的文件不受影响。`, "取消订阅"))) return;
      busy(delBtn, async () => {
        const x = await api(`/v1/subscriptions/${id}`, { method: "DELETE" });
        if (!x.ok) throw new Error(x.message || "原因不明");
        toast("已取消订阅");
        location.hash = "#/subscribe";
      }, "未能取消订阅");
    },
  }, "取消订阅");
  const tm = r.tmdb || {};
  const counts = {};
  for (const e of r.episodes || []) counts[e.state] = (counts[e.state] || 0) + 1;
  clear(root,
    h("div.head", h("a.btn", { href: "#/subscribe" }, "返回"), h("h1.grow", `${s.name || "订阅"}${s.year ? ` (${s.year})` : ""}`), searchBtn,
      tm.id ? h("a.btn", { href: `#/media/tv/${tm.id}` }, "作品页") : null,
      tm.id ? h("a.btn", { href: `#/resources?tmdbid=${tm.id}&type=tv&season=${tm.season ?? s.season ?? 1}&title=${encodeURIComponent(s.name || "")}` }, "搜索资源") : null, delBtn),
    r.ok === false && r.error ? h("div.err", r.error) : null,
    h("div.hero", h("div.in", h("div.pst", { style: { width: "120px" } }, img(s.poster, s.name)), h("div.info",
      h("div.chips", [s.state, s.season != null ? `第 ${s.season} 季` : "", s.total ? `共 ${s.total} 集` : "", s.lack != null ? `缺 ${s.lack} 集` : "", s.source, s.user].filter(Boolean).map((x) => h("span.chip", x))),
      h("div.small.muted", `TMDb 第 ${tm.season ?? "?"} 季，已播 ${tm.aired ?? "?"} / ${tm.episodes ?? "?"} 集${tm.offset ? `，集数偏移 ${tm.offset}` : ""}`),
      h("div.small.muted", `上次搜索 ${fmtAgo(s.lastSearch) || "无"} · 上次更新 ${fmtAgo(s.lastUpdate) || "无"}`),
      h("div.chips", Object.entries(counts).map(([k, n]) => h("span.chip." + (EP_CLASS[k] || ""), `${k} ${n}`))),
      (r.warnings || []).map((w) => h("div.warn.small", w))))),
    (r.episodes || []).length ? h("div.tablewrap", h("table", h("thead", h("tr", h("th", "集"), h("th", "TMDb 集"), h("th", "状态"), h("th", "说明"))),
      h("tbody", r.episodes.map((e) => h("tr", h("td", e.ep), h("td", e.tmdbEp), h("td", h("span.chip." + (EP_CLASS[e.state] || ""), e.state)),
        h("td", e.hash ? h("a", { href: `#/tasks?hash=${e.hash}` }, e.detail || "查看任务") : h("span.muted", e.detail))))))) : empty("没有分集信息"));
}
