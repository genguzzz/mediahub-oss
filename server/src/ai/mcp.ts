// Our tools for agentd's CLI: an MCP endpoint per turn, /internal/mcp/<token> (Streamable HTTP, stateless).
// A token lives as long as its turn and maps to that turn's ToolCtx (refs, cards, phone round trips), so the
// tools behave exactly as when the SDK ran in this process. Only 127.0.0.1 may call it (nginx also refuses
// /internal/ from outside).
import { randomBytes } from "node:crypto";
import type { FastifyInstance } from "fastify";
import { StreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/streamableHttp.js";
import { mcpServer, type ToolCtx } from "./tools.ts";

const turns = new Map<string, ToolCtx>();

/** Registers a turn's tools; returns its token and a function that retires it. */
export function openTurn(ctx: ToolCtx): { token: string; close: () => void } {
  const token = randomBytes(24).toString("base64url");
  turns.set(token, ctx);
  return { token, close: () => turns.delete(token) };
}

const local = (ip: string) => ip === "127.0.0.1" || ip === "::1" || ip === "::ffff:127.0.0.1";

export function registerMcp(app: FastifyInstance) {
  app.all<{ Params: { token: string } }>("/internal/mcp/:token", async (req, reply) => {
    const ctx = turns.get(req.params.token);
    if (!local(req.socket.remoteAddress ?? "") || req.headers["x-real-ip"] || req.headers["x-forwarded-for"]) return reply.code(403).send({ error: "forbidden" });
    if (!ctx) return reply.code(404).send({ error: "turn is over" });
    if (req.method !== "POST") return reply.code(405).header("allow", "POST").send({ error: "stateless: POST only" });
    // a fresh server + transport per request (stateless mode): the SDK's McpServer serves one transport at a time
    const server = mcpServer(ctx).instance;
    const transport = new StreamableHTTPServerTransport({ sessionIdGenerator: undefined, enableJsonResponse: true });
    reply.hijack();
    reply.raw.on("close", () => {
      void transport.close();
      void server.close();
    });
    await server.connect(transport);
    await transport.handleRequest(req.raw, reply.raw, req.body);
  });
}
