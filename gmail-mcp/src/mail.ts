/** Reading Gmail messages and writing replies. */

import { GmailError, type Message, type Part, type Thread } from "./gmail.ts";

/** Long mails cost the reader's model a lot and rarely matter past this. */
const MAX_TEXT = 20_000;

export function header(message: Message, name: string): string {
  return message.payload?.headers?.find((h) => h.name.toLowerCase() === name.toLowerCase())?.value ?? "";
}

export function has(message: Message, label: string): boolean {
  return message.labelIds?.includes(label) ?? false;
}

export function date(message: Message): string | undefined {
  return message.internalDate && new Date(Number(message.internalDate)).toISOString();
}

export async function read(message: Message) {
  const parts = flatten(message.payload);
  const body = (type: string) =>
    parts
      .filter((p) => p.mimeType === type && !p.filename && p.body?.data)
      .map((p) => decode(p.body!.data!))
      .join("\n");
  const text = body("text/plain").trim() || (await htmlToText(body("text/html")));
  return {
    id: message.id,
    from: header(message, "From"),
    to: header(message, "To"),
    date: date(message),
    direction: has(message, "DRAFT") ? "draft" : has(message, "SENT") ? "sent" : "received",
    text: text.slice(0, MAX_TEXT),
    truncated: text.length > MAX_TEXT,
    attachments: parts.flatMap((p) => p.filename || []),
  };
}

/** Writes a plain-text reply to the last mail the customer sent. */
export function reply(thread: Thread, body: string): { to: string; raw: string } {
  if (thread.messages.some((m) => has(m, "DRAFT"))) {
    // It may hold the owner's own edits.
    throw new GmailError("This thread already has a draft. Edit or delete it in Gmail first.");
  }
  const original = thread.messages.findLast((m) => !has(m, "SENT"));
  if (!original) throw new GmailError("Nobody has written in this thread yet, so there is nothing to reply to.");
  const to = address(header(original, "Reply-To")) ?? address(header(original, "From"));
  if (!to) throw new GmailError("The customer's mail has no usable address to reply to.");

  const subject = header(original, "Subject").replace(/[\x00-\x1f\x7f]+/g, " ");
  const id = messageIds(header(original, "Message-ID"));
  const references = [...messageIds(header(original, "References")), ...id];
  const lines = [
    `To: ${to}`,
    `Subject: ${encodeHeader(/^re:/i.test(subject) ? subject : `Re: ${subject}`)}`,
    ...(id.length ? [`In-Reply-To: ${id[0]}`, `References: ${references.join("\r\n ")}`] : []),
    "MIME-Version: 1.0",
    "Content-Type: text/plain; charset=UTF-8",
    "Content-Transfer-Encoding: base64",
    "",
    base64(body.replace(/\r?\n/g, "\r\n")).replace(/.{76}/g, "$&\r\n"),
  ];
  return { to, raw: btoa(lines.join("\r\n")).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "") };
}

function flatten(part?: Part): Part[] {
  return part ? [part, ...(part.parts ?? []).flatMap(flatten)] : [];
}

/** The first address of a header, without the display name, which can hold a misleading one. */
function address(value: string): string | undefined {
  const unquoted = value.replace(/"(?:\\.|[^"\\])*"/g, "");
  const found = unquoted.match(/<([^<>]*)>/)?.[1] ?? unquoted.split(",")[0]!;
  return /^[\x21-\x7e]+@[\x21-\x7e]+$/.test(found.trim()) ? found.trim() : undefined;
}

function messageIds(value: string): string[] {
  return value.match(/<[\x21-\x3b\x3d\x3f-\x7e]+>/g) ?? [];
}

/** RFC 2047 allows 76 characters a line. With "Subject: " that leaves 39 bytes of UTF-8 a word. */
function encodeHeader(value: string): string {
  if (/^[\x20-\x7e]*$/.test(value)) return value;
  const words = [""];
  for (const char of value) {
    if (new TextEncoder().encode(words.at(-1)! + char).length > 39) words.push("");
    words[words.length - 1] += char;
  }
  return words.map((w) => `=?UTF-8?B?${base64(w)}?=`).join("\r\n ");
}

function base64(text: string): string {
  return btoa(Array.from(new TextEncoder().encode(text), (b) => String.fromCharCode(b)).join(""));
}

function decode(data: string): string {
  const binary = atob(data.replaceAll("-", "+").replaceAll("_", "/"));
  return new TextDecoder().decode(Uint8Array.from(binary, (c) => c.charCodeAt(0)));
}

async function htmlToText(html: string): Promise<string> {
  let text = "";
  let hidden = 0;
  await new HTMLRewriter()
    .on("style, script, title", {
      element(e) {
        hidden++;
        e.onEndTag(() => void hidden--);
      },
    })
    .on("br, p, div, tr, li, h1, h2, h3, blockquote", { element: () => void (text += "\n") })
    .onDocument({ text: (chunk) => void (hidden || (text += chunk.text)) })
    .transform(new Response(html))
    .arrayBuffer();
  return text
    .replace(/&(?:#(\d+)|#x([\da-f]+)|(\w+));/gi, (whole, dec, hex, name) => {
      const code = dec ? Number(dec) : hex ? parseInt(hex, 16) : undefined;
      if (code !== undefined) return code <= 0x10ffff ? String.fromCodePoint(code) : whole;
      return { amp: "&", lt: "<", gt: ">", quot: '"', apos: "'", nbsp: " " }[name.toLowerCase() as string] ?? whole;
    })
    .replace(/[ \t\u00a0]+/g, " ")
    .replace(/ ?\r?\n ?/g, "\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim();
}
