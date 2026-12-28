import { applyD1Migrations, type D1Migration } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { exportJWK, generateKeyPair, SignJWT } from "jose";
import { beforeEach, expect, test, vi } from "vitest";
import type { Who } from "../src/access.ts";
import { answer } from "../src/hub.ts";
import hub from "../src/index.ts";

const { DB, MIGRATIONS } = env as unknown as { DB: D1Database; MIGRATIONS: D1Migration[] };

/** Calls the hub for somebody whom Access let in, by address or as this. */
async function call(who: string | Who, method: string, path: string, body?: unknown, headers: Record<string, string> = {}, db = DB) {
  const request = new Request(`https://hub.test${path}`, {
    method,
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: { ...(body !== undefined && { "Content-Type": "application/json" }), ...headers },
  });
  const response = await answer(request, db, typeof who === "string" ? { email: who } : who);
  const text = await response.text();
  return { status: response.status, etag: response.headers.get("ETag"), text, json: text ? JSON.parse(text) : undefined };
}

const boss = "boss@shop.test";
const ann = "ann@shop.test"; // manages shop A
const amy = "amy@shop.test"; // works for Ann
const bob = "bob@shop.test"; // manages shop B

const shop = "The shop";
const insertMessage = (id: string, thread: string, from: string, body: string, at: number) =>
  `INSERT INTO messages (id, thread_id, from_shop, from_name, from_address, reply_to, body, sent_at)
   VALUES ('${id}', '${thread}', ${from === shop ? 1 : 0}, '${from}', '${from}@example.com', '${from}+reply@example.com', '${body}', ${at})`;
const run = (sql: string) => DB.prepare(sql).run();
const listed = async (email: string, id: string) => (await call(email, "GET", "/threads")).json.threads.find((t: { id: string }) => t.id === id);

const threads = async (email: string) => (await call(email, "GET", "/threads")).json.threads.map((t: { id: string }) => t.id).sort();

beforeEach(async () => {
  await applyD1Migrations(DB, MIGRATIONS);
  await DB.batch(
    [
      "PRAGMA defer_foreign_keys = on",
      "DELETE FROM log", "DELETE FROM grants", "DELETE FROM replies", "DELETE FROM gmail_drafts", "DELETE FROM messages", "DELETE FROM threads", "DELETE FROM mailbox", "DELETE FROM queues", "DELETE FROM members",
      `INSERT INTO members (id, email, name, parent_id, manages) VALUES
        ('boss', '${boss}', 'Secret Boss', NULL, 1), ('ann', '${ann}', 'Ann', 'boss', 1),
        ('amy', '${amy}', 'Amy', 'ann', 0), ('bob', '${bob}', 'Bob', 'boss', 1)`,
      "INSERT INTO queues (id, name) VALUES ('a', 'Shop A'), ('a2', 'Shop A returns'), ('b', 'Shop B'), ('money', 'Secret revenue')",
      "INSERT INTO grants (member_id, queue_id) VALUES ('ann', 'a'), ('ann', 'a2'), ('amy', 'a'), ('bob', 'b')",
      `INSERT INTO threads (id, queue_id, subject, intent, need, mood) VALUES
        ('ta', 'a', 'Size', 'exchange', 'Larger size', 'upset'), ('ta2', 'a2', 'Return', 'return', 'Money back', 'calm'),
        ('tb', 'b', 'Order', 'status', 'Where it is', 'urgent'), ('tm', 'money', 'Secret income', 'other', 'Secret', 'calm')`,
      insertMessage("ma", "ta", "Lin", "Too small", 10),
      insertMessage("ma2", "ta2", "Wu", "Broken", 20),
      insertMessage("mb", "tb", "Chen", "Where is it", 30),
      insertMessage("mm", "tm", "Secret Bank", "Secret amount", 40),
      "INSERT INTO replies (thread_id, n, direction, draft) VALUES ('ta', 0, 'Exchange', 'We will'), ('ta', 1, 'Refund', 'We refund'), ('tm', 0, 'Secret', 'Secret')",
    ].map((sql) => DB.prepare(sql)),
  );
});

test("each level reads what was opened to it", async () => {
  expect(await threads(boss)).toEqual(["ta", "ta2", "tb", "tm"]);
  expect(await threads(ann)).toEqual(["ta", "ta2"]);
  expect(await threads(amy)).toEqual(["ta"]);
  expect(await threads(bob)).toEqual(["tb"]);
});

test("only what Access signed for this hub gets in", async () => {
  const team = "https://shop.cloudflareaccess.com";
  const ours = await generateKeyPair("RS256");
  const stranger = await generateKeyPair("RS256");
  const jwk = { ...(await exportJWK(ours.publicKey)), kid: "1", alg: "RS256" };
  const certs = vi.spyOn(globalThis, "fetch").mockImplementation(async (url) => {
    expect(String(url)).toBe(`${team}/cdn-cgi/access/certs`);
    return Response.json({ keys: [jwk] });
  });
  const token = (claims: Record<string, unknown>, { key = ours.privateKey, issuer = team, audience = "hub", until = "1m" } = {}) =>
    new SignJWT(claims).setProtectedHeader({ alg: "RS256", kid: "1" }).setIssuedAt().setIssuer(issuer).setAudience(audience).setExpirationTime(until).sign(key);
  const me = async (jwt: string | undefined, access: { aud: string } | undefined = { aud: "hub" }, ACCESS_TEAM = team) => {
    const request = new Request("https://hub.test/me", { headers: jwt ? { "Cf-Access-Jwt-Assertion": jwt } : {} });
    const response = await hub.fetch(request, { DB, ACCESS_TEAM }, { access } as unknown as ExecutionContext);
    return { status: response.status, ...(await response.json<{ id?: string }>()) };
  };
  await run("UPDATE members SET token_id = 'sync.access' WHERE id = 'boss'");

  expect(await me(await token({ email: amy, sub: "1" }))).toMatchObject({ status: 200, id: "amy" });
  expect(await me(await token({ common_name: "sync.access", sub: "" }))).toMatchObject({ status: 200, id: "boss" });
  expect((await me(await token({ common_name: "other.access", sub: "" }))).status).toBe(403);
  expect((await me(await token({ email: "stranger@example.com" }))).status).toBe(403);
  expect((await me(await token({ sub: "" }))).status).toBe(401);
  expect((await me(undefined)).status).toBe(401);

  const boss1 = { email: boss };
  const withoutAccess = await hub.fetch(new Request("https://hub.test/me", { headers: { "Cf-Access-Jwt-Assertion": await token(boss1) } }), { DB, ACCESS_TEAM: team }, {} as ExecutionContext);
  expect(withoutAccess.status).toBe(401);
  await expect(me(await token(boss1, { key: stranger.privateKey }))).rejects.toThrow(/signature/);
  await expect(me(await token(boss1, { issuer: "https://other.cloudflareaccess.com" }))).rejects.toThrow(/"iss"/);
  await expect(me(await token(boss1, { audience: "another app" }))).rejects.toThrow(/"aud"/);
  await expect(me(await token(boss1, { until: "-1m" }))).rejects.toThrow(/"exp"/);
  await expect(me(await token(boss1), { aud: "hub" }, "")).rejects.toThrow();
  certs.mockRestore();
});

test("only the owner has a token, and nobody is shown it", async () => {
  await run("UPDATE members SET token_id = 'sync.access' WHERE id = 'boss'");
  expect((await call({ token: "sync.access" }, "GET", "/me")).json).toMatchObject({ id: "boss", queues: { length: 4 } });
  await expect(run("UPDATE members SET token_id = 'ann.access' WHERE id = 'ann'")).rejects.toThrow(/CHECK/);
  expect((await call(boss, "GET", "/members")).text).not.toContain("sync.access");
});

test("what is above looks the same as what does not exist", async () => {
  const pairs: [string, string, string, unknown?][] = [
    ["GET", "/threads/tm", "/threads/nothing"],
    ["PUT", "/threads/tm/replies/0", "/threads/nothing/replies/0", { text: "x", version: 0 }],
    ["PUT", "/members/amy/queues/money", "/members/amy/queues/nothing"],
    ["PUT", "/members/boss/queues/a", "/members/nobody/queues/a"],
    ["DELETE", "/members/bob/queues/b", "/members/nobody/queues/b"],
  ];
  for (const [method, hidden, absent, body] of pairs) {
    const a = await call(ann, method, hidden, body);
    expect(a.status, hidden).toBe(404);
    expect(a, hidden).toEqual(await call(ann, method, absent, body));
  }
  expect(await DB.prepare("SELECT draft FROM replies WHERE thread_id = 'tm'").first("draft")).toBe("Secret");
});

test("no answer names anybody or anything above", async () => {
  for (const path of ["/me", "/threads", "/threads/ta", "/members"]) {
    const { status, text } = await call(amy, "GET", path);
    expect(status, path).toBe(200);
    expect(text, path).not.toMatch(/secret|boss|ann|bob|shop b|returns/i);
  }
  expect((await call(ann, "GET", "/members")).json.below.map((m: { id: string }) => m.id)).toEqual(["amy"]);
});

test("the level above opens and closes queues, and closing reaches everybody below", async () => {
  expect((await call(ann, "PUT", "/members/amy/queues/a2")).status).toBe(204);
  expect(await threads(amy)).toEqual(["ta", "ta2"]);

  expect((await call(boss, "DELETE", "/members/ann/queues/a")).status).toBe(204);
  expect(await threads(ann)).toEqual(["ta2"]);
  expect(await threads(amy)).toEqual(["ta2"]);
});

test("nobody changes their own access", async () => {
  expect((await call(amy, "PUT", "/members/amy/queues/a2")).status).toBe(404);
  expect((await call(ann, "PUT", "/members/ann/queues/money")).status).toBe(404);
});

test("managers add people below them only", async () => {
  const added = await call(ann, "POST", "/members", { email: "new@shop.test", name: "New" });
  expect(added.status).toBe(201);
  expect(await threads("new@shop.test")).toEqual([]);
  expect((await call(ann, "POST", "/members", { email: "x@shop.test", name: "X", under: "bob" })).status).toBe(404);
  expect((await call(amy, "POST", "/members", { email: "y@shop.test", name: "Y" })).status).toBe(404);
});

test("a draft is not saved over a newer one, and each save is on record", async () => {
  const saved = await call(amy, "PUT", "/threads/ta/replies/1", { text: "from the phone", version: 0 });
  expect(saved.json).toMatchObject({ chosen: 1, replies: [{ draft: "We will", version: 0 }, { draft: "from the phone", version: 1 }] });
  const late = await call(ann, "PUT", "/threads/ta/replies/1", { text: "from the desk", version: 0 });
  expect(late.status).toBe(409);
  expect(late.json.replies[1]).toEqual({ direction: "Refund", draft: "from the phone", version: 1 });
  const { results } = await DB.prepare("SELECT member_id, action, target FROM log").all();
  expect(results).toEqual([{ member_id: "amy", action: "draft", target: "ta 1" }]);
});

test("the answer to a save holds that save, whatever comes right after it", async () => {
  // Somebody else saves as soon as the first batch is done.
  let others = 1;
  const busy = new Proxy(DB, {
    get(target, key) {
      if (key !== "batch") return Reflect.get(target, key).bind(target);
      return async (statements: D1PreparedStatement[]) => {
        const results = await target.batch(statements);
        if (others-- > 0) expect((await call(ann, "PUT", "/threads/ta/replies/0", { text: "Ann", version: 1 })).status).toBe(200);
        return results;
      };
    },
  });
  const saved = await call(amy, "PUT", "/threads/ta/replies/0", { text: "Amy", version: 0 }, {}, busy);
  expect(saved.status).toBe(200);
  expect(saved.json.replies[0]).toMatchObject({ draft: "Amy", version: 1 });
  expect((await call(amy, "PUT", "/threads/ta/replies/0", { text: "Amy again", version: 1 })).status).toBe(409);
});

test("an address names what it says, or nothing", async () => {
  await run("INSERT INTO threads SELECT '信 1/2', queue_id, subject, intent, need, mood, NULL, NULL FROM threads WHERE id = 'ta'");
  await run(insertMessage("m9", "信 1/2", "Lin", "Hi", 60));
  expect((await call(amy, "GET", `/threads/${encodeURIComponent("信 1/2")}`)).json.id).toBe("信 1/2");
  for (const path of ["/threads/%", "/threads/ta/replies/", "/threads/ta/replies/-1", "/threads/ta/replies/0.0", "/threads/ta/replies/9"]) {
    expect((await call(amy, "PUT", path, { text: "x", version: 0 })).status, path).toBe(404);
  }
  expect((await call(amy, "GET", "/threads/ta")).json.replies[0]).toMatchObject({ draft: "We will", version: 0 });
});

test("removing somebody moves their people up and opens nothing to them", async () => {
  await call(ann, "PUT", "/members/amy/queues/a2");
  await call(boss, "DELETE", "/members/ann/queues/a2"); // Amy keeps the grant, but it does not count
  expect((await call(amy, "DELETE", "/members/ann")).status).toBe(404);
  expect((await call(ann, "DELETE", "/members/bob")).status).toBe(404);
  expect((await call(ann, "DELETE", "/members/ann")).status).toBe(404);

  const { id } = (await call(ann, "POST", "/members", { email: "new@shop.test", name: "New", under: "amy" })).json;
  expect((await call(amy, "DELETE", `/members/${id}`)).status).toBe(404); // Amy does not manage
  expect((await call(ann, "DELETE", `/members/${id}`)).status).toBe(204);

  expect((await call(boss, "DELETE", "/members/ann")).status).toBe(204);
  expect((await call(ann, "GET", "/threads")).status).toBe(403);
  expect(await threads(amy)).toEqual(["ta"]);
  expect((await call(boss, "GET", "/members")).json.below.map((m: { id: string; under: string }) => [m.id, m.under])).toEqual([["amy", "boss"], ["bob", "boss"]]);
});

test("a conversation reads in order, and waits since the first message without an answer", async () => {
  await run(insertMessage("m3", "ta", "Lin", "Any news?", 60)); // read before the older ones
  await run(insertMessage("m2", "ta", "Lin", "Still too small", 50));
  await run(insertMessage("m1", "ta", shop, "Which size?", 10)); // in the same second as the first
  const { json } = await call(amy, "GET", "/threads/ta");
  expect(json.messages.map((m: { body: string; from_shop: boolean }) => [m.body, m.from_shop])).toEqual([
    ["Which size?", true], ["Too small", false], ["Still too small", false], ["Any news?", false],
  ]);
  expect(json).toMatchObject({ sender: "Lin", reply_to: "Lin+reply@example.com", received_at: 10, state: "open" });

  await run(insertMessage("mab", "ta", shop, "Large then?", 10)); // right after "Too small", which it answers
  expect(await listed(amy, "ta")).toMatchObject({ received_at: 50, state: "open" });
  await run(insertMessage("m4", "ta", shop, "On its way", 70));
  expect(await listed(amy, "ta")).toMatchObject({ sender: "Lin", state: "answered" });
});

test("a confirmed answer locks the drafts until the customer writes again", async () => {
  const save = async (version: number) => (await call(amy, "PUT", "/threads/ta/replies/0", { text: "x", version })).status;
  await run("INSERT INTO gmail_drafts (message_id, text) VALUES ('ma', 'We will')");
  expect((await listed(amy, "ta")).state).toBe("queued");
  expect(await save(0)).toBe(409);

  await run("UPDATE gmail_drafts SET draft = 'g', done_at = 50 WHERE message_id = 'ma'");
  expect((await listed(amy, "ta")).state).toBe("drafted");
  expect(await save(0)).toBe(409);

  await run(insertMessage("m2", "ta", "Lin", "One more thing", 60));
  expect((await listed(amy, "ta")).state).toBe("open");
  expect(await save(0)).toBe(200);
});

test("a closed conversation leaves the list, and comes back when the customer writes", async () => {
  await run("UPDATE threads SET closed_at = 50 WHERE id = 'ta'");
  expect(await listed(amy, "ta")).toBeUndefined();
  await run(insertMessage("m1", "ta", shop, "Goodbye", 60));
  expect((await call(amy, "GET", "/threads/ta")).json.state).toBe("closed");
  await run(insertMessage("m2", "ta", "Lin", "Hello again", 70));
  expect((await listed(amy, "ta")).state).toBe("open");
});

test("clients learn of changes to what they read, and of nothing else", async () => {
  const tag = (await call(amy, "GET", "/threads")).etag!;
  const again = () => call(amy, "GET", "/threads", undefined, { "If-None-Match": tag });
  expect((await again()).status).toBe(304);

  await call(boss, "PUT", "/threads/tm/replies/0", { text: "secret work", version: 0 });
  expect((await again()).status).toBe(304);

  await run(insertMessage("mm2", "tm", "Secret Bank", "More", 50));
  expect((await again()).status).toBe(304);

  await call(ann, "PUT", "/threads/ta/replies/0", { text: "new", version: 0 });
  expect((await again()).status).toBe(200);
  for (const change of [
    insertMessage("m2", "ta", "Lin", "One more thing", 60),
    "INSERT INTO gmail_drafts (message_id, text) VALUES ('m2', 'x')",
    "UPDATE gmail_drafts SET draft = 'g', done_at = 70",
    "DELETE FROM gmail_drafts",
  ]) {
    const { etag } = await call(amy, "GET", "/threads");
    await run(change);
    expect((await call(amy, "GET", "/threads", undefined, { "If-None-Match": etag! })).status, change).toBe(200);
  }
});

test("another site cannot write with a member's sign-in", async () => {
  const body = { email: "evil@example.com", name: "Evil" };
  expect((await call(boss, "POST", "/members", body, { "Content-Type": "text/plain" })).status).toBe(415);
});

test("the page for phones runs its own script and no other", async () => {
  const response = await answer(new Request("https://hub.test/"), DB, { email: amy });
  const nonce = /<script nonce="([^"]+)"/.exec(await response.text())![1];
  expect(response.headers.get("Content-Security-Policy")).toContain(`script-src 'nonce-${nonce}'`);
});

// The admin's computer signs in as the owner.
const letter = (id: string, body: string, sent_at: number, from_shop = false) => ({
  id, from_shop, from_name: from_shop ? shop : "Mei", from_address: "mei@example.com", reply_to: "mei@example.com", body, sent_at,
});
const sendMail = async (thread: string, ...messages: ReturnType<typeof letter>[]) =>
  expect((await call(boss, "PUT", `/mail/${thread}`, { subject: "A bag", messages })).status).toBe(204);
const connect = () => call(boss, "PUT", "/mailbox", { address: "shop@example.com", history_id: "100" });
const waiting = async () => (await call(boss, "GET", "/mailbox")).json.drafts;
const reply = (who: string, thread: string, text: string, version: number) => call(who, "PUT", `/threads/${thread}/replies/0`, { text, version });
const confirm = (who: string, thread: string, version: number, message: string) => call(who, "PUT", `/threads/${thread}/replies/0/confirmed`, { version, message });

test("mail from Gmail is the owner's until its queue is opened, and comes once", async () => {
  expect((await call(boss, "GET", "/mailbox")).status).toBe(404);
  expect((await connect()).json).toMatchObject({ address: "shop@example.com", history_id: "100", drafts: [] });
  await sendMail("g1", letter("g1a", "Is it leather?", 100));
  const { etag } = await call(boss, "GET", "/threads");
  await sendMail("g1", letter("g1a", "Is it leather?", 100));
  expect((await call(boss, "GET", "/threads", undefined, { "If-None-Match": etag! })).status).toBe(304);

  expect(await listed(boss, "g1")).toMatchObject({ sender: "Mei", subject: "A bag", intent: null, need: null, mood: null, state: "open" });
  expect((await call(boss, "GET", "/threads/g1")).json).toMatchObject({ messages: [{ id: "g1a" }], replies: [{ direction: "", draft: "", version: 0 }] });
  expect(await listed(ann, "g1")).toBeUndefined();
  const { queue } = await listed(boss, "g1");
  await call(boss, "PUT", `/members/ann/queues/${queue}`);
  expect((await listed(ann, "g1")).id).toBe("g1");
});

test("a company has one mailbox, and connecting it again keeps its place", async () => {
  await connect();
  expect((await call(boss, "PUT", "/history", { history_id: "250" })).status).toBe(204);
  expect((await call(boss, "PUT", "/mailbox", { address: "Shop@example.com", history_id: "999" })).json.history_id).toBe("250");
  expect((await call(boss, "PUT", "/mailbox", { address: "other@example.com", history_id: "1" })).status).toBe(409);
});

test("only the owner's computer can sync, and to others there is nothing to see", async () => {
  await connect();
  for (const [method, path, body] of [
    ["GET", "/mailbox", undefined],
    ["PUT", "/mailbox", { address: "shop@example.com", history_id: "1" }],
    ["PUT", "/mail/g1", { subject: "x", messages: [letter("g1a", "x", 1)] }],
    ["PUT", "/history", { history_id: "1" }],
    ["PUT", "/gmail-drafts/ma", { draft: "d" }],
  ] as const) {
    expect(await call(ann, method, path, body), path).toEqual(await call(ann, method, "/nothing", body));
  }
});

test("a confirmed answer waits for Gmail, and answers what the person had read", async () => {
  await connect();
  expect((await reply(amy, "ta", "We will", 0)).status).toBe(200);
  expect((await confirm(amy, "ta", 0, "ma")).status).toBe(409); // an older draft
  await run(insertMessage("ma3", "ta", "Lin", "And in blue?", 60));
  expect((await confirm(amy, "ta", 1, "ma")).status).toBe(409); // a question they had not seen
  expect((await confirm(bob, "ta", 1, "ma3")).status).toBe(404);
  expect(await waiting()).toEqual([]);

  expect((await confirm(amy, "ta", 1, "ma3")).json.state).toBe("queued");
  expect((await confirm(amy, "ta", 1, "ma3")).status).toBe(409);
  expect(await waiting()).toEqual([{ message_id: "ma3", thread_id: "ta", text: "We will", earlier: [] }]);
  for (let i = 0; i < 2; i++) expect((await call(boss, "PUT", "/gmail-drafts/ma3", { draft: "d1" })).status).toBe(204);
  expect(await waiting()).toEqual([]);
  expect((await listed(amy, "ta")).state).toBe("drafted");

  await run(insertMessage("ma4", "ta", "Lin", "Never mind the blue", 70));
  await reply(amy, "ta", "We will, in red", 1);
  await confirm(amy, "ta", 2, "ma4");
  expect(await waiting()).toEqual([{ message_id: "ma4", thread_id: "ta", text: "We will, in red", earlier: [{ draft: "d1", text: "We will" }] }]);
  const { results } = await DB.prepare("SELECT action, target FROM log WHERE action = 'confirm'").all();
  expect(results).toEqual([{ action: "confirm", target: "ta 0" }, { action: "confirm", target: "ta 0" }]);
});

test("what cannot become a draft cannot be confirmed", async () => {
  await reply(amy, "ta", " \n　", 0);
  expect((await confirm(amy, "ta", 1, "ma")).status).toBe(409);
  await reply(amy, "ta", "We will", 1);
  await run("UPDATE messages SET reply_to = '' WHERE id = 'ma'");
  expect((await confirm(amy, "ta", 2, "ma")).status).toBe(409); // nowhere to send it
});

test("what was drafted for a question is gone once the shop has answered it", async () => {
  await connect();
  await sendMail("g1", letter("g1a", "Is it leather?", 100));
  await reply(boss, "g1", "It is", 0);
  await sendMail("g1", letter("g1a", "Is it leather?", 100), letter("g1b", "It is.", 200, true));
  expect((await listed(boss, "g1")).state).toBe("answered");
  await sendMail("g1", letter("g1c", "And the strap?", 300));
  expect((await call(boss, "GET", "/threads/g1")).json).toMatchObject({ state: "open", replies: [{ draft: "", version: 2 }] });
});

test("whoever reads a conversation can close it and open it again", async () => {
  const close = (who: string, message: string, closed = true) => call(who, "PUT", "/threads/ta/closed", { closed, message });
  expect((await close(bob, "ma")).status).toBe(404);
  await run(insertMessage("ma2x", "ta", "Lin", "Wait", 60));
  expect((await close(amy, "ma")).status).toBe(409); // a message they had not seen
  expect((await close(amy, "ma2x")).json.state).toBe("closed");
  expect(await listed(amy, "ta")).toBeUndefined();
  expect((await close(amy, "ma2x", false)).json.state).toBe("open");
  await connect();
  await confirm(amy, "ta", 0, "ma2x");
  expect(await waiting()).toHaveLength(1);
  expect((await close(amy, "ma2x")).json.state).toBe("closed");
  expect(await waiting()).toEqual([]); // so one that Gmail refuses does not stay for ever
  expect((await close(amy, "ma2x", false)).json.state).toBe("queued");
});

test("the time of the last sync shows even when nothing is new", async () => {
  const get = (headers = {}) => answer(new Request("https://hub.test/threads", { headers }), DB, { email: amy });
  expect((await get()).headers.has("Synced-At")).toBe(false);
  await connect();
  const first = await get();
  await run("UPDATE mailbox SET synced_at = 12345");
  const again = await get({ "If-None-Match": first.headers.get("ETag")! });
  expect([again.status, again.headers.get("Synced-At")]).toEqual([304, "12345"]);
});
