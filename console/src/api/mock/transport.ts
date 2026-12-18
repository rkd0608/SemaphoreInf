// In-browser stand-in for the organization API, used only in demo mode. It mirrors the routes,
// envelope and status codes of pkg/appapi closely enough to exercise every console flow.
import type { Transport } from "../client";
import type { AppStatus, AuditEvent, ConsoleCost, ConsoleWorker, Deployment } from "../schemas";
import { createConsoleFixtures } from "./console";
import { createDemoState, type DemoState } from "./data";
import { createModelDemo, DEMO_MODELS, demoSpeechStream } from "./models";
import { RT_MODELS, rtDetail, rtSecret } from "./realtime";

type Handler = (m: RegExpMatchArray, body: Record<string, unknown>, url: URL) => unknown;
class HttpError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}
class Accepted {
  constructor(readonly data: unknown) {}
}

const notFound = (): never => {
  throw new HttpError(404, "organization resource not found");
};
const iso = (ms: number): string => new Date(ms).toISOString();
const token = (prefix: string): string =>
  `${prefix}_${Array.from(crypto.getRandomValues(new Uint8Array(18)), (b) => b.toString(16).padStart(2, "0")).join("")}`;

const FRESH_ACCOUNT = "semafore.demo.fresh";

/** Demo only: ?fresh starts this browser tab as a new account with no organization. */
function freshAccount(): boolean {
  try {
    if (new URLSearchParams(window.location.search).has("fresh")) window.sessionStorage.setItem(FRESH_ACCOUNT, "1");
    return window.sessionStorage.getItem(FRESH_ACCOUNT) === "1";
  } catch {
    return false;
  }
}

export function createDemoTransport(state: DemoState = createDemoState()): Transport {
  if (freshAccount()) state.orgs = [];
  const org = (id: string | undefined) => state.orgs.find((o) => o.id === id) ?? notFound();
  const apps = (orgId: string | undefined): AppStatus[] => state.apps[org(orgId).id] ?? [];
  const app = (orgId: string | undefined, name: string | undefined): AppStatus => apps(orgId).find((a) => a.app === name) ?? notFound();
  const key = (m: RegExpMatchArray): string => `${m[1]}/${m[2]}`;

  function record(orgId: string, action: string, target: string): void {
    const event: AuditEvent = {
      id: (state.nextId += 1),
      actor_kind: "human",
      actor_id: state.identity.email,
      action,
      target,
      created_at: iso(Date.now()),
      result: "succeeded",
      request_id: `req_${state.nextId.toString(16)}demo`,
    };
    state.audit[orgId] = [event, ...(state.audit[orgId] ?? [])].slice(0, 100);
  }
  function patchApp(orgId: string, name: string, change: Partial<AppStatus>): AppStatus {
    const next = { ...app(orgId, name), ...change };
    state.apps[orgId] = apps(orgId).map((a) => (a.app === name ? next : a));
    return next;
  }
  function patchDeployment(m: RegExpMatchArray, change: Partial<Deployment>): Deployment {
    const list = state.deployments[key(m)] ?? notFound();
    const current = list.find((d) => d.id === m[3]) ?? notFound();
    const next = { ...current, ...change, updated_at: iso(Date.now()) };
    state.deployments[key(m)] = list.map((d) => (d.id === next.id ? next : d));
    return next;
  }
  const detail = (orgId: string, name: string) => ({
    ...app(orgId, name),
    secret_versions: name === "voice-concierge" ? ["HF_TOKEN:3", "TURN_SHARED_SECRET:1"] : [],
    resolved_image: { reference: state.images[`${orgId}/${name}`], digest: state.images[`${orgId}/${name}`]?.split("@")[1] },
  });

  const O = "/v1/orgs/([^/]+)";
  const A = `${O}/apps/([^/]+)`;
  const fixtures = createConsoleFixtures();
  const billing = createModelDemo();
  const model = (id: string | undefined) => DEMO_MODELS.find((x) => x.id === id) ?? notFound();
  // Drain and replace state for the demo worker pages (P22-C1).
  const drained = new Set<string>();
  const replacements = new Map<string, { replacement_id: string; worker_id: string; app: string; revision_id: string; state: string; requested_at: string; done_at?: string }>();
  const withActions = (w: ConsoleWorker): ConsoleWorker => (drained.has(w.id) ? { ...w, phase: "draining" } : w);
  // Cost (ADR-108): warm workers run for the whole window at a declared hourly price, and the
  // settled session-minutes are what they served. Session plus idle always equals billed.
  const HOUR_MICROS = 4_200_000;
  const WINDOW_HOURS: Readonly<Record<string, number>> = { "1h": 1, "6h": 6, "24h": 24, "7d": 168, "30d": 720 };
  const budgets = new Map<string, { limit_micros: number; alert_percent: number }>();
  const budgetKey = (orgId: string, name?: string | null): string => `${orgId}/${name ?? ""}`;
  function costTotals(orgId: string, window: string, only?: string): ConsoleCost {
    const hours = WINDOW_HOURS[window] ?? 0;
    if (hours === 0 || !state.orgs.some((o) => o.id === orgId)) notFound();
    const target = only ? [app(orgId, only)] : apps(orgId);
    const now = Date.now();
    const groups = target.map((a) => {
      const fleet = fixtures.workers(a).filter((w) => w.phase !== "failed" && w.phase !== "stopped");
      const workers = fleet.length;
      const billed = Math.round(workers * HOUR_MICROS * hours);
      const minutes = (state.sessions[orgId] ?? [])
        .filter((s) => s.app === a.app && Date.parse(s.ended_at) > now - hours * 3_600_000)
        .reduce((sum, s) => sum + s.session_minutes, 0);
      const share = workers > 0 ? Math.min(1, minutes / (workers * hours * 60)) : 0;
      const session = Math.round(billed * share);
      return {
        app: a.app, revision: a.active_revision_id, workers, worker_seconds: workers * hours * 3600, gpu_seconds: workers * hours * 3600,
        billed_micros: billed, session_micros: session, idle_micros: billed - session, session_minutes: Math.round(minutes * 10) / 10,
        ...(minutes > 0 ? { micros_per_session_minute: billed / minutes, session_micros_per_minute: session / minutes } : {}),
      };
    });
    const total = groups.reduce(
      (t, g) => ({
        workers: t.workers + g.workers, worker_seconds: t.worker_seconds + g.worker_seconds, gpu_seconds: t.gpu_seconds + g.gpu_seconds,
        billed_micros: t.billed_micros + g.billed_micros, session_micros: t.session_micros + g.session_micros,
        idle_micros: t.idle_micros + g.idle_micros, session_minutes: t.session_minutes + g.session_minutes,
      }),
      { workers: 0, worker_seconds: 0, gpu_seconds: 0, billed_micros: 0, session_micros: 0, idle_micros: 0, session_minutes: 0 },
    );
    const totals = {
      ...total,
      session_minutes: Math.round(total.session_minutes * 10) / 10,
      ...(total.session_minutes > 0
        ? { micros_per_session_minute: total.billed_micros / total.session_minutes, session_micros_per_minute: total.session_micros / total.session_minutes }
        : {}),
    };
    return { from: iso(now - hours * 3_600_000), to: iso(now), window, ...(only ? { app: only } : {}), totals, groups };
  }
  function costReport(orgId: string, window: string, only?: string): ConsoleCost {
    const report = costTotals(orgId, window, only);
    const saved = budgets.get(budgetKey(orgId, only));
    const spent = costTotals(orgId, "30d", only).totals.billed_micros;
    const limit = saved?.limit_micros ?? 0;
    return {
      ...report,
      budget: {
        ...(only ? { app: only } : {}), period: iso(Date.now()).slice(0, 7), limit_micros: limit,
        alert_percent: saved?.alert_percent ?? 80, spent_micros: spent, percent: limit > 0 ? (spent * 100) / limit : 0,
      },
    };
  }
  // Console reads (ADR-102): "app" narrows to one app; an unknown app is not found.
  const scoped = (orgId: string | undefined, url: URL): AppStatus[] => {
    const name = url.searchParams.get("app");
    return name ? [app(orgId, name)] : apps(orgId);
  };
  const consoleRoutes: [string, RegExp, Handler][] = [
    ["GET", new RegExp(`^${O}/summary$`), (m, _b, url) => fixtures.summary(scoped(m[1], url))],
    ["GET", new RegExp(`^${O}/series$`), (m, _b, url) => {
      const window = url.searchParams.get("window") ?? "1h";
      if (!["1h", "6h", "24h", "7d"].includes(window)) throw new HttpError(400, "telemetry: window must be 1h, 6h, 24h or 7d");
      return fixtures.series(scoped(m[1], url), window as "1h");
    }],
    ["GET", new RegExp(`^${O}/sessions$`), (m, _b, url) => {
      const list = scoped(m[1], url);
      const state = url.searchParams.get("state") ?? "";
      const cursor = url.searchParams.get("cursor") ?? "";
      if (list.length === 1 && list[0]) return fixtures.sessionPage(list[0], state, cursor);
      return { sessions: list.flatMap((a) => fixtures.sessionPage(a, state, "").sessions).slice(0, 50) };
    }],
    ["GET", new RegExp(`^${O}/sessions/([^/]+)$`), (m, _b, url) => scoped(m[1], url).flatMap(fixtures.sessions).find((x) => x.id === m[2]) ?? notFound()],
    ["GET", new RegExp(`^${O}/workers$`), (m, _b, url) => ({ workers: scoped(m[1], url).flatMap(fixtures.workers).map(withActions) })],
    ["GET", new RegExp(`^${O}/workers/([^/]+)$`), (m, _b, url) => {
      const found = scoped(m[1], url).flatMap(fixtures.workers).find((w) => w.id === m[2]);
      return found ? withActions(found) : notFound();
    }],
    ["POST", new RegExp(`^${O}/workers/([^/]+)/drain$`), (m, _b, url) => {
      const name = url.searchParams.get("app");
      if (!name) throw new HttpError(400, "app is required");
      const found = fixtures.workers(app(m[1], name)).find((w) => w.id === m[2]) ?? notFound();
      drained.add(found.id);
      record(org(m[1]).id, "worker.release_requested", found.id);
      return { allocation_id: found.id, release_requested_at: iso(Date.now()) };
    }],
    ["POST", new RegExp(`^${O}/workers/([^/]+)/replace$`), (m, _b, url) => {
      const name = url.searchParams.get("app");
      if (!name) throw new HttpError(400, "app is required");
      const found = fixtures.workers(app(m[1], name)).find((w) => w.id === m[2]) ?? notFound();
      const existing = replacements.get(found.id);
      if (existing?.state === "pending") return existing;
      const replacement = {
        replacement_id: token("rpl"), worker_id: found.id, app: name,
        revision_id: found.revision ?? "", state: "pending", requested_at: iso(Date.now()),
        requested_by: state.identity.email,
      };
      replacements.set(found.id, replacement);
      record(org(m[1]).id, "worker.replace_requested", found.id);
      return replacement;
    }],
    ["GET", new RegExp(`^${O}/workers/([^/]+)/replacement$`), (m) => replacements.get(m[2] ?? "") ?? notFound()],
    ["GET", new RegExp(`^${O}/activity$`), (m, _b, url) => ({ events: fixtures.activity(scoped(m[1], url), 50) })],
    ["GET", new RegExp(`^${O}/cold-start$`), (m, _b, url) => {
      const window = url.searchParams.get("window") ?? "24h";
      if (!["1h", "6h", "24h", "7d", "30d"].includes(window)) throw new HttpError(400, "unknown console window");
      return fixtures.coldStart(scoped(m[1], url), window);
    }],
    ["GET", new RegExp(`^${O}/costs$`), (m, _b, url) => {
      const window = url.searchParams.get("window") ?? "24h";
      if (WINDOW_HOURS[window] === undefined) throw new HttpError(400, "cost window must be 1h, 6h, 24h, 7d or 30d");
      const name = url.searchParams.get("app");
      if (name) app(m[1], name);
      return costReport(org(m[1]).id, window, name ?? undefined);
    }],
    ["GET", new RegExp(`^${O}/costs/budget$`), (m, _b, url) => {
      const name = url.searchParams.get("app");
      if (name) app(m[1], name);
      return costReport(org(m[1]).id, "30d", name ?? undefined).budget;
    }],
    ["PUT", new RegExp(`^${O}/costs/budget$`), (m, body, url) => {
      const orgId = org(m[1]).id;
      const name = url.searchParams.get("app");
      if (name) app(m[1], name);
      if (!state.orgs.some((o) => o.id === orgId)) notFound();
      const limit = body.limit_micros;
      const alert = body.alert_percent;
      if (typeof limit !== "number" || !Number.isInteger(limit) || limit <= 0) throw new HttpError(400, "limit_micros must be a positive integer");
      if (typeof alert !== "number" || !Number.isInteger(alert) || alert < 1 || alert > 100) throw new HttpError(400, "alert_percent must be 1 to 100");
      budgets.set(budgetKey(orgId, name), { limit_micros: limit, alert_percent: alert });
      record(orgId, "cost.budget", name ?? "organization");
      return costReport(orgId, "30d", name ?? undefined).budget;
    }],
  ];
  const modelRoutes: [string, RegExp, Handler][] = [
    ["GET", new RegExp(`^${O}/models$`), (m) => (org(m[1]), DEMO_MODELS)],
    ["GET", new RegExp(`^${O}/models/([^/]+)$`), (m) => (org(m[1]), model(m[2]))],
    ["GET", new RegExp(`^${O}/billing$`), (m) => (org(m[1]), billing.account())],
    ["GET", new RegExp(`^${O}/billing/charges$`), (m) => (org(m[1]), { charges: billing.charges() })],
    ["PUT", new RegExp(`^${O}/billing/limit$`), (m, body) => {
      const target = org(m[1]);
      const limit = body.monthly_limit_micros;
      if (limit !== null && (typeof limit !== "number" || !Number.isInteger(limit) || limit < 0)) throw new HttpError(400, "monthly_limit_micros must be a whole number of micro-USD or null");
      record(target.id, "billing.limit.set", limit === null ? "no limit" : `$${limit / 1_000_000}`);
      return billing.setLimit(limit);
    }],
    ["POST", new RegExp(`^${O}/billing/checkout$`), (m, body) => {
      const target = org(m[1]);
      const amount = body.amount_micros;
      const { min_topup_micros: min, max_topup_micros: max } = billing.account();
      if (typeof amount !== "number" || !Number.isInteger(amount) || amount < min || amount > max) throw new HttpError(400, "amount_micros is outside the allowed top-up range");
      // Demo: the payment "completes" at once and the browser returns to the billing page.
      billing.grant(amount);
      record(target.id, "billing.credit.added", `$${amount / 1_000_000}`);
      return { url: `${window.location.origin}/${encodeURIComponent(target.id)}/billing?topup=success` };
    }],
  ];
  const routes: [string, RegExp, Handler][] = [
    ...consoleRoutes,
    ...modelRoutes,
    // Plan 39 R5: the realtime catalog, playground secrets and the proposed dedicated copy.
    ["GET", /^\/v1\/models$/, () => [...DEMO_MODELS, ...RT_MODELS]],
    ["GET", /^\/v1\/models\/([^/]+)\/([^/]+)$/, (m) => rtDetail(`${m[1]}/${m[2]}`) ?? notFound()],
    ["POST", new RegExp(`^${O}/realtime/playground_secrets$`), (m, body) => {
      org(m[1]);
      const session = (body.session ?? {}) as { model?: unknown };
      if (typeof session.model !== "string") throw new HttpError(400, "session.model is required");
      return rtSecret(session.model);
    }],
    ["POST", /^\/v1\/realtime\/client_secrets$/, (_m, body) => {
      const session = (body.session ?? {}) as { model?: unknown };
      if (typeof session.model !== "string") throw new HttpError(400, "session.model is required");
      return rtSecret(session.model, true);
    }],
    ["POST", new RegExp(`^${O}/apps:from-catalog$`), (m, body) => {
      const orgId = org(m[1]).id;
      const name = String(body.app_name ?? "");
      if (!/^[a-z][a-z0-9-]{1,62}[a-z0-9]$/.test(name)) throw new HttpError(400, "app_name is not a valid app name");
      if (apps(orgId).some((a) => a.app === name)) throw new HttpError(409, "an app with that name exists");
      const template = apps(orgId)[0] ?? notFound();
      state.apps[orgId] = [{ ...template, app: name, state: "warming", ready_replicas: 0, starting_replicas: 1, open_sessions: 0, spec_summary: { ...(template.spec_summary ?? {}), realtime_adapter: "2026-12-17" } }, ...apps(orgId)];
      record(orgId, "app.deploy", `app/${name}`);
      return { app: name, state: "warming", revision: String(body.ref ?? "") };
    }],
    ["GET", /^\/v1\/auth\/session$/, () => state.identity],
    ["GET", /^\/v1\/auth\/providers$/, () => ({ providers: ["email", "github", "google"], signup: true, emailCode: true })],
    ["POST", /^\/v1\/auth\/email\/start$/, (_m, body) => ({ email: String((body as { email?: string } | undefined)?.email ?? "").trim().toLowerCase() })],
    ["POST", /^\/v1\/auth\/email\/verify$/, (_m, body) => {
      // Demo: any six digits sign in.
      const b = body as { code?: string; return?: string } | undefined;
      if (!/^\d{6}$/.test(b?.code ?? "")) throw new HttpError(401, "that code is wrong or has expired");
      return { return: b?.return ?? "/" };
    }],
    ["POST", /^\/v1\/auth\/logout$/, () => null],
    ["GET", new RegExp(`^${O}/capabilities$`), () => ({model_apis:true})],
    ["GET", /^\/v1\/orgs$/, (_m,_body,url) => url.searchParams.get("page")==="1"?{organizations:state.orgs}:state.orgs],
    ["POST", /^\/v1\/orgs$/, (_m, body) => {
      const name = String((body as { name?: string } | undefined)?.name ?? "").trim();
      if (!name) throw new HttpError(400, "name is required");
      const created = { id: token("org").slice(0, 16), name, role: "owner", state: "active" };
      state.orgs = [...state.orgs, created];
      state.apps[created.id] = [];
      return created;
    }],
    ["PATCH", new RegExp(`^${O}$`), (m, body) => {
      const name = String(body.name ?? "").trim();
      if (name === "" || name.length > 80) throw new HttpError(400, "valid organization name required");
      const next = { ...org(m[1]), name };
      state.orgs = state.orgs.map((o) => (o.id === next.id ? next : o));
      record(next.id, "organization.rename", name);
      return next;
    }],
    ["GET", new RegExp(`^${O}/apps$`), (m) => {
      // Sessions come and go, so the live tiles and trend have something to show.
      const orgId = org(m[1]).id;
      state.apps[orgId] = apps(orgId).map((a) => {
        const capacity = a.open_sessions + a.available_slots;
        if (a.traffic_phase !== "serving" || capacity === 0 || Math.random() < 0.45) return a;
        const open = Math.min(capacity, Math.max(0, a.open_sessions + (Math.random() < 0.5 ? -1 : 1)));
        return { ...a, open_sessions: open, available_slots: capacity - open };
      });
      return { apps: apps(orgId) };
    }],
    ["GET", new RegExp(`^${A}$`), (m) => detail(m[1]!, m[2]!)],
    ["POST", new RegExp(`^${A}/(pause|resume|suspend)$`), (m) => {
      const current = app(m[1], m[2]);
      const action = m[3]!;
      if (action === "resume" && current.traffic_phase === "draining") {
        throw new HttpError(409, "wait for suspension to drain sessions and confirm worker stops before resuming");
      }
      const change: Partial<AppStatus> =
        action === "pause"
          ? { traffic_phase: "paused", admission_mode: "paused" }
          : action === "resume"
            ? { traffic_phase: "serving", admission_mode: "open" }
            : { traffic_phase: "suspended", admission_mode: "suspended", open_sessions: 0, ready_replicas: 0, starting_replicas: 0, available_slots: 0 };
      patchApp(m[1]!, m[2]!, change);
      record(m[1]!, `app.${action}`, `app/${m[2]}`);
      return detail(m[1]!, m[2]!);
    }],
    ["GET", new RegExp(`^${A}/deployments$`), (m) => (app(m[1], m[2]), state.deployments[key(m)] ?? [])],
    ["POST", new RegExp(`^${A}/deployments/([^/]+)/promote$`), (m) => {
      const current = (state.deployments[key(m)] ?? []).find((d) => d.id === m[3]) ?? notFound();
      if (!current.candidate_ready) throw new HttpError(409, "candidate revision has no ready replica");
      patchApp(m[1]!, m[2]!, { active_revision_id: current.revision_id, desired_revision_id: current.revision_id });
      record(m[1]!, "deployment.promote", `app/${m[2]}`);
      return patchDeployment(m, { state: "promoted", candidate_ready: false });
    }],
    ["POST", new RegExp(`^${A}/deployments/([^/]+)/cancel$`), (m) => {
      const current = app(m[1], m[2]);
      patchApp(m[1]!, m[2]!, { desired_revision_id: current.active_revision_id, starting_replicas: 0 });
      record(m[1]!, "deployment.cancel", `app/${m[2]}`);
      return patchDeployment(m, { state: "cancelled", candidate_ready: false });
    }],
    ["POST", new RegExp(`^${A}/revisions/([^/]+)/rollback$`), (m) => {
      app(m[1], m[2]);
      if (!(state.deployments[key(m)] ?? []).some((d) => d.revision_id === m[3] && d.state === "promoted")) notFound();
      const op: Deployment = { id: token("dep").slice(0, 20), app: m[2]!, revision_id: token("rev").slice(0, 24), rollback_source_revision_id: m[3], state: "staged", created_at: iso(Date.now()), updated_at: iso(Date.now()) };
      state.deployments[key(m)] = [op, ...(state.deployments[key(m)] ?? [])];
      patchApp(m[1]!, m[2]!, { desired_revision_id: op.revision_id, starting_replicas: 1 });
      record(m[1]!, "deployment.rollback", `app/${m[2]}`);
      return new Accepted(op);
    }],
    ["GET", new RegExp(`^${A}/revisions/([^/]+)/startup-log$`), (m) => {
      const failed = (state.deployments[key(m)] ?? []).find((d) => d.revision_id === m[3] && d.startup_failure);
      const output = state.diagnostics[key(m)]?.failures[0]?.untrusted_app_output ?? "";
      return failed?.startup_failure ? { ...failed.startup_failure, tail: output } : notFound();
    }],
    ["GET", new RegExp(`^${A}/logs$`), (m) => (app(m[1], m[2]), state.logs[key(m)] ?? [])],
    ["GET", new RegExp(`^${A}/diagnostics$`), (m) => {
      app(m[1], m[2]);
      const view = state.diagnostics[key(m)] ?? notFound();
      return view;
    }],
    ["GET", new RegExp(`^${O}/usage/report$`), (m, _b, url) => {
      const orgId = org(m[1]).id;
      const from = Date.parse(url.searchParams.get("from") ?? "");
      const to = Date.parse(url.searchParams.get("to") ?? "");
      const only = url.searchParams.get("app");
      if (Number.isNaN(from) || Number.isNaN(to) || to <= from || to - from > 31 * 86_400_000) {
        throw new HttpError(400, "use a nonempty UTC window of at most 31 days at microsecond precision");
      }
      const inWindow = <T extends { ended_at: string; app: string }>(rows: T[] = []): T[] =>
        rows.filter((r) => {
          const t = Date.parse(r.ended_at);
          return t >= from && t < to && (!only || r.app === only);
        });
      const sessions = inWindow(state.sessions[orgId]);
      const unconnected = inWindow(state.unconnected[orgId]);
      return {
        from: iso(from),
        to: iso(to),
        app: only ?? undefined,
        session_count: sessions.length,
        session_minutes: sessions.reduce((a, s) => a + s.session_minutes, 0),
        sessions,
        unconnected_count: unconnected.length,
        unconnected,
      };
    }],
    ["GET", new RegExp(`^${O}/members$`), (m,_body,url) => {const members=state.members[org(m[1]).id]??[];return url.searchParams.get("page")==="1"?{members}:members;}],
    ["PUT", new RegExp(`^${O}/members/([^/]+)/role$`), (m, body) => {
      const orgId = org(m[1]).id;
      const subject = decodeURIComponent(m[2]!);
      state.members[orgId] = (state.members[orgId] ?? []).map((p) => (p.subject === subject ? { ...p, role: String(body.role) } : p));
      record(orgId, "member.role", subject);
      return null;
    }],
    ["DELETE", new RegExp(`^${O}/members/([^/]+)$`), (m) => {
      const orgId = org(m[1]).id;
      const subject = decodeURIComponent(m[2]!);
      state.members[orgId] = (state.members[orgId] ?? []).filter((p) => p.subject !== subject);
      record(orgId, "member.remove", subject);
      return null;
    }],
    ["GET", new RegExp(`^${O}/invitations$`), (m) => ({ invitations: state.invitations[org(m[1]).id] ?? [] })],
    ["POST", new RegExp(`^${O}/invitations$`), (m, body) => {
      const orgId = org(m[1]).id;
      const email = String(body.email ?? "").trim().toLowerCase();
      if (!/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email)) throw new HttpError(400, "valid invite email and role required");
      const invite = { id: token("iv").slice(0, 11), email, role: String(body.role), invited_by: state.identity.email, state: "pending", expires_at: iso(Date.now() + 7 * 86_400_000) };
      state.invitations[orgId] = [invite, ...(state.invitations[orgId] ?? [])];
      record(orgId, "invitation.create", email);
      return { id: invite.id, token: token("inv"), expires_at: invite.expires_at };
    }],
    ["POST", new RegExp(`^${O}/invitations/([^/]+)/resend$`), (m) => {
      const invite = (state.invitations[org(m[1]).id] ?? []).find((i) => i.id === m[2]) ?? notFound();
      return { id: invite.id, token: token("inv"), expires_at: iso(Date.now() + 7 * 86_400_000) };
    }],
    ["DELETE", new RegExp(`^${O}/invitations/([^/]+)$`), (m) => {
      const orgId = org(m[1]).id;
      state.invitations[orgId] = (state.invitations[orgId] ?? []).map((i) => (i.id === m[2] ? { ...i, state: "cancelled", cancelled_at: iso(Date.now()) } : i));
      return null;
    }],
    ["GET", new RegExp(`^${O}/keys$`), (m) => state.keys[org(m[1]).id] ?? []],
    ["POST", new RegExp(`^${O}/keys$`), (m, body) => {
      const orgId = org(m[1]).id;
      const scopes = Array.isArray(body.scopes) ? body.scopes.map(String) : [];
      const name = String(body.name ?? "").trim();
      if (name === "" || scopes.length === 0) throw new HttpError(400, "valid key name and scopes required");
      const ttl = typeof body.ttl_seconds === "number" ? body.ttl_seconds : 86_400;
      const issued = { id: token("key").slice(0, 14), name, app: body.app ? String(body.app) : undefined, scopes, expires_at: iso(Date.now() + ttl * 1000) };
      state.keys[orgId] = [issued, ...(state.keys[orgId] ?? [])];
      record(orgId, "key.issue", `key/${name}`);
      // Test keys (scope realtime:test) carry the svc_test_ prefix, as the API issues them.
      return { ...issued, token: token(scopes.includes("realtime:test") ? "svc_test" : "svc") };
    }],
    ["POST", new RegExp(`^${O}/keys/([^/]+)/rotate$`), (m, body) => {
      const orgId = org(m[1]).id;
      const old = (state.keys[orgId] ?? []).find((k) => k.id === m[2]) ?? notFound();
      const ttl = typeof body.ttl_seconds === "number" ? body.ttl_seconds : 86_400;
      const overlap = typeof body.overlap_seconds === "number" ? body.overlap_seconds : 0;
      const next = { ...old, id: token("key").slice(0, 14), expires_at: iso(Date.now() + ttl * 1000), last_used_at: undefined, rotated_to: undefined };
      state.keys[orgId] = [next, ...(state.keys[orgId] ?? []).map((k) => (k.id === old.id ? { ...k, rotated_to: next.id, expires_at: iso(Date.now() + overlap * 1000) } : k))];
      record(orgId, "key.rotate", `key/${old.name}`);
      return { ...next, token: token("svc") };
    }],
    ["DELETE", new RegExp(`^${O}/keys/([^/]+)$`), (m) => {
      const orgId = org(m[1]).id;
      const found = (state.keys[orgId] ?? []).find((k) => k.id === m[2]) ?? notFound();
      state.keys[orgId] = (state.keys[orgId] ?? []).map((k) => (k.id === found.id ? { ...k, revoked_at: iso(Date.now()) } : k));
      record(orgId, "key.revoke", `key/${found.name}`);
      return null;
    }],
    ["GET", new RegExp(`^${O}/audit$`), (m) => state.audit[org(m[1]).id] ?? []],
    ["GET", new RegExp(`^${O}/archive$`), (m) => ({ org_id: org(m[1]).id, phase: state.archive[m[1]!] ?? "active", open_sessions: 0, unreleased_replicas: 0, open_allocations: 0 })],
    ["POST", new RegExp(`^${O}/archive$`), () => {
      throw new HttpError(409, "archiving is turned off in the demo");
    }],
  ];

  const reply = (status: number, data: unknown, error?: string): Response =>
    new Response(JSON.stringify({ ok: error === undefined, data, error }), {
      status,
      headers: { "Content-Type": "application/json", "X-Request-ID": `req_demo${(state.nextId += 1)}` },
    });

  // A server-sent event stream: an initial replay, then one frame every few seconds until the
  // reader goes away (ADR-103).
  const stream = (replay: string[], next: () => string | undefined, everyMs: number, signal: AbortSignal | null | undefined): Response => {
    const encoder = new TextEncoder();
    let cursor = 1;
    let timer: ReturnType<typeof setInterval> | undefined;
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        const send = (frame: string) => controller.enqueue(encoder.encode(frame));
        send("retry: 2000\n\n");
        for (const frame of replay) send(frame);
        timer = setInterval(() => {
          const frame = next();
          cursor += 1;
          send(frame ?? `: heartbeat\nid: ${cursor}.0\n\n`);
        }, everyMs);
        signal?.addEventListener("abort", () => {
          clearInterval(timer);
          try {
            controller.close();
          } catch {
            /* already closed */
          }
        }, { once: true });
      },
      cancel() {
        clearInterval(timer);
      },
    });
    return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
  };
  let frameId = 1;
  const frame = (event: string, data: unknown): string => `id: ${(frameId += 1)}.0\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`;

  return async (input, init) => {
    await new Promise((resolve) => setTimeout(resolve, 120 + Math.random() * 180));
    const url = new URL(input, "http://demo.invalid");
    const method = (init?.method ?? "GET").toUpperCase();
    try {
      const events = method === "GET" ? url.pathname.match(new RegExp(`^${O}/events/stream$`)) : null;
      if (events) {
        const list = scoped(events[1], url);
        return stream([], () => {
          const e = fixtures.nextEvent(list);
          return e ? frame("event", e) : undefined;
        }, 3_500, init?.signal);
      }
      const speech = method === "POST" ? url.pathname.match(new RegExp(`^${O}/models/([^/]+)/speech$`)) : null;
      if (speech) {
        org(speech[1]);
        const target = model(speech[2]);
        if (target.status !== "live") throw new HttpError(409, "this model is not available yet");
        const body = typeof init?.body === "string" ? (JSON.parse(init.body) as { input?: unknown }) : {};
        const text = typeof body.input === "string" ? body.input.trim() : "";
        if (text === "") throw new HttpError(400, "input is required");
        if (text.length > (target.max_input_characters ?? 4096)) throw new HttpError(400, "input is longer than this model accepts");
        const admitted = billing.admit(target, text.length);
        if (!admitted.ok) {
          throw new HttpError(402, admitted.reason === "insufficient_credit" ? "your credit does not cover this request" : "this request would pass your monthly limit");
        }
        const audio = demoSpeechStream(text, init?.signal ?? undefined, (delivered, seconds) => billing.record(target, text.length, admitted.cost, seconds, delivered));
        return new Response(audio, { status: 200, headers: { "Content-Type": "audio/wav" } });
      }
      const logs = method === "GET" ? url.pathname.match(new RegExp(`^${A}/logs/stream$`)) : null;
      if (logs) {
        const target = app(logs[1], logs[2]);
        const replay = Array.from({ length: 12 }, () => frame("log", fixtures.nextLogBatch(target)));
        return stream([frame("ready", {}), ...replay], () => frame("log", fixtures.nextLogBatch(target)), 1_200, init?.signal);
      }
    } catch (error) {
      if (error instanceof HttpError) return reply(error.status, null, error.message);
      throw error;
    }
    if (method === "GET" && /\/usage\/report\.csv$/.test(url.pathname)) {
      return new Response("record_type,session_id\ntotal,\n", { status: 200, headers: { "Content-Type": "text/csv" } });
    }
    for (const [verb, pattern, handler] of routes) {
      const match = verb === method ? url.pathname.match(pattern) : null;
      if (!match) continue;
      try {
        const body = typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : {};
        const data = handler(match, body, url);
        return data instanceof Accepted ? reply(202, data.data) : reply(200, data ?? null);
      } catch (error) {
        if (error instanceof HttpError) return reply(error.status, null, error.message);
        throw error;
      }
    }
    return reply(404, null, "organization resource not found");
  };
}
