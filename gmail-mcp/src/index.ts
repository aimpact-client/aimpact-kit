import { createMcpHandler } from "@modelcontextprotocol/server";
import { Gmail, type GoogleCredentials } from "./gmail.ts";
import { buildServer } from "./server.ts";

export interface Env extends GoogleCredentials {
  MCP_AUTH_TOKEN: string;
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    const { pathname } = new URL(request.url);
    if (pathname === "/healthz") return new Response("ok");
    if (pathname !== "/mcp") return new Response(null, { status: 404 });
    if (!(await authorized(request, env.MCP_AUTH_TOKEN))) {
      return new Response(null, { status: 401, headers: { "WWW-Authenticate": "Bearer" } });
    }
    return createMcpHandler(() => buildServer(new Gmail(env))).fetch(request);
  },
};

async function authorized(request: Request, token: string): Promise<boolean> {
  const given = request.headers.get("Authorization")?.match(/^Bearer (.+)$/i)?.[1];
  if (!given || !token) return false;
  // Equal-length digests, so that timing reveals neither length nor content.
  const [a, b] = await Promise.all([given, token].map(digest));
  return crypto.subtle.timingSafeEqual(a!, b!);
}

function digest(text: string): Promise<ArrayBuffer> {
  return crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
}
