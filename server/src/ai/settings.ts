// AI settings: model, thinking effort, web search. Each comes from the server environment (AI_MODEL, AI_EFFORT,
// AI_WEB_SEARCH) or is set from the app / /admin, which wins and is stored in DATA_DIR/ai/settings.json (mode 600).
// Clearing a stored value falls back to the environment. The credential and the residential proxy are agentd's
// (client.ts): status() shows what agentd reports, and a key can't be set here.
import { mkdir, readFile, writeFile, chmod } from "node:fs/promises";
import path from "node:path";
import { config } from "../config.ts";
import { agentdHealth } from "./client.ts";

export type Effort = "off" | "low" | "medium" | "high";
export interface Stored { model?: string; effort?: Effort; webSearch?: boolean }

// How hard the model thinks (adaptive thinking's effort; "off" = no thinking): fewer thinking tokens at lower
// levels. The app's model menu shows these lists as given (chatOptions), so every app has the same choices.
export const DEFAULT_EFFORT: Effort = "medium";
export const EFFORTS = [
  { value: "off", label: "关", hint: "不思考，最快最省，适合简单问答" },
  { value: "low", label: "低", hint: "想得少，省 token" },
  { value: "medium", label: "中", hint: "平衡，大多数找片和推荐" },
  { value: "high", label: "高", hint: "想得最久，复杂的推荐和排查" },
];
export const isEffort = (v: unknown): v is Effort => EFFORTS.some((e) => e.value === v);

export const DEFAULT_MODEL = "claude-sonnet-5";
export const MODELS = [
  { value: "claude-sonnet-5", label: "Sonnet", hint: "快，日常够用" },
  { value: "claude-opus-5-5", label: "Opus", hint: "最强，慢一些、更费 token" },
];

// USD per million tokens (Anthropic's price list, platform.claude.com/docs/en/about-claude/pricing, 2026-11);
// cacheWrite = 5-minute cache writes (the prompt's cache_control). Web search: $10 per 1,000; web fetch free.
const PRICES: Record<string, { input: number; output: number; cacheWrite: number; cacheRead: number }> = {
  "claude-sonnet-5": { input: 2, output: 10, cacheWrite: 2.5, cacheRead: 0.2 },
  "claude-opus-5-5": { input: 4, output: 20, cacheWrite: 5, cacheRead: 0.2 },
};
export interface Usage { input: number; output: number; cacheWrite: number; cacheRead: number; searches: number }
/** Cost of a turn's usage in USD; null for a model without a known price (a custom endpoint's own model). */
export function costOf(model: string, u: Usage): number | null {
  const p = PRICES[model];
  if (!p) return null;
  return (u.input * p.input + u.output * p.output + u.cacheWrite * p.cacheWrite + u.cacheRead * p.cacheRead) / 1e6 + u.searches * 0.01;
}

const dir = path.join(config.dataDir, "ai");
const file = path.join(dir, "settings.json");
let stored: Stored = {};
let loaded = false;

async function load(): Promise<Stored> {
  if (loaded) return stored;
  // a key / endpoint stored before agentd took the credential over is ignored (and dropped at the next write)
  const raw = await readFile(file, "utf8").then((t) => JSON.parse(t) as Stored & { apiKey?: string; baseUrl?: string }).catch(() => ({}));
  const { apiKey: _k, baseUrl: _b, ...rest } = raw as Stored & { apiKey?: string; baseUrl?: string };
  stored = rest;
  loaded = true;
  return stored;
}

export interface Effective { model: string; effort: Effort; webSearch: boolean }

export async function effective(): Promise<Effective> {
  const s = await load();
  return {
    model: s.model || process.env.AI_MODEL || DEFAULT_MODEL,
    effort: s.effort ?? (isEffort(process.env.AI_EFFORT) ? process.env.AI_EFFORT : DEFAULT_EFFORT),
    webSearch: s.webSearch ?? process.env.AI_WEB_SEARCH !== "0",
  };
}

function proxyLabel(url: string) {
  try {
    const u = new URL(url);
    return `${u.protocol.replace(":", "")} ${u.hostname}:${u.port}`;
  } catch {
    return "代理地址无效";
  }
}

/** What the app / admin see: never the key itself. */
export async function status() {
  const s = await load();
  const e = await effective();
  const h = await agentdHealth();
  const cred = h?.credential;
  return {
    configured: !!h?.ok,
    apiKey: !h ? "连不上 agentd" : cred?.set ? `agentd 统一管理（${cred.kind === "oauth" ? "订阅" : "API Key"}，末尾 ${cred.last4}）` : "agentd 还没有凭据",
    apiKeyFrom: h ? "agentd" : null,
    baseUrl: "",
    baseUrlFrom: null,
    model: e.model,
    modelFrom: s.model ? "app" : process.env.AI_MODEL ? "server" : null,
    effort: e.effort,
    effortFrom: s.effort ? "app" : isEffort(process.env.AI_EFFORT) ? "server" : null,
    efforts: EFFORTS,
    webSearch: e.webSearch,
    proxy: h?.proxy ? proxyLabel(h.proxy) : null,
    models: MODELS,
  };
}

/** Partial update; "" clears a stored value (back to the server environment). */
export async function update(patch: { apiKey?: string; baseUrl?: string; model?: string; effort?: Effort | null; webSearch?: boolean | null }) {
  if (patch.apiKey?.trim() || patch.baseUrl?.trim()) {
    throw Object.assign(new Error("AI 凭据由 agentd 统一管理，这里不能设置"), { statusCode: 400 });
  }
  const s = { ...(await load()) };
  for (const k of ["model"] as const) {
    const v = patch[k];
    if (v === undefined) continue;
    if (v.trim()) s[k] = v.trim();
    else delete s[k];
  }
  if (patch.effort === null) delete s.effort;
  else if (patch.effort !== undefined) s.effort = patch.effort;
  if (patch.webSearch === null) delete s.webSearch;
  else if (patch.webSearch !== undefined) s.webSearch = patch.webSearch;
  await mkdir(dir, { recursive: true });
  await writeFile(file, JSON.stringify(s, null, 2), { mode: 0o600 });
  await chmod(file, 0o600);
  stored = s;
  return status();
}

/** The app's model menu: models, thinking levels (the first, 默认 = "", sends nothing), web search default. */
export async function chatOptions() {
  const e = await effective();
  const now = EFFORTS.find((x) => x.value === e.effort)?.label ?? e.effort;
  return {
    models: MODELS,
    efforts: [{ value: "", label: "默认", hint: `不指定，用服务器的设置（现在是${now}）` }, ...EFFORTS],
    webSearch: { default: e.webSearch, hint: "查剧情、新片时搜网页；关掉更省" },
    defaults: { model: e.model, effort: "" },
  };
}
