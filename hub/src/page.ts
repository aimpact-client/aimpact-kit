import html from "./page.html";

/**
 * The page for phones. The Worker serves it itself, because Access does not
 * tell a Worker with static assets who signed in.
 */
export function page(): Response {
  const nonce = crypto.randomUUID();
  return new Response(html.replaceAll("NONCE", nonce), {
    headers: {
      "Content-Type": "text/html; charset=utf-8",
      "Cache-Control": "no-store",
      "Content-Security-Policy": `default-src 'none'; style-src 'nonce-${nonce}'; script-src 'nonce-${nonce}'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`,
      "Referrer-Policy": "no-referrer",
      "X-Content-Type-Options": "nosniff",
    },
  });
}
