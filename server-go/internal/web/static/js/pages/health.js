// 健康检查: dependency status (GET /v1/system/status, if the server has it) + findings of /v1/health
// with 立即检查 (POST /v1/health/run) and per-item fixes (POST /v1/health/fix).
import { api, post, fmtDate } from "../api.js";
import { h, clear, into, section, empty, busy, toast, confirmBox } from "../ui.js";

const SEV = { error: ["err", "错误"], warn: ["warn", "警告"], info: ["", "提示"] };

export function render(root) {
  const findings = h("div");
  const runBtn = h("button.btn.primary", {
    onclick: () => busy(runBtn, async () => {
      const r = await post("/v1/health/run", {}, { timeoutMs: 150000 });
      if (r.ok === false) throw new Error(r.error || "检查失败");
      toast("已完成检查");
      draw(r);
    }, "未能检查"),
  }, "立即检查");
  root.append(h("div.head", h("h1.grow", "健康检查"), runBtn));

  const deps = section("依赖状态", () => api("/v1/system/status").catch((e) => { if (e.status === 404) return { deps: [], note: "服务端还没有提供依赖状态" }; throw e; }), (r) => [
    r.note ? h("div.small.muted", r.note) : null,
    r.version ? h("div.small.muted", `版本 ${r.version}`) : null,
    (r.deps || []).length ? h("div.list", r.deps.map((d) => h("div.li",
      h("span.chip." + (d.ok ? "ok" : "err"), d.ok ? "正常" : "异常"),
      h("div.grow", h("div", d.name), d.error ? h("div.small.err", d.error) : null),
      d.ms != null ? h("span.small.muted", `${d.ms} ms`) : null))) : r.note ? null : empty("没有依赖信息"),
    (r.missing || []).length ? h("div.small.warn", { style: { marginTop: "8px" } }, `未配置：${r.missing.join("，")}（相关功能不可用）`) : null,
  ]);
  root.append(deps, h("div", { style: { height: "14px" } }), findings);

  const draw = (r) => {
    if (!r.checks) return clear(findings, empty(r.error || "还没有检查结果"));
    clear(findings,
      h("div.small.muted", { style: { marginBottom: "8px" } }, `检查于 ${fmtDate(r.at)}${r.refreshing ? "，正在后台更新" : ""}，共 ${r.total ?? 0} 项需要处理`),
      (r.errors || []).length ? h("div.warn", r.errors.join("；")) : null,
      h("div", { style: { display: "grid", gap: "10px" } }, r.checks.map((c) => {
        const [cls, label] = SEV[c.severity] || SEV.info;
        return h("div.card",
          h("h2", h("span", c.title), h("span.chip" + (cls ? `.${cls}` : ""), c.count ? `${label} ${c.count}` : "正常")),
          c.hint ? h("div.small.muted", c.hint) : null,
          (c.items || []).length ? h("div.list", { style: { marginTop: "8px" } }, c.items.slice(0, 50).map((it) => h("div.li",
            h("div.grow", h("div", it.title), it.detail ? h("div.small.muted", it.detail) : null),
            it.task ? h("a.btn.sm", { href: `#/tasks?hash=${it.task}` }, "任务") : null,
            it.emby ? h("a.btn.sm", { href: `#/item/${it.emby}` }, "条目") : null,
            it.action ? fixBtn(c, it) : null))) : null);
      })));
  };

  const fixBtn = (c, it) => {
    const b = h("button.btn.sm.primary", {
      onclick: async () => {
        if (!(await confirmBox(it.action, `对「${it.title}」执行：${it.action}？`, it.action, false))) return;
        busy(b, async () => {
          const r = await post("/v1/health/fix", { key: c.key, id: it.id }, { timeoutMs: 65000 });
          if (!r.ok) throw new Error(r.error || "原因不明");
          toast("已处理");
          b.disabled = true;
        }, "未能处理");
      },
    }, it.action);
    return b;
  };

  into(findings, () => api("/v1/health"), (r) => { queueMicrotask(() => draw(r)); return null; });
}
