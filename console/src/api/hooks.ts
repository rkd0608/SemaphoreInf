import { useMutation, useQuery, useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { ApiError, seg } from "./client";
import { client } from "./runtime";
import * as s from "./schemas";
import { fetchUsageReport, type UsageQuery } from "./usage";

const LIVE_MS = 5_000;
const SLOW_MS = 30_000;
const MAX_APP_PAGES = 20;
const MAX_INVITE_PAGES = 20;

// A refetch of the same query keeps its data on screen. Data is never carried over to a different
// organization or app, so one tenant's numbers cannot appear under another's name.
const live = { refetchInterval: LIVE_MS } as const;
const base = (org: string): string => `/v1/orgs/${seg(org)}`;
const appBase = (org: string, app: string): string => `${base(org)}/apps/${seg(app)}`;

export const useOrgs = () => useQuery({ queryKey: ["orgs"], queryFn: ({ signal }) => client.get("/v1/orgs", s.organizations, signal) });

/** The signed-in identity. The local API has no session route, so "not found" means a local credential. */
export const useIdentity = () =>
  useQuery({
    queryKey: ["identity"],
    staleTime: Infinity,
    queryFn: async ({ signal }) => {
      try {
        return await client.get("/v1/auth/session", s.identity, signal);
      } catch (error) {
        if (error instanceof ApiError && (error.kind === "not_found" || error.kind === "unauthorized")) return null;
        throw error;
      }
    },
  });

export const useApps = (org: string) =>
  useQuery({
    queryKey: ["apps", org],
    ...live,
    queryFn: async ({ signal }) => {
      let apps: s.AppStatus[] = [];
      let after: string | undefined;
      for (let page = 0; page < MAX_APP_PAGES; page += 1) {
        const path = `${base(org)}/apps${after ? `?after=${seg(after)}` : ""}`;
        const result = await client.get(path, s.appPage, signal);
        apps = [...apps, ...result.apps];
        after = result.next_after;
        if (!after) break;
      }
      return apps;
    },
  });

export const useApp = (org: string, app: string) =>
  useQuery({ queryKey: ["app", org, app], ...live, queryFn: ({ signal }) => client.get(appBase(org, app), s.appDetail, signal) });

export const useDeployments = (org: string, app: string) =>
  useQuery({
    queryKey: ["deployments", org, app],
    ...live,
    queryFn: ({ signal }) => client.get(`${appBase(org, app)}/deployments`, s.deployments, signal),
  });

export const useStartupLog = (org: string, app: string, revision: string | null) =>
  useQuery({
    queryKey: ["startup-log", org, app, revision],
    enabled: revision !== null,
    queryFn: ({ signal }) => client.get(`${appBase(org, app)}/revisions/${seg(revision ?? "")}/startup-log`, s.startupFailureLog, signal),
  });

export const useLogs = (org: string, app: string) =>
  useQuery({ queryKey: ["logs", org, app], ...live, queryFn: ({ signal }) => client.get(`${appBase(org, app)}/logs`, s.replicaLogs, signal) });

export const useDiagnostics = (org: string, app: string) =>
  useQuery({
    queryKey: ["diagnostics", org, app],
    refetchInterval: SLOW_MS,
    queryFn: ({ signal }) => client.get(`${appBase(org, app)}/diagnostics`, s.diagnostics, signal),
  });

export const useAppOutput = (org: string, app: string) =>
  useQuery({ queryKey: ["app-output", org, app], queryFn: ({ signal }) => client.get(`${appBase(org, app)}/app-output`, s.appOutput, signal) });

export const useUsage = (org: string, query: UsageQuery): UseQueryResult<s.UsageReport, Error> =>
  useQuery({
    queryKey: ["usage", org, query.from, query.to, query.app ?? ""],
    staleTime: 60_000,
    // Keep the previous window visible while a new range or app filter loads, within one organization.
    placeholderData: (previous, previousQuery) => (previousQuery?.queryKey[1] === org ? previous : undefined),
    queryFn: ({ signal }) => fetchUsageReport(client, org, query, signal),
  });

// Members, invitations, keys and the audit log are readable by admins and owners only, so callers
// pass `enabled` from the role and the console does not send requests the API will refuse.
export const useMembers = (org: string, enabled: boolean) =>
  useQuery({ queryKey: ["members", org], enabled, queryFn: ({ signal }) => client.get(`${base(org)}/members`, s.members, signal) });
export const useInvitations = (org: string, enabled: boolean) =>
  useQuery({
    queryKey: ["invitations", org],
    enabled,
    queryFn: async ({ signal }) => {
      let invitations: s.Invitation[] = [];
      let after: string | undefined;
      for (let page = 0; page < MAX_INVITE_PAGES; page += 1) {
        const result = await client.get(`${base(org)}/invitations${after ? `?after=${seg(after)}` : ""}`, s.invitationPage, signal);
        invitations = [...invitations, ...result.invitations];
        after = result.next;
        if (!after) break;
      }
      return invitations;
    },
  });
export const useKeys = (org: string, enabled: boolean) =>
  useQuery({ queryKey: ["keys", org], enabled, queryFn: ({ signal }) => client.get(`${base(org)}/keys`, s.serviceKeys, signal) });
export const useAudit = (org: string, enabled: boolean) =>
  useQuery({
    queryKey: ["audit", org],
    enabled,
    refetchInterval: SLOW_MS,
    queryFn: ({ signal }) => client.get(`${base(org)}/audit`, s.auditEvents, signal),
  });
export const useArchive = (org: string, enabled: boolean) =>
  useQuery({ queryKey: ["archive", org], enabled, queryFn: ({ signal }) => client.get(`${base(org)}/archive`, s.archiveStatus, signal) });

/** A write that refreshes the listed query groups for the organization when it settles. */
function useWrite<V, R>(org: string, refresh: readonly string[], run: (vars: V) => Promise<R>) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: run,
    // Not awaited: the write reports its result at once and the lists refresh behind it.
    onSettled: () => {
      for (const group of [...refresh, "audit"]) void queries.invalidateQueries({ queryKey: [group, org] });
    },
  });
}

const newKey = (): string => crypto.randomUUID();

export const useTraffic = (org: string, app: string) =>
  useWrite(org, ["apps", "app"], (action: "pause" | "resume" | "suspend") => client.send("POST", `${appBase(org, app)}/${action}`, s.appDetail));

export const useDeploymentAction = (org: string, app: string) =>
  useWrite(org, ["deployments", "apps", "app"], (v: { id: string; action: "promote" | "cancel" }) =>
    client.send("POST", `${appBase(org, app)}/deployments/${seg(v.id)}/${v.action}`, s.deployment),
  );

export const useRollback = (org: string, app: string) =>
  useWrite(org, ["deployments", "apps", "app"], (revision: string) =>
    client.send("POST", `${appBase(org, app)}/revisions/${seg(revision)}/rollback`, s.deployment, { idempotencyKey: newKey() }),
  );

export const useSetAppOutput = (org: string, app: string) =>
  useWrite(org, ["app-output", "diagnostics"], (hours: number) =>
    client.send("PUT", `${appBase(org, app)}/app-output`, s.appOutput, { body: { retention_hours: hours } }),
  );

export const useSetRole = (org: string) =>
  useWrite(org, ["members"], (v: { subject: string; role: string }) =>
    client.send("PUT", `${base(org)}/members/${seg(v.subject)}/role`, s.nothing, { body: { role: v.role } }),
  );
export const useRemoveMember = (org: string) =>
  useWrite(org, ["members"], (subject: string) => client.send("DELETE", `${base(org)}/members/${seg(subject)}`, s.nothing));
export const useInvite = (org: string) =>
  useWrite(org, ["invitations"], (v: { email: string; role: string }) => client.send("POST", `${base(org)}/invitations`, s.issuedInvite, { body: v }));
export const useResendInvite = (org: string) =>
  useWrite(org, ["invitations"], (id: string) => client.send("POST", `${base(org)}/invitations/${seg(id)}/resend`, s.issuedInvite));
export const useCancelInvite = (org: string) =>
  useWrite(org, ["invitations"], (id: string) => client.send("DELETE", `${base(org)}/invitations/${seg(id)}`, s.nothing));

export interface NewKey {
  readonly name: string;
  readonly scopes: readonly string[];
  readonly ttl_seconds: number;
  readonly app?: string;
}
export const useIssueKey = (org: string) => useWrite(org, ["keys"], (body: NewKey) => client.send("POST", `${base(org)}/keys`, s.serviceKey, { body }));
export const useRotateKey = (org: string) =>
  useWrite(org, ["keys"], (v: { id: string; ttl_seconds: number; overlap_seconds: number }) =>
    client.send("POST", `${base(org)}/keys/${seg(v.id)}/rotate`, s.serviceKey, { body: { ttl_seconds: v.ttl_seconds, overlap_seconds: v.overlap_seconds } }),
  );
export const useRevokeKey = (org: string) =>
  useWrite(org, ["keys"], (id: string) => client.send("DELETE", `${base(org)}/keys/${seg(id)}`, s.nothing));

export function useRenameOrg(org: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => client.send("PATCH", base(org), s.organization, { body: { name } }),
    onSettled: () => {
      void queries.invalidateQueries({ queryKey: ["orgs"] });
      void queries.invalidateQueries({ queryKey: ["audit", org] });
    },
  });
}
export function useArchiveOrg(org: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: () => client.send("POST", `${base(org)}/archive`, s.archiveStatus),
    onSettled: () => {
      void queries.invalidateQueries({ queryKey: ["orgs"] });
      void queries.invalidateQueries({ queryKey: ["archive", org] });
    },
  });
}

/** Ends the hosted browser session. The API clears the cookie; the caller then reloads. */
export const signOut = (): Promise<null> => client.send("POST", "/v1/auth/logout", s.nothing);
