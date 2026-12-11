// Item tools shared by 媒体库 and Emby 管理: 刷新元数据 (3 modes), 识别, 删除 (dry run first).
import { api, post, errText } from "./api.js";
import { h, clear, dialog, confirmBox, busy, toast, toastError, field, img, loading } from "./ui.js";

export function refreshDialog(item, onDone) {
  const d = dialog(`刷新元数据：${item.name}`);
  const modes = [
    ["scan", "扫描新文件", "只找新增或删除的文件，不改已有元数据"],
    ["missing", "补全缺失元数据", "重新抓取缺失的元数据和图片"],
    ["replace", "替换全部元数据", "丢弃现有元数据，全部重新抓取"],
  ];
  let mode = "scan";
  const images = h("input", { type: "checkbox", disabled: true });
  const radios = modes.map(([id, label, note]) => h("label.check", { style: { display: "flex", alignItems: "flex-start" } },
    h("input", { type: "radio", name: "mode", value: id, checked: id === mode, onchange: () => { mode = id; images.disabled = id === "scan"; if (images.disabled) images.checked = false; } }),
    h("div", h("div", label), h("div.small.muted", note))));
  d.body.append(h("div.form", radios, h("label.check", images, "同时替换现有图片（仅补全或替换时可用）")));
  const ok = h("button.btn.primary", {
    onclick: () => busy(ok, async () => {
      await post(`/v1/embyadmin/items/${item.id}/refresh`, { mode, images: images.checked });
      toast("已开始刷新，Emby 在后台处理");
      d.close();
      onDone?.();
    }, "未能刷新"),
  }, "开始刷新");
  d.foot.append(h("button.btn", { onclick: () => d.close() }, "取消"), ok);
}

export async function identifyDialog(item, onDone) {
  const d = dialog(`识别：${item.name}`, { wide: true });
  d.body.append(loading());
  let info;
  try {
    info = await api(`/v1/embyadmin/items/${item.id}/identify`);
  } catch (e) {
    clear(d.body, h("div.err", `未能读取：${errText(e)}`));
    return;
  }
  const name = h("input", { type: "text", value: info.item.name || "" });
  const year = h("input", { type: "number", value: info.item.year || "" });
  const ids = {};
  const fields = (info.fields || []).map((f) => {
    const key = f.Key || f.Name;
    const inp = h("input", { type: "text", value: (info.item.providers || {})[key] || "", placeholder: f.UrlFormatString ? "" : key });
    ids[key] = inp;
    return field(`${f.Name} 编号`, inp);
  });
  const results = h("div");
  const replace = h("input", { type: "checkbox", checked: true });
  const search = h("button.btn.primary", {
    onclick: () => busy(search, async () => {
      const providers = {};
      for (const [k, inp] of Object.entries(ids)) if (inp.value.trim()) providers[k] = inp.value.trim();
      clear(results, loading("正在搜索…"));
      const r = await post(`/v1/embyadmin/items/${item.id}/identify/search`, { name: name.value.trim(), year: Number(year.value) || 0, providers }, { timeoutMs: 90000 });
      const list = r.results || [];
      clear(results, list.length ? h("div.list", list.map((x) => h("div.li",
        h("div", { style: { width: "60px", flex: "none" } }, img(x.ImageUrl ? `/emby/Items/RemoteSearch/Image?ImageUrl=${encodeURIComponent(x.ImageUrl)}&ProviderName=${encodeURIComponent(x.SearchProviderName || "")}` : null, "")),
        h("div.grow", h("div", x.Name, x.ProductionYear ? h("span.muted", ` (${x.ProductionYear})`) : null),
          h("div.small.muted", [x.SearchProviderName, Object.entries(x.ProviderIds || {}).map(([k, v]) => `${k}:${v}`).join(" ")].filter(Boolean).join(" · ")),
          x.Overview ? h("div.small.muted", x.Overview.slice(0, 140)) : null),
        h("button.btn.sm", { onclick: (e) => apply(e.currentTarget, x) }, "选择")))) : h("div.state", "没有结果，换个名称或填编号再试"));
    }, "未能搜索"),
  }, "搜索");
  async function apply(btn, x) {
    if (!(await confirmBox("应用识别结果", `把「${info.item.name}」识别为「${x.Name}${x.ProductionYear ? ` (${x.ProductionYear})` : ""}」？\n现有元数据会被替换。`, "应用", false))) return;
    await busy(btn, async () => {
      await post(`/v1/embyadmin/items/${item.id}/identify/apply`, { result: x, replaceImages: replace.checked }, { timeoutMs: 90000 });
      toast("已应用，Emby 正在刷新");
      d.close();
      onDone?.();
    }, "未能应用");
  }
  clear(d.body, h("div.form", { style: { gridTemplateColumns: "repeat(auto-fill, minmax(200px, 1fr))" } }, field("名称", name), field("年份", year), fields),
    h("div.actions", { style: { margin: "10px 0" } }, search, h("label.check", replace, "替换现有图片")), results);
}

// Delete from the library: dry run → show the plan → confirm → delete.
export async function deleteItem(item, onDone) {
  const files = await confirmScope(item);
  if (files == null) return;
  let plan;
  try {
    plan = await post(`/v1/emby/item/${item.id}/delete`, { files, dryRun: true }, { timeoutMs: 120000 });
    if (!plan.ok) throw new Error(plan.error || "未能生成删除计划");
  } catch (e) { return toastError("未能删除", e); }
  const short = (p) => String(p).split("/").slice(-2).join("/");
  const lib = [...(plan.libDirs || []).map((d) => `目录 ${short(d)}`), ...(plan.libFiles || []).filter((f) => f.endsWith(".strm")).map(short)];
  const msg = h("div",
    h("div", `「${plan.item?.name || item.name}」，${plan.videos ?? 0} 个视频`),
    h("h3", { style: { marginTop: "10px" } }, "媒体库"),
    h("pre.box", lib.length ? lib.join("\n") : "（无文件）"),
    files ? [h("h3", { style: { marginTop: "10px" } }, `115 原文件 ${(plan.remotes || []).length} 个`), h("pre.box", (plan.remotes || []).map(short).join("\n") || "（无）")] : h("div.muted", { style: { marginTop: "8px" } }, "115 原文件保留。"),
    (plan.skipped || []).length ? h("div.warn", `${plan.skipped.length} 个不在媒体目录下，不会删除`) : null);
  if (!(await confirmBox(files ? "删除并删 115 原文件" : "从媒体库删除", msg, files ? "全部删除" : "删除"))) return;
  try {
    const r = await post(`/v1/emby/item/${item.id}/delete`, { files, dryRun: false }, { timeoutMs: 180000 });
    if (!r.ok) toast(`部分未能删除：${(r.errors || []).slice(0, 3).join("；")}`, true);
    else toast(files ? `已删除，含 115 上的 ${(r.remotes || []).length} 个文件` : "已从媒体库删除，115 原文件保留");
    onDone?.();
  } catch (e) { toastError("未能删除", e); }
}

function confirmScope(item) {
  return new Promise((resolve) => {
    let done = false;
    const d = dialog(`删除「${item.name}」`, { onClose: () => { if (!done) resolve(null); } });
    const pick = (v) => { done = true; resolve(v); d.close(); };
    d.body.append(h("div", "先生成删除计划，确认后才会真正删除。"));
    d.foot.append(h("button.btn", { onclick: () => d.close() }, "取消"),
      h("button.btn.danger", { onclick: () => pick(false) }, "仅删媒体库条目"),
      h("button.btn.danger", { onclick: () => pick(true) }, "连同 115 原文件"));
  });
}
