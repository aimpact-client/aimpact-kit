import { z } from "zod";
import type { Who } from "./access.ts";
import { iconImage, manifest, page } from "./page.ts";

interface Member {
  id: string;
  name: string;
  manages: number;
  owner: number;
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

/** The answer that somebody confirms, and the customer's message they saw last. */
const Confirm = z.strictObject({ version: z.int().min(0), message: z.string() });
const Close = z.strictObject({ closed: z.boolean(), message: z.string() });

// What the admin's computer sends.
const historyId = z.string().regex(/^\d+$/);
const Mailbox = z.strictObject({ address: z.email(), history_id: historyId });
const History = z.strictObject({ history_id: historyId });
const Written = z.strictObject({ draft: z.string().min(1) });
const Mail = z.strictObject({
  subject: z.string(),
  messages: z.array(
    z.strictObject({
      id: z.string().min(1),
      from_shop: z.boolean(),
      from_name: z.string(),
      from_address: z.string(),
      reply_to: z.string(),
      body: z.string(),
      sent_at: z.int(),
    }),
  ),
});

/** Nobody is signed in. */
export const signIn = () => Response.json({ error: "sign_in" }, { status: 401 });

/** Answers a request from somebody whom Access let in. */
export async function answer(request: Request, db: D1Database, who: Who): Promise<Response> {
  const [column, name] = "token" in who ? ["token_id", who.token] : ["email", who.email];
  const me = await db.prepare(`SELECT id, name, manages, parent_id IS NULL AS owner FROM members WHERE ${column} = ?`).bind(name).first<Member>();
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
      return whoami(db, me);
    case "GET /threads":
      return listThreads(db, me, request.headers.get("If-None-Match"));
    case "GET /threads/*":
      return getThread(db, me, path[1]!);
    case "PUT /threads/*/replies/*":
      return body(request, Draft, (draft) => saveDraft(db, me, path[1]!, /^\d+$/.test(path[3]!) ? Number(path[3]) : -1, draft));
    case "PUT /threads/*/replies/*/confirmed":
      return body(request, Confirm, (seen) => confirm(db, me, path[1]!, /^\d+$/.test(path[3]!) ? Number(path[3]) : -1, seen));
    case "PUT /threads/*/closed":
      return body(request, Close, (change) => close(db, me, path[1]!, change));
    case "GET /members":
      return listMembers(db, me);
    case "POST /members":
      return body(request, NewMember, (member) => addMember(db, me, member));
    case "DELETE /members/*":
      return removeMember(db, me, path[1]!);
    case "PUT /members/*/queues/*":
      return setAccess(db, me, path[1]!, path[3]!, true);
    case "DELETE /members/*/queues/*":
      return setAccess(db, me, path[1]!, path[3]!, false);
  }
  if (!me.owner) return missing();
  switch (route) {
    case "GET /mailbox":
      return getMailbox(db);
    case "PUT /mailbox":
      return body(request, Mailbox, (mailbox) => openMailbox(db, mailbox));
    case "PUT /mail/*":
      return body(request, Mail, (mail) => addMail(db, path[1]!, mail));
    case "PUT /history":
      return body(request, History, ({ history_id }) => caughtUp(db, history_id));
    case "PUT /gmail-drafts/*":
      return body(request, Written, ({ draft }) => draftWritten(db, path[1]!, draft));
  }
  return missing();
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
  const [queues, mailbox] = await db.batch<{ id: string; rev: number; synced_at: number }>([
    db.prepare(`${readable} SELECT id, rev FROM readable ORDER BY id`).bind(me.id),
    db.prepare("SELECT synced_at FROM mailbox"),
  ]);
  const state = new TextEncoder().encode(JSON.stringify([me.id, queues!.results.map(({ id, rev }) => [id, rev])]));
  const etag = `"${new Uint8Array(await crypto.subtle.digest("SHA-256", state)).toHex()}"`;
  // Not in the answer itself, which stays the same while there is no news.
  const synced = mailbox!.results[0]?.synced_at;
  const headers = { ETag: etag, "Cache-Control": "private, no-cache", ...(synced && { "Synced-At": String(synced) }) };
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
    db.prepare("SELECT id, from_name AS sender, from_shop, body, sent_at FROM messages WHERE thread_id = ? ORDER BY sent_at, id").bind(id),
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

/**
 * Sends an answer on its way to Gmail. It answers the message that the person
 * saw last: one that came meanwhile must not get an answer nobody meant for it.
 */
async function confirm(db: D1Database, me: Member, id: string, n: number, seen: z.infer<typeof Confirm>): Promise<Response> {
  const [confirmed, , , ...read] = await db.batch<Record<string, unknown>>([
    db
      .prepare(
        `${readable}
         INSERT INTO gmail_drafts (message_id, text)
         SELECT c.asks, r.draft
         FROM conversations c JOIN readable q ON q.id = c.queue_id JOIN replies r ON r.thread_id = c.id
         WHERE c.id = ?2 AND r.n = ?3 AND r.version = ?4 AND c.asks = ?5 AND c.state = 'open'
           AND c.reply_to <> '' AND trim(r.draft, char(9, 10, 13, 32, 12288)) <> ''`,
      )
      .bind(me.id, id, n, seen.version, seen.message),
    db.prepare("INSERT INTO log (member_id, action, target) SELECT ?, 'confirm', ? WHERE changes() = 1").bind(me.id, `${id} ${n}`),
    db.prepare("UPDATE threads SET chosen = ? WHERE id = ? AND changes() = 1").bind(n, id),
    ...selectThread(db, me, id),
  ]);
  const thread = asThread(read);
  if (!thread?.replies[n]) return missing();
  return Response.json(thread, { status: confirmed!.meta.changes ? 200 : 409 });
}

/** Closes a conversation or opens it again. An answer on its way to Gmail waits until then. */
async function close(db: D1Database, me: Member, id: string, change: z.infer<typeof Close>): Promise<Response> {
  const [changed, , ...read] = await db.batch<Record<string, unknown>>([
    db
      .prepare(
        `${readable}
         UPDATE threads SET closed_at = CASE WHEN ?3 THEN coalesce(closed_at, unixepoch()) END
         WHERE id = ?2 AND EXISTS (
           SELECT 1 FROM conversations c JOIN readable r ON r.id = c.queue_id WHERE c.id = ?2 AND c.asks = ?4)`,
      )
      .bind(me.id, id, change.closed ? 1 : 0, change.message),
    db.prepare("INSERT INTO log (member_id, action, target) SELECT ?, ?, ? WHERE changes() = 1").bind(me.id, change.closed ? "close" : "reopen", id),
    ...selectThread(db, me, id),
  ]);
  const thread = asThread(read);
  return thread ? Response.json(thread, { status: changed!.meta.changes ? 200 : 409 }) : missing();
}

/** How far the mailbox is read, and the answers that wait to be written to it. */
async function getMailbox(db: D1Database): Promise<Response> {
  const [mailbox, drafts] = await db.batch<Record<string, unknown>>([
    db.prepare("SELECT address, history_id, synced_at FROM mailbox"),
    // `earlier` are the drafts written before in the same conversation. One that
    // nobody sent or changed is still in Gmail, and the new one takes its place.
    db.prepare(
      `SELECT g.message_id, c.id AS thread_id, g.text, (
         SELECT json_group_array(json_object('draft', e.draft, 'text', e.text)) FROM messages m JOIN gmail_drafts e ON e.message_id = m.id
         WHERE m.thread_id = c.id AND e.done_at IS NOT NULL) AS earlier
       FROM gmail_drafts g JOIN messages q ON q.id = g.message_id JOIN conversations c ON c.id = q.thread_id
       WHERE g.done_at IS NULL AND c.asks = g.message_id AND c.state = 'queued'`,
    ),
  ]);
  if (!mailbox!.results[0]) return missing();
  return Response.json({
    ...mailbox!.results[0],
    drafts: drafts!.results.map((draft) => ({ ...draft, earlier: JSON.parse(draft.earlier as string) })),
  });
}

/**
 * Takes the company's mailbox, to read what comes from now on. Its queue is open
 * to nobody, so only the owner reads the mail until they open it to somebody.
 */
async function openMailbox(db: D1Database, mailbox: z.infer<typeof Mailbox>): Promise<Response> {
  const queue = crypto.randomUUID();
  await db.batch([
    db.prepare("INSERT INTO queues (id, name) SELECT ?, ? WHERE NOT EXISTS (SELECT 1 FROM mailbox)").bind(queue, mailbox.address),
    db
      .prepare("INSERT INTO mailbox (address, queue_id, history_id, synced_at) SELECT ?, ?, ?, unixepoch() WHERE changes() = 1")
      .bind(mailbox.address, queue, mailbox.history_id),
  ]);
  const taken = await db.prepare("SELECT 1 FROM mailbox WHERE address = ?").bind(mailbox.address).first();
  return taken ? getMailbox(db) : Response.json({ error: "other_mailbox" }, { status: 409 });
}

/** Adds the messages of a Gmail thread that are not here yet. */
async function addMail(db: D1Database, id: string, mail: z.infer<typeof Mail>): Promise<Response> {
  if (!(await db.prepare("SELECT 1 FROM mailbox").first())) return missing();
  await db.batch([
    db.prepare("INSERT INTO threads (id, queue_id, subject) SELECT ?, queue_id, ? FROM mailbox WHERE true ON CONFLICT DO NOTHING").bind(id, mail.subject),
    // For people to answer in their own words.
    db.prepare("INSERT INTO replies (thread_id, n, direction, draft) SELECT ?, 0, '', '' WHERE changes() = 1").bind(id),
    // As one value, since D1 limits how many a statement and a request can have.
    db
      .prepare(
        `INSERT INTO messages (id, thread_id, from_shop, from_name, from_address, reply_to, body, sent_at)
         SELECT value ->> 'id', ?, value ->> 'from_shop', value ->> 'from_name', value ->> 'from_address', value ->> 'reply_to', value ->> 'body', value ->> 'sent_at'
         FROM json_each(?) WHERE true ON CONFLICT DO NOTHING`,
      )
      .bind(id, JSON.stringify(mail.messages)),
  ]);
  return new Response(null, { status: 204 });
}

/** Nothing is left to read up to this change in Gmail. */
async function caughtUp(db: D1Database, history: string): Promise<Response> {
  const { meta } = await db.prepare("UPDATE mailbox SET history_id = ?, synced_at = unixepoch()").bind(history).run();
  return meta.changes ? new Response(null, { status: 204 }) : missing();
}

/** An answer is in Gmail. Saying so twice changes nothing. */
async function draftWritten(db: D1Database, message: string, draft: string): Promise<Response> {
  const [, found] = await db.batch([
    db.prepare("UPDATE gmail_drafts SET draft = ?, done_at = unixepoch() WHERE message_id = ? AND done_at IS NULL").bind(draft, message),
    db.prepare("SELECT 1 FROM gmail_drafts WHERE message_id = ?").bind(message),
  ]);
  return found!.results.length ? new Response(null, { status: 204 }) : missing();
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
