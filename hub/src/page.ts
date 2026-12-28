import icon from "./icon.ts";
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
      "Content-Security-Policy": `default-src 'none'; style-src 'nonce-${nonce}'; script-src 'nonce-${nonce}'; connect-src 'self'; img-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`,
      "Referrer-Policy": "no-referrer",
      "X-Content-Type-Options": "nosniff",
    },
  });
}

/** Lets a phone keep the page on its home screen and open it like an app. */
export function manifest(): Response {
  return Response.json(
    {
      name: "客服",
      lang: "zh-Hant",
      id: "/",
      start_url: "/",
      display: "standalone",
      background_color: "#f5f5f4",
      theme_color: "#f5f5f4",
      icons: [{ src: "/icon.png", sizes: "512x512", type: "image/png" }],
    },
    { headers: { "Content-Type": "application/manifest+json" } },
  );
}

export function iconImage(): Response {
  return new Response(Uint8Array.fromBase64(icon), { headers: { "Content-Type": "image/png", "Cache-Control": "private, max-age=86400" } });
}
