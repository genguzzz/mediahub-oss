// How the assistant reaches the model: through agentd, the host's one Claude Agent SDK runtime (shared with
// 书库 and OKX Helper; its repo's README). agentd owns the credential, the residential proxy and the queue; a
// turn here sends the query() options and reads the SDK's messages back as NDJSON, so chat.ts handles them as
// if the SDK ran in this process (client: the agentd package, github:genguzzz/agentd). Our tools stay here: each turn gets an MCP endpoint of its own,
// /internal/mcp/<turn token> on this server (mcp.ts), which agentd's CLI calls over HTTP on 127.0.0.1.
import type { SDKMessage } from "@anthropic-ai/claude-agent-sdk";
import { AgentdError, health, query, type Health } from "agentd";
import { config } from "../config.ts";
import type { Effective } from "./settings.ts";

export class AiNotReady extends Error {
  statusCode = 503;
  code = "ai_not_configured";
}

const agentdUrl = () => (process.env.AGENTD_URL || "http://127.0.0.1:8795").replace(/\/$/, "");
const agentdToken = () => process.env.AGENTD_TOKEN || "";

/** agentd's own status (credential kind / last 4, proxy, queue); null when it can't be reached. */
export async function agentdHealth(): Promise<Health | null> {
  if (!agentdToken()) return null;
  try {
    return await health({ url: agentdUrl(), token: agentdToken() });
  } catch {
    return null;
  }
}

export function aiConfigured() {
  if (!agentdToken()) throw new AiNotReady("服务端没有配置 AGENTD_TOKEN：AI 由 agentd 统一提供");
}

export function agentRequest(o: {
  e: Effective; model: string; system: string; web: boolean; effort: Effective["effort"]; resume?: string; mcpToken: string;
}) {
  const web = o.web ? ["WebSearch", "WebFetch"] : [];
  return {
    label: "mediahub",
    model: o.model,
    // the stable prompt (changes only with 隐藏内容): rendered every request, not frozen into the session
    systemPrompt: { type: "custom" as const, prompt: o.system, snapshot: false },
    tools: web, // built-in tools: only web search / fetch
    allowedTools: ["mcp__mediahub__*", ...web],
    mcpServers: { mediahub: { type: "http" as const, url: `http://127.0.0.1:${config.port}/internal/mcp/${o.mcpToken}` } },
    maxTurns: 30,
    includePartialMessages: true,
    ...(o.effort === "off"
      ? { thinking: { type: "disabled" as const } }
      : { thinking: { type: "adaptive" as const, display: "summarized" as const }, effort: o.effort }),
    ...(o.resume ? { resume: o.resume } : {}),
  };
}

/** query() through agentd: the same SDK messages, in order; aborting stops the turn there too. */
export async function* agentQuery(prompt: string, options: ReturnType<typeof agentRequest>, abort: AbortController): AsyncGenerator<SDKMessage> {
  try {
    for await (const m of query({ url: agentdUrl(), token: agentdToken(), request: { prompt, ...options }, signal: abort.signal })) yield m as SDKMessage;
  } catch (e) {
    if (e instanceof AgentdError && e.status === 0 && !abort.signal.aborted) throw new Error(`连不上 agentd（${e.message}）`);
    throw e;
  }
}
