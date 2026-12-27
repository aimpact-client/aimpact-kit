import { bindings, defineConfig } from "cf/config";
import * as entrypoint from "./src/index.ts" with { type: "cf-worker" };

export default defineConfig({
  worker: {
    name: "gmail-cs-mcp",
    compatibilityDate: "2026-12-01",
    entrypoint,
    env: {
      GOOGLE_CLIENT_ID: bindings.secret(),
      GOOGLE_CLIENT_SECRET: bindings.secret(),
      GOOGLE_REFRESH_TOKEN: bindings.secret(),
      MCP_AUTH_TOKEN: bindings.secret(),
    },
  },
});
