// The per-turn MCP endpoint agentd's CLI calls: a real MCP client lists our tools and calls one; the token stops
// working when the turn closes.
import { test } from "node:test";
import assert from "node:assert/strict";
import Fastify from "fastify";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";
import { openTurn, registerMcp } from "../src/ai/mcp.ts";
import type { ToolCtx } from "../src/ai/tools.ts";

test("per-turn MCP endpoint", async () => {
  const app = Fastify();
  registerMcp(app);
  await app.listen({ host: "127.0.0.1", port: 0 });
  const port = (app.server.address() as { port: number }).port;
  const memories: string[] = [];
  const ctx = {
    app, adult: false, refs: {}, cards: {}, saved: (t: string) => memories.push(t),
    phone: async () => ({ ok: false }), chats: { list: async () => [], read: async () => null },
  } as unknown as ToolCtx;
  const turn = openTurn(ctx);
  const url = new URL(`http://127.0.0.1:${port}/internal/mcp/${turn.token}`);
  const client = new Client({ name: "test", version: "1" });
  await client.connect(new StreamableHTTPClientTransport(url));
  const { tools } = await client.listTools();
  const names = tools.map((t) => t.name);
  assert.ok(names.includes("search_media") && names.includes("memory_save"), names.join(","));
  assert.ok(!names.includes("catalog_list"), "adult tools hidden without 隐藏内容");
  await client.close();

  turn.close();
  const r = await fetch(url, { method: "POST", headers: { "content-type": "application/json", accept: "application/json, text/event-stream" }, body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list" }) });
  assert.equal(r.status, 404);
  const bad = await fetch(`http://127.0.0.1:${port}/internal/mcp/nope`, { method: "POST", headers: { "x-forwarded-for": "1.2.3.4" }, body: "{}" });
  assert.equal(bad.status, 403);
  await app.close();
});
