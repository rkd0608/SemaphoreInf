// Reads and writes for the realtime catalog, playground and dedicated deploys (Plan 39 R5).
// The catalog reads are public (GET /v1/models), so anonymous model pages use them too.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { seg } from "./client";
import { client, transport } from "./runtime";
import * as rs from "./realtimeSchemas";
import { RealtimeRefusal, parseRefusal } from "../lib/realtime/transport";

const base = (org: string): string => `/v1/orgs/${seg(org)}`;

export const useCatalog = () =>
  useQuery({ queryKey: ["rt-catalog"], staleTime: 60_000, queryFn: ({ signal }) => client.get("/v1/models", rs.catalogListing, signal) });

export const useCatalogModel = (owner: string, name: string) =>
  useQuery({
    queryKey: ["rt-model", owner, name],
    staleTime: 60_000,
    queryFn: ({ signal }) => client.get(`/v1/models/${seg(owner)}/${seg(name)}`, rs.realtimeDetail, signal),
  });

/** The billing read with regime and floor; polled faster while a session is live. */
export const useRealtimeBilling = (org: string | null, live = false) =>
  useQuery({
    queryKey: ["rt-billing", org],
    enabled: org !== null,
    refetchInterval: live ? 10_000 : 30_000,
    queryFn: ({ signal }) => client.get(`${base(org ?? "")}/billing`, rs.realtimeBilling, signal),
  });

/**
 * Mints a playground secret for the signed-in user. Refusals come back in OpenAI's error shape
 * (realtime.WriteHTTPError), other failures in the console envelope; both become RealtimeRefusal.
 */
export async function mintPlaygroundSecret(org: string, session: Record<string, unknown>, signal?: AbortSignal): Promise<rs.PlaygroundSecret> {
  let response: Response;
  try {
    response = await transport(`${base(org)}/realtime/playground_secrets`, {
      method: "POST",
      credentials: "same-origin",
      cache: "no-store",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ session }),
      signal,
    });
  } catch (error) {
    if (error instanceof DOMException && error.name === "AbortError") throw error;
    throw new RealtimeRefusal(0, "network", "The API could not be reached.", null);
  }
  let body: unknown = null;
  try {
    body = await response.json();
  } catch {
    body = null;
  }
  const envelope = typeof body === "object" && body !== null ? (body as { ok?: unknown; data?: unknown; error?: unknown; code?: unknown }) : {};
  if (response.ok && envelope.ok === true) {
    const parsed = rs.playgroundSecret.safeParse(envelope.data);
    if (parsed.success) return parsed.data;
    throw new RealtimeRefusal(response.status, "invalid_response", "The API returned a playground secret this console does not understand.", null);
  }
  if (typeof envelope.error === "object" && envelope.error !== null) throw parseRefusal(response.status, body, response.headers.get("Retry-After"));
  const code = typeof envelope.code === "string" ? envelope.code : response.status === 404 ? "playground_unavailable" : response.status === 401 ? "unauthorized" : `http_${response.status}`;
  const message = typeof envelope.error === "string" ? envelope.error : response.status === 404 ? "The realtime playground is not enabled on this deployment." : "";
  throw new RealtimeRefusal(response.status, code, message, null);
}

export interface DedicatedRequest {
  readonly ref: string;
  readonly app_name: string;
  readonly replicas: number;
}

/** Copies a catalog revision into the org as an app (gap D1: the route is proposed, not built). */
export function useDeployDedicated(org: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (body: DedicatedRequest) => client.send("POST", `${base(org)}/apps:from-catalog`, rs.dedicatedApp, { body, idempotencyKey: crypto.randomUUID() }),
    onSettled: () => void queries.invalidateQueries({ queryKey: ["apps", org] }),
  });
}
