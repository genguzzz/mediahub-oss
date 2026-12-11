// 搜索: TMDb works and people (/v1/media/search?q=), plus a link to the keyword resource search.
import { api } from "../api.js";
import { h, into, mediaPoster, empty, img } from "../ui.js";

export function render(root, parts, query) {
  const q = query.get("q") || "";
  const input = h("input", { type: "search", value: q, placeholder: "片名、演员", style: { flex: 1, minWidth: "200px" },
    onkeydown: (e) => { if (e.key === "Enter" && input.value.trim()) location.hash = `#/search?q=${encodeURIComponent(input.value.trim())}`; } });
  root.append(h("div.head", h("h1", "搜索"), input,
    h("button.btn.primary", { onclick: () => { if (input.value.trim()) location.hash = `#/search?q=${encodeURIComponent(input.value.trim())}`; } }, "搜索影视"),
    h("a.btn", { href: `#/resources${q ? `?kw=${encodeURIComponent(q)}` : ""}` }, "按关键词搜索资源")));
  const body = h("div");
  root.append(body);
  if (!q) { body.append(empty("输入片名后回车。找到作品后，可以在作品页搜索资源、订阅或自动入库。")); input.focus(); return; }
  into(body, () => api(`/v1/media/search?q=${encodeURIComponent(q)}`), (r) => [
    r.items?.length ? h("div.posters", r.items.map((m) => mediaPoster(m, { sub: [m.type === "tv" ? "剧集" : "电影", m.year].filter(Boolean).join(" · ") }))) : empty("没有找到作品"),
    r.people?.length ? [h("h2", { style: { marginTop: "20px" } }, "人物"), h("div.row-scroll", { style: { gridAutoColumns: "96px" } },
      r.people.map((p) => h("div.poster", { style: { cursor: "default" } }, h("div.img", img(p.photo, p.name)), h("div.t.ellipsis", p.name), h("div.s.ellipsis", p.dept))))] : null,
  ]);
}
