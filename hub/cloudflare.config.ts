import { bindings, defineConfig } from "cf/config";
import * as entrypoint from "./src/index.ts" with { type: "cf-worker" };

export default defineConfig({
  worker: {
    name: "kit-hub",
    compatibilityDate: "2026-12-01",
    entrypoint,
    env: {
      DB: bindings.d1(),
      // Whoever deploys names the company's Access address. Without it nobody gets in.
      ACCESS_TEAM: bindings.text(process.env.KIT_ACCESS_TEAM ?? ""),
    },
  },
});
