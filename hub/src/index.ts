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
    const email = (await ctx.access?.getIdentity())?.email;
    if (!email) return Response.json({ error: "sign_in" }, { status: 401 });
    const me = await env.DB.prepare("SELECT id, name, manages FROM members WHERE email = ?").bind(email).first<Member>();
    if (!me) return Response.json({ error: "not_a_member" }, { status: 403 });

    const path = new URL(request.url).pathname.split("/").slice(1);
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
        return body(request, Draft, (draft) => saveDraft(env.DB, me, path[1]!, Number(path[3]), draft));
      case "GET /members":
        return listMembers(env.DB, me);
      case "POST /members":
        return body(request, NewMember, (member) => addMember(env.DB, me, member));
      case "PUT /members/*/queues/*":
        return setAccess(env.DB, me, path[1]!, path[3]!, true);
      case "DELETE /members/*/queues/*":
        return setAccess(env.DB, me, path[1]!, path[3]!, false);
    }
    return missing();
  },
};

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
       SELECT t.id, t.queue_id AS queue, t.sender, t.subject, t.intent, t.need, t.mood, t.received_at, t.drafted
       FROM readable r JOIN threads t ON t.queue_id = r.id
       ORDER BY t.received_at DESC LIMIT 500`,
    )
    .bind(me.id)
    .all();
  return Response.json({ threads: results.map((t) => ({ ...t, drafted: t.drafted === 1 })) }, { headers });
}

async function findThread(db: D1Database, me: Member, id: string) {
  const [threads, replies] = await db.batch([
    db
      .prepare(
        `${readable}
         SELECT t.id, t.queue_id AS queue, t.sender, t.reply_to, t.subject, t.intent, t.need, t.mood, t.body, t.received_at, t.drafted, t.chosen
         FROM threads t JOIN readable r ON r.id = t.queue_id WHERE t.id = ?2`,
      )
      .bind(me.id, id),
    db.prepare("SELECT direction, draft, version FROM replies WHERE thread_id = ? ORDER BY n").bind(id),
  ]);
  const thread = threads!.results[0] as Record<string, unknown> | undefined;
  return thread && { ...thread, drafted: thread.drafted === 1, replies: replies!.results };
}

async function getThread(db: D1Database, me: Member, id: string): Promise<Response> {
  const thread = await findThread(db, me, id);
  return thread ? Response.json(thread) : missing();
}

/** Saves a draft written over the version it names, and never over a newer one. */
async function saveDraft(db: D1Database, me: Member, id: string, n: number, draft: z.infer<typeof Draft>): Promise<Response> {
  const [saved] = await db.batch([
    db
      .prepare(
        `${readable}
         UPDATE replies SET draft = ?4, version = version + 1
         WHERE thread_id = ?2 AND n = ?3 AND version = ?5
           AND EXISTS (SELECT 1 FROM threads t JOIN readable r ON r.id = t.queue_id WHERE t.id = ?2 AND t.drafted = 0)`,
      )
      .bind(me.id, id, n, draft.text, draft.version),
    db.prepare("INSERT INTO log (member_id, action, target) SELECT ?, 'draft', ? WHERE changes() = 1").bind(me.id, `${id} ${n}`),
    db.prepare("UPDATE threads SET chosen = ? WHERE id = ? AND changes() = 1").bind(n, id),
  ]);
  const thread = await findThread(db, me, id);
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

/** Opens a queue to somebody below, or closes it. Only what one reads oneself can be opened. */
async function setAccess(db: D1Database, me: Member, member: string, queue: string, open: boolean): Promise<Response> {
  const allowed = await db
    .prepare(
      `${readable}
       SELECT 1 FROM below b JOIN readable r ON r.id = ?3 WHERE b.member_id = ?1 AND b.id = ?2`,
    )
    .bind(me.id, member, queue)
    .first();
  if (!allowed) return missing();
  await db.batch([
    open
      ? db.prepare("INSERT INTO grants (member_id, queue_id) VALUES (?, ?) ON CONFLICT DO NOTHING").bind(member, queue)
      : db.prepare("DELETE FROM grants WHERE member_id = ? AND queue_id = ?").bind(member, queue),
    db.prepare("INSERT INTO log (member_id, action, target) VALUES (?, ?, ?)").bind(me.id, open ? "open_queue" : "close_queue", `${member} ${queue}`),
  ]);
  return new Response(null, { status: 204 });
}
