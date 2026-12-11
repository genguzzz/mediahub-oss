// Shell: token gate, sidebar (grouped like MoviePilot), global search, hash router.
import { api, getToken, setToken, setUnauthorizedHandler, errText } from "./api.js";
import { h, clear, img, toast } from "./ui.js";

const NAV = [
  ["开始", [["dashboard", "仪表盘"], ["library", "媒体库"], ["search", "搜索"]]],
  ["发现", [["discover", "推荐"]]],
  ["订阅", [["subscribe", "订阅"]]],
  ["任务", [["tasks", "入库任务"]]],
  ["管理", [["admin", "Emby 管理"], ["health", "健康检查"], ["settings", "设置"]]],
];
const PHONE_BAR = [["dashboard", "仪表盘"], ["library", "媒体库"], ["discover", "推荐"], ["tasks", "任务"]];

// route prefix → page module (render(root, parts, query) → optional cleanup)
const ROUTES = {
  dashboard: "./pages/dashboard.js",
  library: "./pages/library.js",
  item: "./pages/library.js",
  play: "./pages/player.js",
  discover: "./pages/discover.js",
  media: "./pages/discover.js",
  search: "./pages/search.js",
  resources: "./pages/resources.js",
  subscribe: "./pages/subscribe.js",
  tasks: "./pages/tasks.js",
  admin: "./pages/admin.js",
  health: "./pages/health.js",
  settings: "./pages/settings.js",
};

const app = document.getElementById("app");
let cleanup = null;
let pageEl, sideEl, taskBadge;

function parseHash() {
  const raw = location.hash.replace(/^#\/?/, "");
  const [path, qs] = raw.split("?");
  const parts = path.split("/").filter(Boolean).map(decodeURIComponent);
  return { parts: parts.length ? parts : ["dashboard"], query: new URLSearchParams(qs || "") };
}

async function route() {
  if (!getToken()) return showLogin();
  if (!pageEl) buildShell();
  const { parts, query } = parseHash();
  if (typeof cleanup === "function") { try { cleanup(); } catch { /* page already gone */ } }
  cleanup = null;
  document.querySelectorAll(".mask").forEach((m) => m.close?.());
  const key = parts[0];
  for (const a of document.querySelectorAll(".nav a, .bottombar a")) a.classList.toggle("on", a.dataset.r === navKey(key));
  sideEl.classList.remove("open");
  const mod = ROUTES[key];
  const root = h("div.page");
  pageEl.replaceChildren(root);
  window.scrollTo(0, 0);
  if (!mod) { root.append(h("div.state", "没有这个页面")); return; }
  try {
    const m = await import(mod);
    cleanup = await m.render(root, parts, query);
  } catch (e) {
    clear(root, h("div.state.error", `页面出错：${errText(e)}`));
    console.error(e);
  }
}

const navKey = (k) => ({ item: "library", play: "library", media: "discover", resources: "search" })[k] || k;

function buildShell() {
  taskBadge = h("span.badge", { hidden: true });
  sideEl = h("nav.side",
    h("div.brand", "影库"),
    NAV.map(([group, items]) => [
      h("div.navgroup", group),
      h("div.nav", items.map(([r, label]) => h("a", { href: `#/${r}`, "data-r": r }, h("span", label), r === "tasks" ? taskBadge : null))),
    ]));
  const input = h("input", { type: "search", placeholder: "搜索影视（按 / 聚焦）", autocomplete: "off" });
  const pop = h("div.pop", { hidden: true });
  const gs = h("div.gsearch", input, pop);
  setupSearch(input, pop);
  pageEl = h("div");
  const menu = h("button.btn.menu", { onclick: () => sideEl.classList.toggle("open"), "aria-label": "菜单" }, "菜单");
  const bottom = h("div.bottombar", PHONE_BAR.map(([r, label]) => h("a", { href: `#/${r}`, "data-r": r }, label)));
  clear(app, h("div.shell", sideEl, h("div.main", h("div.top", menu, gs), pageEl)), bottom);
  document.addEventListener("keydown", (e) => {
    const t = e.target;
    if (e.key === "/" && !(t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t instanceof HTMLSelectElement)) {
      e.preventDefault();
      input.focus();
    }
  });
  pollTasks();
}

// Global search: TMDb works in a popover, last row opens the resource search.
function setupSearch(input, pop) {
  let timer, seq = 0, rows = [], sel = -1;
  const close = () => { pop.hidden = true; sel = -1; };
  const go = (href) => { close(); input.blur(); location.hash = href; };
  const draw = (items, q) => {
    rows = [
      ...items.slice(0, 8).map((m) => ({ href: `#/media/${m.type}/${m.tmdbid}`, node: [img(m.poster, ""), h("div", h("div", m.title), h("div.small.muted", [m.type === "tv" ? "剧集" : "电影", m.year, m.library ? "已入库" : ""].filter(Boolean).join(" · ")))] })),
      { href: `#/search?q=${encodeURIComponent(q)}`, node: [h("div", `查看「${q}」的全部结果`)] },
      { href: `#/resources?kw=${encodeURIComponent(q)}`, node: [h("div", `按关键词搜索资源「${q}」`)] },
    ];
    clear(pop, rows.map((r, i) => h("div.row" + (i === sel ? ".sel" : ""), { onmousedown: (e) => { e.preventDefault(); go(r.href); } }, r.node)));
    pop.hidden = false;
  };
  input.addEventListener("input", () => {
    clearTimeout(timer);
    const q = input.value.trim();
    if (!q) return close();
    timer = setTimeout(async () => {
      const my = ++seq;
      clear(pop, h("div.row.muted", "正在搜索…"));
      pop.hidden = false;
      try {
        const r = await api(`/v1/media/search?q=${encodeURIComponent(q)}`);
        if (my === seq) { sel = -1; draw(r.items || [], q); }
      } catch (e) {
        if (my === seq) { draw([], q); pop.prepend(h("div.row.err", `未能搜索：${errText(e)}`)); }
      }
    }, 350);
  });
  input.addEventListener("keydown", (e) => {
    const q = input.value.trim();
    if (e.key === "Escape") { close(); input.blur(); }
    else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      if (!rows.length) return;
      e.preventDefault();
      sel = (sel + (e.key === "ArrowDown" ? 1 : -1) + rows.length) % rows.length;
      [...pop.children].forEach((c, i) => c.classList.toggle("sel", i === sel));
    } else if (e.key === "Enter" && q) {
      go(sel >= 0 && rows[sel] ? rows[sel].href : `#/search?q=${encodeURIComponent(q)}`);
    }
  });
  input.addEventListener("blur", () => setTimeout(close, 150));
}

// Badge on 入库任务: running count from /v1/overview, every 60 s while the page is visible.
function pollTasks() {
  const tick = async () => {
    if (document.hidden || !getToken()) return;
    try {
      const o = await api("/v1/overview", { timeoutMs: 45000 });
      const n = o?.pipeline ? o.pipeline.downloading + o.pipeline.waiting : 0;
      taskBadge.hidden = !n;
      taskBadge.textContent = String(n);
    } catch { taskBadge.hidden = true; }
  };
  tick();
  setInterval(tick, 60000);
}

function showLogin(message) {
  pageEl = null;
  const input = h("input", { type: "password", placeholder: "访问令牌（APP_TOKEN）", autocomplete: "current-password", style: { width: "100%" } });
  const msg = h("div.small.err", message || "");
  const btn = h("button.btn.primary", { type: "submit" }, "进入");
  const form = h("form.card.login.form", {
    onsubmit: async (e) => {
      e.preventDefault();
      const t = input.value.trim();
      if (!t) return;
      btn.disabled = true;
      msg.textContent = "正在验证…";
      setToken(t);
      try {
        await api("/v1/discover", { quiet401: true });
        route();
      } catch (err) {
        if (err.status === 401) { setToken(""); msg.textContent = "访问令牌不正确"; }
        else { route(); } // token accepted, the endpoint itself is down
      } finally { btn.disabled = false; }
    },
  }, h("h1", "影库"), h("div.muted", "请输入服务端的访问令牌。令牌只保存在本浏览器。"), input, btn, msg);
  clear(app, form);
  input.focus();
}

setUnauthorizedHandler(() => {
  if (!getToken()) return;
  setToken("");
  showLogin("访问令牌不正确或已更换，请重新输入");
});

window.addEventListener("hashchange", route);
window.addEventListener("mh:logout", () => { setToken(""); showLogin(); toast("已退出"); });
route();
