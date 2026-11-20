// In-browser stand-in for the organization API, used only in demo mode. It mirrors the routes,
// envelope and status codes of pkg/appapi closely enough to exercise every console flow.
import type { Transport } from "../client";
import type { AppStatus, AuditEvent, Deployment } from "../schemas";
import { createConsoleFixtures } from "./console";
import { createDemoState, type DemoState } from "./data";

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

export function createDemoTransport(state: DemoState = createDemoState()): Transport {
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
    ["GET", new RegExp(`^${O}/workers$`), (m, _b, url) => ({ workers: scoped(m[1], url).flatMap(fixtures.workers) })],
    ["GET", new RegExp(`^${O}/workers/([^/]+)$`), (m, _b, url) => scoped(m[1], url).flatMap(fixtures.workers).find((w) => w.id === m[2]) ?? notFound()],
    ["GET", new RegExp(`^${O}/activity$`), (m, _b, url) => ({ events: fixtures.activity(scoped(m[1], url), 50) })],
  ];
  const routes: [string, RegExp, Handler][] = [
    ...consoleRoutes,
    ["GET", /^\/v1\/auth\/session$/, () => state.identity],
    ["POST", /^\/v1\/auth\/logout$/, () => null],
    ["GET", /^\/v1\/orgs$/, () => state.orgs],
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
      return { ...view, output_retention_hours: state.outputRetention[key(m)] ?? 0 };
    }],
    ["GET", new RegExp(`^${A}/app-output$`), (m) => ({ app: app(m[1], m[2]).app, retention_hours: state.outputRetention[key(m)] ?? 0 })],
    ["PUT", new RegExp(`^${A}/app-output$`), (m, body) => {
      const hours = body.retention_hours;
      if (typeof hours !== "number" || !Number.isInteger(hours) || hours < 0 || hours > 720) throw new HttpError(400, "retention_hours (0-720) required");
      app(m[1], m[2]);
      state.outputRetention[key(m)] = hours;
      record(m[1]!, "app_output.set", `app/${m[2]}`);
      return { app: m[2], retention_hours: hours };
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
    ["GET", new RegExp(`^${O}/members$`), (m) => state.members[org(m[1]).id] ?? []],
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
      return { ...issued, token: token("svc") };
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
      const logs = method === "GET" ? url.pathname.match(new RegExp(`^${A}/logs/stream$`)) : null;
      if (logs) {
        const target = app(logs[1], logs[2]);
        if ((state.outputRetention[key(logs)] ?? 0) === 0) {
          return stream([frame("notice", { output: "off", hint: "app output collection is off; turn it on in this app's settings" })], () => undefined, 15_000, init?.signal);
        }
        const replay = Array.from({ length: 12 }, () => frame("log", fixtures.nextLogBatch(target)));
        return stream(replay, () => frame("log", fixtures.nextLogBatch(target)), 1_200, init?.signal);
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
