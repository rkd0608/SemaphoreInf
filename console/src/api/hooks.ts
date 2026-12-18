import { useInfiniteQuery, useMutation, useQuery, useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { ApiError, seg } from "./client";
import { client } from "./runtime";
import * as s from "./schemas";
import { collectPages } from "./pages";
import { fetchUsageReport, type UsageQuery } from "./usage";
import { replaceWorkerPath } from "../lib/workerReplace";

const LIVE_MS = 5_000;
const SLOW_MS = 30_000;
const MAX_APP_PAGES = 20;
const MAX_INVITE_PAGES = 20;

// A refetch of the same query keeps its data on screen. Data is never carried over to a different
// organization or app, so one tenant's numbers cannot appear under another's name.
const live = { refetchInterval: LIVE_MS } as const;
const base = (org: string): string => `/v1/orgs/${seg(org)}`;
const appBase = (org: string, app: string): string => `${base(org)}/apps/${seg(app)}`;

export const useOrgs = () => useQuery({ queryKey: ["orgs"], queryFn: ({ signal }) => collectPages(client,"/v1/orgs",s.organizationsPage,p=>p.organizations,p=>p.next_cursor,signal) });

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

/** Which sign-in buttons to show. A local API has no such route, so any failure means "none". */
export const useLoginProviders = () =>
  useQuery({
    queryKey: ["login-providers"],
    staleTime: Infinity,
    retry: false,
    queryFn: async ({ signal }): Promise<s.LoginProviders> => {
      try {
        return await client.get("/v1/auth/providers", s.loginProviders, signal);
      } catch {
        return { providers: [], signup: true };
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

// The runtime view is only fetched while the app is starting, where it explains the wait.
export const useAppRuntime = (org: string, app: string, enabled: boolean) =>
  useQuery({ queryKey: ["app-runtime", org, app], ...live, enabled, queryFn: ({ signal }) => client.get(`${appBase(org, app)}?view=runtime`, s.appRuntime, signal) });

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
  useQuery({ queryKey: ["members", org], enabled, queryFn: ({ signal }) => collectPages(client,`${base(org)}/members`,s.membersPage,p=>p.members,p=>p.next_cursor,signal) });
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

// Attributed cost for the Usage and cost page (ADR-108). The window is the page's own range
// preset, so the spend tiles and the settled usage table describe the same interval.
export const useCosts = (org: string, window: string, app?: string) =>
  useQuery({
    queryKey: ["costs", org, window, app ?? ""],
    ...live,
    queryFn: ({ signal }) =>
      client.get(`${base(org)}/costs?window=${seg(window)}${app ? `&app=${seg(app)}` : ""}`, s.consoleCost, signal),
  });

export const useSetCostBudget = (org: string, app?: string) =>
  useWrite(org, ["costs"], (v: { limit_micros: number; alert_percent: number }) =>
    client.send("PUT", `${base(org)}/costs/budget${app ? `?app=${seg(app)}` : ""}`, s.costBudget, { body: v }),
  );

// Cold start by step (P22-A2/A4) for one app over a fixed window.
export const useColdStart = (org: string, app: string, window: string) =>
  useQuery({
    queryKey: ["cold-start", org, app, window],
    ...live,
    queryFn: ({ signal }) =>
      client.get(`${base(org)}/cold-start?app=${seg(app)}&window=${seg(window)}`, s.consoleColdStart, signal),
  });

// Drain and replace one worker (P22-C1). A missing replacement is "none", never an error.
export const useWorkerReplacement = (org: string, app: string, worker: string) =>
  useQuery({
    queryKey: ["replacement", org, app, worker],
    ...live,
    queryFn: async ({ signal }) => {
      try {
        return await client.get(`${base(org)}/workers/${seg(worker)}/replacement?app=${seg(app)}`, s.workerReplacement, signal);
      } catch (error) {
        if (error instanceof ApiError && error.kind === "not_found") return null;
        throw error;
      }
    },
  });

export const useDrainWorker = (org: string, app: string, worker: string) =>
  useWrite(org, ["workers", "worker", "replacement"], () =>
    client.send("POST", `${base(org)}/workers/${seg(worker)}/drain?app=${seg(app)}`, s.workerDrainReceipt),
  );

// A replace that would leave a gap in service (max_replicas full) is refused with 409
// replace_gap_unconfirmed until it is repeated with allowGap (hardening 2026-12-17).
export const useReplaceWorker = (org: string, app: string, worker: string) =>
  useWrite(org, ["workers", "worker", "replacement"], (allowGap: boolean = false) =>
    client.send("POST", replaceWorkerPath(base(org), worker, app, allowGap), s.workerReplacement),
  );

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

// Console reads (ADR-102). "app" narrows an organization read to one app.
const withApp = (path: string, app?: string, extra = ""): string => {
  const params = [app ? `app=${seg(app)}` : "", extra].filter((p) => p !== "").join("&");
  return params === "" ? path : `${path}?${params}`;
};

export const useSummary = (org: string, app?: string) =>
  useQuery({ queryKey: ["summary", org, app ?? ""], ...live, queryFn: ({ signal }) => client.get(withApp(`${base(org)}/summary`, app), s.consoleSummary, signal) });

export const useSeries = (org: string, window: s.SeriesWindow, app?: string) =>
  useQuery<s.Series, Error, s.Series, readonly unknown[]>({
    queryKey: ["series", org, app ?? "", window],
    refetchInterval: window === "1h" ? 15_000 : 60_000,
    // Switching windows keeps the chart on screen; another org or app never borrows it.
    placeholderData: (previous, query) => (query?.queryKey[1] === org && query.queryKey[2] === (app ?? "") ? previous : undefined),
    queryFn: ({ signal }) => client.get(withApp(`${base(org)}/series`, app, `window=${window}`), s.series, signal),
  });

export const useSessions = (org: string, app: string, state: "live" | "ended") =>
  useInfiniteQuery({
    queryKey: ["sessions", org, app, state],
    initialPageParam: "",
    refetchInterval: LIVE_MS,
    getNextPageParam: (page: s.SessionPage) => page.next,
    queryFn: ({ signal, pageParam }) =>
      client.get(withApp(`${base(org)}/sessions`, app, `state=${state}${pageParam ? `&cursor=${seg(pageParam)}` : ""}`), s.sessionPage, signal),
  });

export const useSession = (org: string, app: string, id: string) =>
  useQuery({ queryKey: ["session", org, app, id], ...live, queryFn: ({ signal }) => client.get(withApp(`${base(org)}/sessions/${seg(id)}`, app), s.consoleSession, signal) });

export const useWorkers = (org: string, app: string) =>
  useQuery({ queryKey: ["workers", org, app], ...live, queryFn: ({ signal }) => client.get(withApp(`${base(org)}/workers`, app), s.workerList, signal) });

export const useWorker = (org: string, app: string, id: string) =>
  useQuery({ queryKey: ["worker", org, app, id], ...live, queryFn: ({ signal }) => client.get(withApp(`${base(org)}/workers/${seg(id)}`, app), s.consoleWorker, signal) });

export const eventStreamPath = (org: string, app?: string): string => withApp(`${base(org)}/events/stream`, app);
export const logStreamPath = (org: string, app: string): string => `${appBase(org, app)}/logs/stream`;

export const useCapabilities = (org: string) => useQuery({ queryKey: ["capabilities", org], staleTime: 30_000, queryFn: ({ signal }) => client.get(`${base(org)}/capabilities`, s.capabilities, signal) });
