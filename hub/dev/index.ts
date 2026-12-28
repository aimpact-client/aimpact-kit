/**
 * The hub on this computer, with made-up mail and without Cloudflare Access:
 * whoever asks says who they are, with ?as=<address> in a browser or an X-As
 * header. It is a Worker of its own so that none of this can be deployed.
 */
import hub, { type Env } from "../src/index.ts";
import schema from "../migrations/0001_init.sql";
import seed from "./seed.sql";

let ready: Promise<unknown> | undefined;

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    const url = new URL(request.url);
    if (!["localhost", "127.0.0.1"].includes(url.hostname)) return new Response(null, { status: 403 });
    await (ready ??= prepare(env.DB));

    const as = url.searchParams.get("as");
    if (as) {
      return new Response(null, { status: 302, headers: { Location: "/", "Set-Cookie": `as=${encodeURIComponent(as)}; Path=/; HttpOnly; SameSite=Strict` } });
    }
    const cookie = request.headers.get("Cookie")?.match(/(?:^|; )as=([^;]+)/)?.[1];
    const email = request.headers.get("X-As") ?? (cookie && decodeURIComponent(cookie));
    const access = email ? { aud: "dev", getIdentity: async () => ({ email }) } : undefined;
    return hub.fetch(request, env, { access } as unknown as ExecutionContext);
  },
};

async function prepare(db: D1Database): Promise<void> {
  if (await db.prepare("SELECT 1 FROM sqlite_master WHERE name = 'members'").first()) return;
  await db.batch([...statements(schema), ...statements(seed)].map((sql) => db.prepare(sql)));
}

/** Splits at the semicolons that end a line, and keeps a trigger whole. */
function statements(sql: string): string[] {
  return sql
    .replace(/--.*$/gm, "")
    .split(/;\s*$(?!\s*END)/m)
    .map((statement) => statement.trim())
    .filter(Boolean);
}
