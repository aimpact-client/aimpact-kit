import { cloudflareTest } from "@cloudflare/vitest-plugin";
import { defineConfig } from "vitest/config";

export default defineConfig({
  plugins: [
    cloudflareTest({
      main: "./src/index.ts",
      miniflare: {
        compatibilityDate: "2026-12-01",
        bindings: {
          GOOGLE_CLIENT_ID: "client",
          GOOGLE_CLIENT_SECRET: "client-secret",
          GOOGLE_REFRESH_TOKEN: "refresh",
          MCP_AUTH_TOKEN: "mcp-token",
        },
      },
    }),
  ],
});
