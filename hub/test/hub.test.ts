import { applyD1Migrations, type D1Migration } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { beforeEach, expect, test } from "vitest";
import hub from "../src/index.ts";

const { DB, MIGRATIONS } = env as unknown as { DB: D1Database; MIGRATIONS: D1Migration[] };

/** Calls the hub as Access would for somebody signed in with this address. */
async function call(email: string | undefined, method: string, path: string, body?: unknown) {
  const access = email ? { aud: "hub", getIdentity: async () => ({ email }) } : undefined;
  const request = new Request(`https://hub.test${path}`, { method, body: body === undefined ? undefined : JSON.stringify(body) });
  const response = await hub.fetch(request, { DB }, { access } as unknown as ExecutionContext);
  const text = await response.text();
  return { status: response.status, text, json: text ? JSON.parse(text) : undefined };
}

const boss = "boss@shop.test";
const ann = "ann@shop.test"; // manages shop A
const amy = "amy@shop.test"; // works for Ann
const bob = "bob@shop.test"; // manages shop B

const threads = async (email: string) => (await call(email, "GET", "/threads")).json.threads.map((t: { id: string }) => t.id).sort();

beforeEach(async () => {
  await applyD1Migrations(DB, MIGRATIONS);
  await DB.batch(
    [
      "PRAGMA defer_foreign_keys = on",
      "DELETE FROM log", "DELETE FROM grants", "DELETE FROM threads", "DELETE FROM queues", "DELETE FROM members",
      `INSERT INTO members (id, email, name, parent_id, manages) VALUES
        ('boss', '${boss}', 'Secret Boss', NULL, 1), ('ann', '${ann}', 'Ann', 'boss', 1),
        ('amy', '${amy}', 'Amy', 'ann', 0), ('bob', '${bob}', 'Bob', 'boss', 1)`,
      "INSERT INTO queues (id, name) VALUES ('a', 'Shop A'), ('a2', 'Shop A returns'), ('b', 'Shop B'), ('money', 'Secret revenue')",
      "INSERT INTO grants (member_id, queue_id) VALUES ('ann', 'a'), ('ann', 'a2'), ('amy', 'a'), ('bob', 'b')",
      `INSERT INTO threads (id, queue_id, sender, subject, body, received_at) VALUES
        ('ta', 'a', 'lin@example.com', 'Size', 'Too small', 1), ('ta2', 'a2', 'wu@example.com', 'Return', 'Broken', 2),
        ('tb', 'b', 'chen@example.com', 'Order', 'Where is it', 3), ('tm', 'money', 'bank@example.com', 'Secret income', 'Secret amount', 4)`,
    ].map((sql) => DB.prepare(sql)),
  );
});

test("each level reads what was opened to it", async () => {
  expect(await threads(boss)).toEqual(["ta", "ta2", "tb", "tm"]);
  expect(await threads(ann)).toEqual(["ta", "ta2"]);
  expect(await threads(amy)).toEqual(["ta"]);
  expect(await threads(bob)).toEqual(["tb"]);
});

test("nobody gets in without Access, or without being a member", async () => {
  expect((await call(undefined, "GET", "/threads")).status).toBe(401);
  expect((await call("stranger@example.com", "GET", "/threads")).status).toBe(403);
});

test("what is above looks the same as what does not exist", async () => {
  const pairs: [string, string, string, unknown?][] = [
    ["GET", "/threads/tm", "/threads/nothing"],
    ["PUT", "/threads/tm/draft", "/threads/nothing/draft", { text: "x", version: 0 }],
    ["PUT", "/members/amy/queues/money", "/members/amy/queues/nothing"],
    ["PUT", "/members/boss/queues/a", "/members/nobody/queues/a"],
    ["DELETE", "/members/bob/queues/b", "/members/nobody/queues/b"],
  ];
  for (const [method, hidden, absent, body] of pairs) {
    const a = await call(ann, method, hidden, body);
    expect(a.status, hidden).toBe(404);
    expect(a, hidden).toEqual(await call(ann, method, absent, body));
  }
  expect(await DB.prepare("SELECT draft FROM threads WHERE id = 'tm'").first("draft")).toBe("");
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
  expect((await call(amy, "PUT", "/threads/ta/draft", { text: "from the phone", version: 0 })).json).toMatchObject({ draft: "from the phone", version: 1 });
  const late = await call(ann, "PUT", "/threads/ta/draft", { text: "from the desk", version: 0 });
  expect(late.status).toBe(409);
  expect(late.json).toMatchObject({ draft: "from the phone", version: 1 });
  const { results } = await DB.prepare("SELECT member_id, action, target FROM log").all();
  expect(results).toEqual([{ member_id: "amy", action: "draft", target: "ta" }]);
});
