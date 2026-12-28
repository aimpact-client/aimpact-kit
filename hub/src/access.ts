import { createRemoteJWKSet, jwtVerify } from "jose";

/** Who Cloudflare Access let in: a person, or the admin's computer by its service token's Client ID. */
export type Who = { email: string } | { token: string };

// Kept between requests, as fetching the keys each time would slow every one down.
const keys = new Map<string, ReturnType<typeof createRemoteJWKSet>>();

/**
 * Reads who is asking from the token that Access adds to a request.
 * ctx.access.getIdentity() would do for people, but it has nothing to say about
 * a service token. The header alone proves nothing: without Access in front,
 * whatever the client sent arrives here. A token that does not hold throws, as
 * behind Access that means the hub is set up for another team.
 */
export async function signedIn(request: Request, team: string, audience: string | undefined): Promise<Who | undefined> {
  const token = request.headers.get("Cf-Access-Jwt-Assertion");
  if (!audience || !token) return undefined;
  if (!keys.has(team)) keys.set(team, createRemoteJWKSet(new URL("/cdn-cgi/access/certs", team)));
  const { payload } = await jwtVerify(token, keys.get(team)!, { issuer: team, audience, algorithms: ["RS256"] });
  if (typeof payload.email === "string" && payload.email) return { email: payload.email };
  if (typeof payload.common_name === "string" && payload.common_name) return { token: payload.common_name };
  return undefined;
}
