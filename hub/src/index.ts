import { z } from "zod";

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
      case "GET /me":
        return whoami(env.DB, me);
      case "GET /threads":
        return listThreads(env.DB, me);
      case "GET /threads/*":
        return getThread(env.DB, me, path[1]!);
      case "PUT /threads/*/draft":
        return body(request, Draft, (draft) => saveDraft(env.DB, me, path[1]!, draft));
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
  const parsed = schema.safeParse(await request.json().catch(() => undefined));
  return parsed.success ? then(parsed.data) : Response.json({ error: "invalid" }, { status: 400 });
}

async function whoami(db: D1Database, me: Member): Promise<Response> {
  const { results } = await db
    .prepare("SELECT q.id, q.name FROM readable r JOIN queues q ON q.id = r.queue_id WHERE r.member_id = ? ORDER BY q.name")
    .bind(me.id)
    .all();
  return Response.json({ id: me.id, name: me.name, manages: me.manages === 1, queues: results });
}

async function listThreads(db: D1Database, me: Member): Promise<Response> {
  const { results } = await db
    .prepare(
      `SELECT t.id, t.queue_id AS queue, t.sender, t.subject, t.received_at, t.version
       FROM threads t JOIN readable r ON r.queue_id = t.queue_id
       WHERE r.member_id = ? ORDER BY t.received_at DESC LIMIT 200`,
    )
    .bind(me.id)
    .all();
  return Response.json({ threads: results });
}

function findThread(db: D1Database, me: Member, id: string) {
  return db
    .prepare(
      `SELECT t.id, t.queue_id AS queue, t.sender, t.subject, t.body, t.draft, t.version, t.received_at
       FROM threads t JOIN readable r ON r.queue_id = t.queue_id
       WHERE r.member_id = ? AND t.id = ?`,
    )
    .bind(me.id, id)
    .first();
}

async function getThread(db: D1Database, me: Member, id: string): Promise<Response> {
  const thread = await findThread(db, me, id);
  return thread ? Response.json(thread) : missing();
}

/** Saves a draft written over the version it names, and never over a newer one. */
async function saveDraft(db: D1Database, me: Member, id: string, draft: z.infer<typeof Draft>): Promise<Response> {
  const [saved] = await db.batch([
    db
      .prepare(
        `UPDATE threads SET draft = ?, version = version + 1
         WHERE id = ? AND version = ? AND queue_id IN (SELECT queue_id FROM readable WHERE member_id = ?)`,
      )
      .bind(draft.text, id, draft.version, me.id),
    db.prepare("INSERT INTO log (member_id, action, target) SELECT ?, 'draft', ? WHERE changes() = 1").bind(me.id, id),
  ]);
  const thread = await findThread(db, me, id);
  if (!thread) return missing();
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
      `SELECT 1 FROM below b JOIN readable r ON r.member_id = b.member_id
       WHERE b.member_id = ? AND b.id = ? AND r.queue_id = ?`,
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
