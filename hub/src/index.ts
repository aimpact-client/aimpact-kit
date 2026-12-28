import { signedIn } from "./access.ts";
import { answer, signIn } from "./hub.ts";

export interface Env {
  DB: D1Database;
  /** The company's Access address, https://<team>.cloudflareaccess.com. */
  ACCESS_TEAM: string;
}

export default {
  async fetch(request: Request, env: Env, ctx: Pick<ExecutionContext, "access">): Promise<Response> {
    const who = await signedIn(request, env.ACCESS_TEAM, ctx.access?.aud);
    return who ? answer(request, env.DB, who) : signIn();
  },
};
