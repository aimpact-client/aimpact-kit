import { z } from "zod";
import { iconImage, manifest, page } from "./page.ts";

export interface Env {
  DB: D1Database;
}

interface Member {
  id: string;
  name: string;
  manages: number;
}

/**
 * The answer for what does not exist and for what the member may not know
 * about. The two must stay the same, or a guess would tell them apart.
 */
const missing = () => Response.json({ error: "not_found" }, { status: 404 });

/**
 * Starts a statement with `readable`, the queues the member bound to ?1 can
 * read. The owner reads all of them. Anybody else needs a grant, and so does
 * everybody between them and the owner: nobody reads more than the level above,
 * and taking a queue from a manager takes it from everybody below as well.
 */
const readable = `
  WITH RECURSIVE up (id, parent_id) AS (
    SELECT id, parent_id FROM members WHERE id = ?1
    UNION
    SELECT m.id, m.parent_id FROM up JOIN members m ON m.id = up.parent_id
  ),
  readable (id, name, rev) AS (
    SELECT q.id, q.name, q.rev FROM queues q
    WHERE EXISTS (SELECT 1 FROM up) AND NOT EXISTS (
      SELECT 1 FROM up
      WHERE up.parent_id IS NOT NULL
        AND NOT EXISTS (SELECT 1 FROM grants g WHERE g.member_id = up.id AND g.queue_id = q.id)
    )
  )`;

const Draft = z.strictObject({ text: z.string().max(100_000), version: z.int().min(0) });
const NewMember = z.strictObject({
  email: z.email(),
  name: z.string().min(1).max(200),
  under: z.string().optional(),
  manages: z.boolean().default(false),
});

export default {
  async fetch(request: Request, env: Env, ctx: Pick<ExecutionContext, "access">): Promise<Response> {
    // Cloudflare Access signs people in. Without it in front, nobody gets in.
    const find = memberOf(env.DB, await ctx.access?.getIdentity());
    if (!find) return Response.json({ error: "sign_in" }, { status: 401 });
    const me = await find.first<Member>();
    if (!me) return Response.json({ error: "not_a_member" }, { status: 403 });

    let path: string[];
    try {
      path = new URL(request.url).pathname.split("/").slice(1).map(decodeURIComponent);
    } catch {
      return missing();
    }
    const route = `${request.method} /${path.map((part, i) => (i % 2 ? "*" : part)).join("/")}`;
    switch (route) {
      case "GET /":
        return page();
      case "GET /manifest.webmanifest":
        return manifest();
      case "GET /icon.png":
        return iconImage();
      case "GET /me":
        return whoami(env.DB, me);
      case "GET /threads":
        return listThreads(env.DB, me, request.headers.get("If-None-Match"));
      case "GET /threads/*":
        return getThread(env.DB, me, path[1]!);
      case "PUT /threads/*/replies/*":
        return body(request, Draft, (draft) => saveDraft(env.DB, me, path[1]!, /^\d+$/.test(path[3]!) ? Number(path[3]) : -1, draft));
      case "GET /members":
        return listMembers(env.DB, me);
      case "POST /members":
        return body(request, NewMember, (member) => addMember(env.DB, me, member));
      case "DELETE /members/*":
        return removeMember(env.DB, me, path[1]!);
      case "PUT /members/*/queues/*":
        return setAccess(env.DB, me, path[1]!, path[3]!, true);
      case "DELETE /members/*/queues/*":
        return setAccess(env.DB, me, path[1]!, path[3]!, false);
    }
    return missing();
  },
};

/**
 * Looks up who Access let in: a person by their address, or the admin's
 * computer by its service token. The two fields of a token are documented for
 * Access's own get-identity, which getIdentity() is said to match; no real
 * account has confirmed it yet. Without them a token is turned away.
 */
function memberOf(db: D1Database, identity: CloudflareAccessIdentity | undefined): D1PreparedStatement | undefined {
  const token = identity?.service_token_status === true;
  const name = token ? identity.service_token_id : identity?.email;
  if (typeof name !== "string" || !name) return undefined;
  return db.prepare(`SELECT id, name, manages FROM members WHERE ${token ? "token_id" : "email"} = ?`).bind(name);
}

async function body<T>(request: Request, schema: z.ZodType<T>, then: (value: T) => Promise<Response>): Promise<Response> {
  // A page elsewhere can post plain text with the member's cookie, but not JSON.
  if (!request.headers.get("Content-Type")?.startsWith("application/json")) {
    return Response.json({ error: "invalid" }, { status: 415 });
  }
  const parsed = schema.safeParse(await request.json().catch(() => undefined));
  return parsed.success ? then(parsed.data) : Response.json({ error: "invalid" }, { status: 400 });
}

async function whoami(db: D1Database, me: Member): Promise<Response> {
  const { results } = await db.prepare(`${readable} SELECT id, name FROM readable ORDER BY name`).bind(me.id).all();
  return Response.json({ id: me.id, name: me.name, manages: me.manages === 1, queues: results });
}

/** The mail without its text. Clients ask every few seconds, so no news must cost little. */
async function listThreads(db: D1Database, me: Member, known: string | null): Promise<Response> {
  const queues = await db.prepare(`${readable} SELECT id, rev FROM readable ORDER BY id`).bind(me.id).all<{ id: string; rev: number }>();
  const state = new TextEncoder().encode(JSON.stringify([me.id, queues.results.map(({ id, rev }) => [id, rev])]));
  const etag = `"${new Uint8Array(await crypto.subtle.digest("SHA-256", state)).toHex()}"`;
  const headers = { ETag: etag, "Cache-Control": "private, no-cache" };
  // Cloudflare marks a tag as weak when it compresses the answer.
  if (known?.replace(/^W\//, "") === etag) return new Response(null, { status: 304, headers });
  const { results } = await db
    .prepare(
      `${readable}
       SELECT c.id, c.queue_id AS queue, c.sender, c.subject, c.intent, c.need, c.mood, c.received_at, c.state
       FROM readable r JOIN conversations c ON c.queue_id = r.id
       WHERE c.closed_at IS NULL
       ORDER BY c.last_at DESC LIMIT 500`,
    )
    .bind(me.id)
    .all();
  return Response.json({ threads: results }, { headers });
}

/** The statements that read a thread, to run in one batch and give to `asThread`. */
function selectThread(db: D1Database, me: Member, id: string): D1PreparedStatement[] {
  return [
    db
      .prepare(
        `${readable}
         SELECT c.id, c.queue_id AS queue, c.sender, c.reply_to, c.subject, c.intent, c.need, c.mood, c.received_at, c.state, c.chosen
         FROM conversations c JOIN readable r ON r.id = c.queue_id WHERE c.id = ?2`,
      )
      .bind(me.id, id),
    db.prepare("SELECT direction, draft, version FROM replies WHERE thread_id = ? ORDER BY n").bind(id),
    db.prepare("SELECT from_name AS sender, from_shop, body, sent_at FROM messages WHERE thread_id = ? ORDER BY sent_at, id").bind(id),
  ];
}

function asThread([threads, replies, messages]: D1Result<Record<string, unknown>>[]) {
  const thread = threads!.results[0];
  return (
    thread && {
      ...thread,
      messages: messages!.results.map(({ from_shop, ...message }) => ({ ...message, from_shop: from_shop === 1 })),
      replies: replies!.results,
    }
  );
}

async function getThread(db: D1Database, me: Member, id: string): Promise<Response> {
  const thread = asThread(await db.batch(selectThread(db, me, id)));
  return thread ? Response.json(thread) : missing();
}

/**
 * Saves a draft written over the version it names, and never over a newer one
 * or once an answer is confirmed.
 * The thread is read back in the same transaction: with somebody else's later
 * save in the answer, the client would take that version for its own and write
 * over it.
 */
async function saveDraft(db: D1Database, me: Member, id: string, n: number, draft: z.infer<typeof Draft>): Promise<Response> {
  const [saved, , , ...read] = await db.batch<Record<string, unknown>>([
    db
      .prepare(
        `${readable}
         UPDATE replies SET draft = ?4, version = version + 1
         WHERE thread_id = ?2 AND n = ?3 AND version = ?5
           AND EXISTS (SELECT 1 FROM conversations c JOIN readable r ON r.id = c.queue_id WHERE c.id = ?2 AND c.state = 'open')`,
      )
      .bind(me.id, id, n, draft.text, draft.version),
    db.prepare("INSERT INTO log (member_id, action, target) SELECT ?, 'draft', ? WHERE changes() = 1").bind(me.id, `${id} ${n}`),
    db.prepare("UPDATE threads SET chosen = ? WHERE id = ? AND changes() = 1").bind(n, id),
    ...selectThread(db, me, id),
  ]);
  const thread = asThread(read);
  if (!thread?.replies[n]) return missing();
  return Response.json(thread, { status: saved!.meta.changes ? 200 : 409 });
}

/** The member and everybody below. Who is above is not theirs to know. */
async function listMembers(db: D1Database, me: Member): Promise<Response> {
  const { results } = await db
    .prepare(
      `SELECT m.id, m.name, m.email, m.parent_id AS under FROM below b JOIN members m ON m.id = b.id
       WHERE b.member_id = ? ORDER BY m.name`,
    )
    .bind(me.id)
    .all();
  return Response.json({ me: me.id, below: results });
}

async function addMember(db: D1Database, me: Member, member: z.infer<typeof NewMember>): Promise<Response> {
  if (!me.manages) return missing();
  const id = crypto.randomUUID();
  const under = member.under ?? me.id;
  const [added] = await db.batch([
    db
      .prepare(
        `INSERT INTO members (id, email, name, parent_id, manages)
         SELECT ?1, ?2, ?3, ?4, ?5
         WHERE ?4 = ?6 OR EXISTS (SELECT 1 FROM below WHERE member_id = ?6 AND id = ?4)
         ON CONFLICT (email) DO NOTHING`,
      )
      .bind(id, member.email, member.name, under, member.manages ? 1 : 0, me.id),
    db.prepare("INSERT INTO log (member_id, action, target) SELECT ?, 'add_member', ? WHERE changes() = 1").bind(me.id, id),
  ]);
  return added!.meta.changes ? Response.json({ id }, { status: 201 }) : missing();
}

/**
 * Removes somebody below. Whoever was under them moves up a level, and first
 * loses the queues the removed member could not read: those were closed to
 * them, and a shorter way to the owner must not open them again.
 */
async function removeMember(db: D1Database, me: Member, id: string): Promise<Response> {
  if (!me.manages) return missing();
  const mine = "EXISTS (SELECT 1 FROM below WHERE member_id = ?1 AND id = ?2)";
  const run = (sql: string) => db.prepare(`${sql} AND ${mine}`).bind(me.id, id);
  const results = await db.batch([
    run(`DELETE FROM grants WHERE member_id IN (SELECT id FROM below WHERE member_id = ?2)
         AND queue_id NOT IN (SELECT queue_id FROM grants WHERE member_id = ?2)`),
    run("UPDATE members SET parent_id = (SELECT parent_id FROM members WHERE id = ?2) WHERE parent_id = ?2"),
    run("DELETE FROM grants WHERE member_id = ?2"),
    run("DELETE FROM members WHERE id = ?2"),
    db.prepare("INSERT INTO log (member_id, action, target) SELECT ?, 'remove_member', ? WHERE changes() = 1").bind(me.id, id),
  ]);
  return results[3]!.meta.changes ? new Response(null, { status: 204 }) : missing();
}

/** Opens a queue to somebody below, or closes it. Only what one reads oneself can be opened. */
async function setAccess(db: D1Database, me: Member, member: string, queue: string, open: boolean): Promise<Response> {
  const allowed = "SELECT 1 FROM below b JOIN readable r ON r.id = ?3 WHERE b.member_id = ?1 AND b.id = ?2";
  const run = (sql: string) => db.prepare(`${readable} ${sql}`).bind(me.id, member, queue);
  const [found] = await db.batch([
    run(allowed),
    run(
      open
        ? `INSERT INTO grants (member_id, queue_id) SELECT ?2, ?3 WHERE EXISTS (${allowed}) ON CONFLICT DO NOTHING`
        : `DELETE FROM grants WHERE member_id = ?2 AND queue_id = ?3 AND EXISTS (${allowed})`,
    ),
    db
      .prepare("INSERT INTO log (member_id, action, target) SELECT ?, ?, ? WHERE changes() = 1")
      .bind(me.id, open ? "open_queue" : "close_queue", `${member} ${queue}`),
  ]);
  return found!.results.length ? new Response(null, { status: 204 }) : missing();
}
