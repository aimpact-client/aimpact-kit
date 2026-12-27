import { Client, StreamableHTTPClientTransport } from "@modelcontextprotocol/client";
import { exports } from "cloudflare:workers";
import { afterEach, beforeEach, expect, test, vi } from "vitest";

const worker = (exports as unknown as { default: { fetch: typeof fetch } }).default;

/** What the fake Gmail holds, and what the Worker asked it to do. */
let threads: Record<string, object[]>;
let calls: { method: string; path: string; body?: any }[];
let signIn: () => Response;

const encode = (text: string) =>
  btoa(String.fromCharCode(...new TextEncoder().encode(text))).replaceAll("+", "-").replaceAll("/", "_");

function mail(id: string, labelIds: string[], headers: Record<string, string>, payload: object = {}) {
  return {
    id,
    labelIds,
    snippet: `snippet ${id}`,
    internalDate: "1798300800000",
    payload: {
      mimeType: "text/plain",
      headers: Object.entries(headers).map(([name, value]) => ({ name, value })),
      body: { data: encode(`text ${id}`) },
      ...payload,
    },
  };
}

const question = mail("m1", ["INBOX", "UNREAD"], {
  From: '"店主 <boss@shop.test>" <customer@example.com>',
  To: "shop@example.com",
  Subject: "請問退貨流程以及運費由誰負擔？訂單已經收到但是尺寸不合",
  "Message-ID": "<q1@example.com>",
  References: "<q0@example.com>",
});

beforeEach(() => {
  calls = [];
  threads = { t1: [question] };
  signIn = () => Response.json({ access_token: "access", expires_in: 3600 });
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
    const request = new Request(input as RequestInfo, init);
    const url = new URL(request.url);
    if (url.href === "https://oauth2.googleapis.com/token") return signIn();
    expect(url.origin).toBe("https://gmail.googleapis.com");
    expect(request.headers.get("Authorization")).toBe("Bearer access");
    const path = url.pathname.replace("/gmail/v1/users/me/", "");
    calls.push({ method: request.method, path, body: request.method === "POST" ? await request.json() : undefined });
    if (path === "threads") return Response.json({ threads: Object.keys(threads).map((id) => ({ id })) });
    if (path === "drafts") return Response.json({ id: "d1" });
    if (path === "labels") {
      return Response.json({ labels: [{ id: "L1", name: "退換貨" }, { id: "UNREAD", name: "UNREAD" }, { id: "TRASH", name: "TRASH" }] });
    }
    if (path.endsWith("/modify")) return Response.json({ id: "t1" });
    const id = path.replace("threads/", "");
    return threads[id]
      ? Response.json({ id, messages: threads[id] })
      : Response.json({ error: { message: "Requested entity was not found." } }, { status: 404 });
  });
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

async function connect(options = {}) {
  const client = new Client({ name: "test", version: "1" }, options);
  await client.connect(
    new StreamableHTTPClientTransport(new URL("https://worker.test/mcp"), {
      fetch: (url, init) => worker.fetch(new Request(url, init as RequestInit)),
      requestInit: { headers: { Authorization: "Bearer mcp-token" } },
    }),
  );
  return client;
}

async function call(name: string, args: object) {
  const client = await connect();
  const result: any = await client.callTool({ name, arguments: args as Record<string, unknown> });
  const text: string = result.content[0].text;
  return result.isError ? { error: text } : JSON.parse(text);
}

/** The draft the Worker saved, as headers and text. */
function savedDraft() {
  const { threadId, raw } = calls.find((c) => c.path === "drafts")!.body.message;
  const [head, body] = atob(raw.replaceAll("-", "+").replaceAll("_", "/")).split("\r\n\r\n") as [string, string];
  const bytes = (data: string) => new TextDecoder().decode(Uint8Array.from(atob(data), (c) => c.charCodeAt(0)));
  return {
    threadId,
    longestLine: Math.max(...head.split("\r\n").map((l) => l.length)),
    headers: head
      .replace(/\?=\r\n =\?UTF-8\?B\?/g, "?==?UTF-8?B?")
      .replace(/=\?UTF-8\?B\?(.*?)\?=/g, (_, data) => bytes(data))
      .replace(/\r\n /g, " ")
      .split("\r\n"),
    text: bytes(body.replace(/\s/g, "")),
  };
}

test("only the token opens /mcp", async () => {
  const post = (headers: Record<string, string>) =>
    worker.fetch(new Request("https://worker.test/mcp", { method: "POST", headers, body: "{}" }));
  expect((await worker.fetch(new Request("https://worker.test/healthz"))).status).toBe(200);
  expect((await post({})).status).toBe(401);
  expect((await post({ Authorization: "Bearer wrong" })).status).toBe(401);
  expect((await post({ Authorization: "Bearer mcp-token" })).status).not.toBe(401);
});

test.each([
  ["2025", {}],
  ["2026", { versionNegotiation: { mode: "auto" } }],
])("%s clients see four tools, none of which sends", async (_, options) => {
  const { tools } = await (await connect(options)).listTools();
  expect(tools.map((t) => t.name)).toEqual([
    "search_threads",
    "get_thread",
    "create_draft_reply",
    "modify_thread_labels",
  ]);
});

test("search_threads summarises each thread", async () => {
  expect((await call("search_threads", {})).threads).toEqual([
    {
      id: "t1",
      subject: "請問退貨流程以及運費由誰負擔？訂單已經收到但是尺寸不合",
      from: '"店主 <boss@shop.test>" <customer@example.com>',
      lastDate: "2026-12-26T16:00:00.000Z",
      snippet: "snippet m1",
      messages: 1,
      unread: true,
      hasDraft: false,
    },
  ]);
});

test("get_thread reads HTML mail as text and names attachments", async () => {
  threads.t1 = [
    mail("m1", ["INBOX"], { From: "customer@example.com" }, {
      mimeType: "multipart/mixed",
      body: {},
      parts: [
        { mimeType: "text/html", body: { data: encode("<style>p{color:red}</style><p>尺寸 &amp; 顏色</p><p>&#x9000;貨&nbsp;OK</p>") } },
        { mimeType: "image/png", filename: "鞋子.png", body: { attachmentId: "a1" } },
      ],
    }),
  ];
  const [message] = (await call("get_thread", { threadId: "t1" })).messages;
  expect(message.text).toBe("尺寸 & 顏色\n退貨 OK");
  expect(message.attachments).toEqual(["鞋子.png"]);
  expect(message.direction).toBe("received");
});

test("create_draft_reply answers the customer in the thread", async () => {
  threads.t1!.push(mail("m2", ["SENT"], { From: "shop@example.com", To: "customer@example.com", "Message-ID": "<s1@example.com>" }));
  const text = "您好，\n可以退貨，運費由我們負擔。".repeat(5);
  expect(await call("create_draft_reply", { threadId: "t1", body: text })).toEqual({
    draftId: "d1",
    to: "customer@example.com",
    sent: false,
  });
  const draft = savedDraft();
  expect(draft.threadId).toBe("t1");
  expect(draft.text).toBe(text.replaceAll("\n", "\r\n"));
  expect(draft.longestLine).toBeLessThanOrEqual(76);
  expect(draft.headers).toEqual(
    expect.arrayContaining([
      "To: customer@example.com",
      "Subject: Re: 請問退貨流程以及運費由誰負擔？訂單已經收到但是尺寸不合",
      "In-Reply-To: <q1@example.com>",
      "References: <q0@example.com> <q1@example.com>",
    ]),
  );
});

test("a hostile mail cannot add recipients or headers to the draft", async () => {
  threads.t1 = [
    mail("m1", ["INBOX"], {
      From: "customer@example.com",
      "Reply-To": "customer@example.com\r\nBcc: thief@example.com",
      Subject: "hi\r\nBcc: thief@example.com",
      "Message-ID": "<q1@example.com>\r\nBcc: thief@example.com",
    }),
  ];
  await call("create_draft_reply", { threadId: "t1", body: "x" });
  expect(savedDraft().headers.filter((h) => /^(bcc|cc):/i.test(h))).toEqual([]);
  expect(savedDraft().headers.filter((h) => /^to:/i.test(h))).toEqual(["To: customer@example.com"]);
});

test("an existing draft is left alone", async () => {
  threads.t1!.push(mail("m2", ["DRAFT"], { From: "shop@example.com" }));
  expect((await call("create_draft_reply", { threadId: "t1", body: "x" })).error).toMatch(/already has a draft/);
  expect(calls.filter((c) => c.method === "POST")).toEqual([]);
});

test("modify_thread_labels takes names, and never trashes", async () => {
  await call("modify_thread_labels", { threadId: "t1", add: ["退換貨"], remove: ["UNREAD"] });
  expect(calls.at(-1)).toEqual({
    method: "POST",
    path: "threads/t1/modify",
    body: { addLabelIds: ["L1"], removeLabelIds: ["UNREAD"] },
  });
  calls = [];
  expect((await call("modify_thread_labels", { threadId: "t1", add: ["trash"] })).error).toMatch(/cannot be changed/);
  expect((await call("modify_thread_labels", { threadId: "t1", add: ["沒有"] })).error).toMatch(/no label/);
  expect(calls.filter((c) => c.method === "POST")).toEqual([]);
});

test("failures say what to do", async () => {
  vi.setSystemTime(Date.now() + 7200_000); // past the shared access token
  signIn = () => Response.json({ error: "invalid_grant" }, { status: 400 });
  expect((await call("get_thread", { threadId: "t1" })).error).toMatch(/Connect the mailbox again/);
  signIn = () => Response.json({ access_token: "access", expires_in: 3600 });
  expect((await call("get_thread", { threadId: "nope" })).error).toMatch(/404: Requested entity was not found/);
});
