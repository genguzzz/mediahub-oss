// 设置: access token, theme, adult content (AV / 里番 libraries and sources), clear server caches.
import { api, post, pref, setToken, getToken } from "../api.js";
import { h, busy, toast, confirmBox } from "../ui.js";

export function render(root) {
  root.append(h("div.head", h("h1.grow", "设置")));
  const tokenIn = h("input", { type: "password", placeholder: "新的访问令牌", style: { flex: 1, minWidth: "200px" } });
  const saveTok = h("button.btn", {
    onclick: () => busy(saveTok, async () => {
      const t = tokenIn.value.trim();
      if (!t) return;
      const old = getToken();
      setToken(t);
      try { await api("/v1/discover", { quiet401: true }); } catch (e) { if (e.status === 401) { setToken(old); throw new Error("访问令牌不正确"); } }
      tokenIn.value = "";
      toast("已更换访问令牌");
    }, "未能更换"),
  }, "更换");
  const logout = h("button.btn.danger", { onclick: async () => { if (await confirmBox("退出", "清除本浏览器保存的访问令牌？", "退出")) window.dispatchEvent(new Event("mh:logout")); } }, "退出");

  const theme = h("select", { onchange: () => pref.setTheme(theme.value) }, h("option", { value: "dark" }, "深色"), h("option", { value: "light" }, "浅色"));
  theme.value = pref.theme();
  const adult = h("input", { type: "checkbox", checked: pref.adult(), onchange: () => { pref.setAdult(adult.checked); toast(adult.checked ? "已显示成人内容" : "已隐藏成人内容"); } });

  const clearBtn = h("button.btn", {
    onclick: async () => {
      if (!(await confirmBox("清除缓存", "清除服务端的列表和详情缓存？下次打开会重新向上游读取，稍慢。", "清除", false))) return;
      busy(clearBtn, async () => { await post("/v1/cache/clear", {}); toast("已清除缓存"); }, "未能清除缓存");
    },
  }, "清除服务端缓存");

  root.append(h("div.grid",
    h("div.card", h("h2", "访问令牌"), h("div.small.muted", "令牌保存在本浏览器（localStorage 和同源 Cookie），只发给本服务。"), h("div.actions", { style: { marginTop: "10px" } }, tokenIn, saveTok, logout)),
    h("div.card", h("h2", "外观"), h("label.check", "主题 ", theme)),
    h("div.card", h("h2", "成人内容"), h("label.check", adult, "显示 AV / 里番媒体库和成人来源"), h("div.small.muted", "关闭时，媒体库、最新入库、继续观看和资源来源都会隐藏这些内容。")),
    h("div.card", h("h2", "缓存"), h("div.small.muted", { style: { marginBottom: "10px" } }, "列表显示的不是最新内容时使用。"), clearBtn)));
}
