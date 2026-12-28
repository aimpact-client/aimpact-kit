import { cloudflareTest, readD1Migrations } from "@cloudflare/vitest-plugin";
import { readFile } from "node:fs/promises";
import { defineConfig } from "vitest/config";

export default defineConfig({
  plugins: [
    // The build takes these as text by itself.
    {
      name: "text",
      enforce: "pre",
      load: async (id) => (id.endsWith(".html") ? `export default ${JSON.stringify(await readFile(id, "utf8"))}` : undefined),
    },
    cloudflareTest(async () => ({
      main: "./src/index.ts",
      miniflare: {
        compatibilityDate: "2026-12-01",
        d1Databases: ["DB"],
        bindings: { MIGRATIONS: await readD1Migrations("./migrations") },
      },
    })),
  ],
});
