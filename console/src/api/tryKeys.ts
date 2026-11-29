import type { Client } from "./client";
import { serviceKey, sessionGrant, empty } from "./schemas";

/** The 5-minute, single-app key a person may mint to try an app (Plan 26 J5). */
export const TRY_KEY_SECONDS = 300;

export interface TryGrant {
  readonly grant: string;
  /** Revokes the short-lived key; failures are reported, the key expires on its own anyway. */
  readonly revoke: () => Promise<void>;
}

const seg = encodeURIComponent;

/**
 * Mints a TRY_KEY_SECONDS session key for one app with the person's own session, then uses it once
 * to mint a one-use session grant. The caller must call revoke when the run ends.
 */
export async function mintTryGrant(client: Client, org: string, app: string, signal: AbortSignal): Promise<TryGrant> {
  const base = `/v1/orgs/${seg(org)}`;
  const key = await client.send("POST", `${base}/keys`, serviceKey, {
    body: { name: "console-test", app, scopes: ["sessions:mint"], ttl_seconds: TRY_KEY_SECONDS },
    signal,
  });
  const revoke = async () => {
    await client.send("DELETE", `${base}/keys/${seg(key.id)}`, empty);
  };
  try {
    if (key.token === undefined) throw new Error("The API did not return the short-lived key.");
    const grant = await client.sendWithKey(key.token, "POST", `${base}/apps/${seg(app)}/session-grants`, sessionGrant, {
      body: { max_duration_s: 0 },
      signal,
    });
    return { grant: grant.token, revoke };
  } catch (error) {
    await revoke().catch(() => undefined);
    throw error;
  }
}
