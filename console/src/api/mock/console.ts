// Demo-mode stand-ins for the console reads and live streams (ADR-102, ADR-103), derived from the
// demo apps so the numbers agree across pages. Nothing here is real customer data.
import type { AppStatus, ConsoleColdStart, ConsoleEvent, ConsoleSession, ConsoleSummary, ConsoleWorker, LogBatch, Series, SeriesWindow, SessionTiming, WorkerGPU } from "../schemas";

const MIN = 60_000;
const iso = (ms: number): string => new Date(ms).toISOString();
const PAGE = 50;

function rng(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}
const seedOf = (text: string): number => Array.from(text).reduce((h, c) => (Math.imul(h, 31) + c.charCodeAt(0)) >>> 0, 7);
const hex = (rand: () => number, n: number): string => Array.from({ length: n }, () => Math.floor(rand() * 16).toString(16)).join("");

const PLACEMENTS = ["012345678901/us-east-1/subnet-0a1", "project-e00demo/eu-north1/vpcsubnet-e00demo"];
const END_REASONS = ["client_closed", "client_closed", "closed", "idle_timeout", "max_duration", "replica_lost", "ended_by_org", "handshake_failed"];

export interface ConsoleFixtures {
  workers(app: AppStatus): ConsoleWorker[];
  sessions(app: AppStatus): ConsoleSession[];
  summary(apps: readonly AppStatus[]): ConsoleSummary;
  series(apps: readonly AppStatus[], window: SeriesWindow): Series;
  activity(apps: readonly AppStatus[], limit: number): ConsoleEvent[];
  nextEvent(apps: readonly AppStatus[]): ConsoleEvent | undefined;
  nextLogBatch(app: AppStatus): LogBatch;
  sessionPage(app: AppStatus, state: string, cursor: string): { sessions: ConsoleSession[]; next?: string };
  coldStart(apps: readonly AppStatus[], window: string): ConsoleColdStart;
}

/** A plausible voice-agent measurement: first output in a few hundred ms, replies a little slower. */
function demoTiming(rand: () => number, live: boolean): SessionTiming {
  const replies = Array.from({ length: 3 + Math.floor(rand() * (live ? 6 : 14)) }, () => Math.round(300 + rand() * 260 + (rand() < 0.1 ? 900 : 0)));
  const sorted = [...replies].sort((a, b) => a - b);
  const rank = (p: number): number | undefined => sorted[Math.max(0, Math.ceil(p * sorted.length) - 1)];
  const first = Math.round(220 + rand() * 180);
  return {
    first_output_ms: first, first_response_ms: first + Math.round(rand() * 40), replies: replies.length,
    reply_p50_ms: rank(0.5), reply_p95_ms: rank(0.95), reply_max_ms: sorted[sorted.length - 1],
    max_stall_ms: Math.round(900 + rand() * 2400), reply_ms: replies,
  };
}

/** A plausible GPU reading: use follows the share of busy slots; memory holds the model. */
function demoGpu(rand: () => number, load: number, devices: number, launched: number): WorkerGPU {
  const util = (): number => Math.min(100, Math.max(0, Math.round(8 + load * 78 + (rand() - 0.5) * 14)));
  const total = 81_559;
  const gpus = Array.from({ length: devices }, (_, index) => ({
    index, uuid: demoUUID(launched, index), name: "NVIDIA H100 80GB HBM3", util_pct: util(), mem_used_mib: Math.round(total * (0.52 + load * 0.3)), mem_total_mib: total,
    temp_c: Math.round(38 + load * 30), power_w: Math.round(90 + load * 520),
  }));
  const at = Math.max(launched + 80_000, Date.now() - 4_000);
  const history = Array.from({ length: 90 }, (_, k) => ({
    t: iso(at - (89 - k) * 10_000), util_pct: util(), mem_used_mib: gpus.reduce((s, g) => s + g.mem_used_mib, 0), mem_total_mib: total * devices,
  }));
  return { sampled_at: iso(at), gpus, history };
}

function demoUUID(launched: number, index: number): string {
  const tail = (launched % 0xffffffffffff).toString(16).padStart(12, "0");
  return `GPU-${index.toString(16).padStart(8, "0")}-5e3a-4c1d-9b7e-${tail}`;
}

/** A plausible launch: provider start, enrollment, artifact verification, then the gateway path. */
function demoLaunch(launched: number, rand: () => number): NonNullable<ConsoleWorker["launch"]> {
  const steps: [string, number][] = [
    ["running", 28], ["challenge_issued", 2], ["credential_redeemed", 1], ["agent_joined", 9],
    ["artifact_grants_issued", 3], ["artifact_verified", 7], ["replica_claimed", 5], ["admittable", 21],
  ];
  let at = launched;
  let since = 0;
  const milestones = steps.map(([name, seconds]) => {
    at += Math.round(seconds * 1000 * (0.85 + rand() * 0.4));
    since += seconds * (0.85 + rand() * 0.3);
    return { name, at: iso(at), since_intent_seconds: Math.round(since * 10) / 10, step_seconds: Math.round(seconds * 10) / 10 };
  });
  return { started_at: iso(launched), milestones, admittable_seconds: Math.round(since * 10) / 10 };
}

function latencyOf(ended: readonly ConsoleSession[]): ConsoleSummary["latency"] {
  const firsts = ended.flatMap((x) => (x.timing?.first_output_ms === undefined ? [] : [x.timing.first_output_ms])).sort((a, b) => a - b);
  const replies = ended.flatMap((x) => (x.timing?.reply_p50_ms === undefined ? [] : [x.timing.reply_p50_ms])).sort((a, b) => a - b);
  const at = (xs: readonly number[], p: number): number | undefined => xs[Math.max(0, Math.ceil(p * xs.length) - 1)];
  return { first_output_p50_ms: at(firsts, 0.5), first_output_p95_ms: at(firsts, 0.95), reply_p50_ms: at(replies, 0.5), sessions: firsts.length };
}

export function createConsoleFixtures(now: number = Date.now()): ConsoleFixtures {
  let eventId = 1_000;
  let logTick = 0;
  const event = (kind: string, app: string, subject: string, at: number, fields: Record<string, unknown> = {}): ConsoleEvent => ({
    id: (eventId += 1), at: iso(at), kind, app, revision: "", subject, fields,
  });

  const workerCache = new Map<string, ConsoleWorker[]>();
  function workers(app: AppStatus): ConsoleWorker[] {
    const cached = workerCache.get(app.app);
    if (cached) return cached;
    const rand = rng(seedOf(`workers/${app.app}`));
    const slots = Math.max(1, Math.round((app.open_sessions + app.available_slots) / Math.max(app.ready_replicas, 1)));
    let open = app.open_sessions;
    const out: ConsoleWorker[] = [];
    for (let i = 0; i < app.ready_replicas + app.starting_replicas; i += 1) {
      const id = `${app.app.slice(0, 6)}-${hex(rand, 16)}`;
      const starting = i >= app.ready_replicas;
      const busy = starting ? 0 : Math.min(slots, open);
      open -= busy;
      const launched = now - (starting ? 40_000 : Math.floor(20 + rand() * 300) * MIN);
      const phase = starting ? "starting" : busy === 0 ? "idle" : "ready";
      const gpu = starting ? undefined : demoGpu(rand, busy / Math.max(slots, 1), i % 3 === 0 ? 2 : 1, launched);
      // A 2-GPU worker holds its set; the first worker shows a GPU taken out of service (Plan 38 M7).
      const devices = gpu && gpu.gpus.length > 1
        ? gpu.gpus.map((g) => (i === 0 && g.index === 1
          ? { uuid: g.uuid ?? "", health: "quarantined", reason: "xid_79", changed_at: iso(now - 4 * MIN) }
          : { uuid: g.uuid ?? "", health: "healthy" }))
        : undefined;
      out.push({
        id, app: app.app, revision: app.active_revision_id, phase, placement: PLACEMENTS[i % PLACEMENTS.length], slots, busy,
        launched_at: iso(launched), gpu, devices,
        launch: starting ? undefined : demoLaunch(launched, rand),
        events: [
          event("worker.intent", app.app, id, launched),
          event("worker.running", app.app, id, launched + 2_000),
          event("replica.starting", app.app, `r-${id}`, launched + 46_000),
          ...(starting ? [] : [event("replica.ready", app.app, `r-${id}`, launched + 78_000)]),
        ],
      });
    }
    workerCache.set(app.app, out);
    return out;
  }

  const sessionCache = new Map<string, ConsoleSession[]>();
  function sessions(app: AppStatus): ConsoleSession[] {
    const cached = sessionCache.get(app.app);
    if (cached) return cached;
    const rand = rng(seedOf(`sessions/${app.app}`));
    const fleet = workers(app).filter((w) => w.phase !== "starting");
    const out: ConsoleSession[] = [];
    const make = (i: number, live: boolean): ConsoleSession => {
      const id = hex(rand, 32);
      const admitted = now - (live ? Math.floor(rand() * 9 * MIN) : Math.floor((i + 1) * 3.7 * MIN));
      const worker = fleet.length > 0 ? fleet[i % fleet.length]?.id : undefined;
      const moved = rand() < 0.08;
      const reason = END_REASONS[Math.floor(rand() * END_REASONS.length)];
      const started = admitted + 300 + Math.floor(rand() * 900);
      const ended = live ? undefined : started + Math.floor((1 + rand() * 12) * MIN);
      const waiting = live && i === 0 && app.available_slots === 0;
      const events = [event("session.admitted", app.app, id, admitted, { replica: worker })];
      if (!waiting) events.push(event("session.connected", app.app, id, started));
      if (moved) events.push(event("session.moved", app.app, id, started + 90_000, { from: "replica-old", to: worker }));
      const timing = waiting ? undefined : demoTiming(rand, live);
      if (ended !== undefined) events.push(event("session.ended", app.app, id, ended, { reason, ...(timing?.first_output_ms === undefined ? {} : { first_output_ms: timing.first_output_ms }) }));
      return {
        id, app: app.app, revision: app.active_revision_id, worker, moved,
        state: ended !== undefined ? "ended" : waiting ? "admitted" : "connected",
        admitted_at: iso(admitted), started_at: waiting ? undefined : iso(started),
        ended_at: ended === undefined ? undefined : iso(ended), end_reason: ended === undefined ? undefined : reason, timing, events,
      };
    };
    for (let i = 0; i < app.open_sessions; i += 1) out.push(make(i, true));
    for (let i = 0; i < 120; i += 1) out.push(make(i, false));
    out.sort((a, b) => b.admitted_at.localeCompare(a.admitted_at));
    sessionCache.set(app.app, out);
    return out;
  }

  const STEPS: Readonly<Record<SeriesWindow, [number, number]>> = { "1h": [60, 60], "6h": [300, 72], "24h": [900, 96], "7d": [3600, 168] };

  return {
    workers,
    sessions,
    sessionPage(app, state, cursor) {
      const all = sessions(app).filter((s) => (state === "live" ? s.state !== "ended" : state === "ended" ? s.state === "ended" : true));
      const start = cursor === "" ? 0 : Number.parseInt(atob(cursor), 10) || 0;
      const page = all.slice(start, start + PAGE);
      return { sessions: page, next: start + PAGE < all.length ? btoa(String(start + PAGE)) : undefined };
    },
    coldStart(apps, window) {
      const hours = window === "1h" ? 1 : window === "7d" ? 168 : window === "30d" ? 720 : 24;
      const fleet = apps.flatMap(workers).filter((w) => w.phase !== "starting");
      const launches = Math.max(1, fleet.length) * (hours <= 1 ? 1 : hours <= 24 ? 3 : hours <= 168 ? 12 : 40);
      const rand = rng(seedOf(`cold-start/${window}/${apps.map((a) => a.app).join(",")}`));
      const base: [string, number][] = [
        ["running", 31], ["challenge_issued", 2], ["credential_redeemed", 1.5], ["agent_joined", 9],
        ["artifact_grants_issued", 3], ["artifact_verified", 7], ["replica_claimed", 5], ["admittable", 22],
      ];
      const steps = base.map(([name, seconds]) => ({
        name, count: launches,
        p50_seconds: Math.round(seconds * (0.9 + rand() * 0.3) * 10) / 10,
        p95_seconds: Math.round(seconds * (1.6 + rand() * 0.9) * 10) / 10,
      }));
      const total = Math.round(steps.reduce((sum, s) => sum + s.p50_seconds, 0) * 10) / 10;
      const p95 = Math.round(steps.reduce((sum, s) => sum + s.p95_seconds, 0) * 10) / 10;
      return {
        from: iso(Date.now() - hours * 3_600_000), to: iso(Date.now()), window,
        launches, admittable_p50_seconds: total, admittable_p95_seconds: p95, steps,
      };
    },
    summary(apps) {
      const all = apps.flatMap(workers);
      const byPhase: Record<string, number> = {};
      for (const w of all) byPhase[w.phase] = (byPhase[w.phase] ?? 0) + 1;
      const live = apps.flatMap((a) => sessions(a).filter((s) => s.state !== "ended"));
      return {
        sessions: { waiting: live.filter((s) => s.state === "admitted").length, connected: live.filter((s) => s.state === "connected").length },
        workers: byPhase,
        apps_serving: apps.filter((a) => a.ready_replicas > 0).length,
        latency: latencyOf(apps.flatMap((a) => sessions(a).filter((x) => x.state === "ended").slice(0, 40))),
        at: iso(Date.now()),
      };
    },
    series(apps, window) {
      const [step, n] = STEPS[window];
      const end = Math.floor(Date.now() / (step * 1000)) * step * 1000 + step * 1000;
      const rand = rng(seedOf(`series/${window}/${apps.map((a) => a.app).join(",")}`));
      const rate = Math.max(1, apps.reduce((sum, a) => sum + a.open_sessions, 0)) * (step / 600);
      const buckets = Array.from({ length: n }, (_, i) => iso(end - (n - i) * step * 1000));
      const admitted = buckets.map((_, i) => Math.max(0, Math.round(rate * (0.7 + 0.5 * Math.sin(i / (n / 6)) + rand() * 0.4))));
      return {
        window, step_seconds: step, buckets,
        counts: {
          "session.admitted": admitted,
          "session.connected": admitted.map((v) => Math.max(0, v - (rand() < 0.2 ? 1 : 0))),
          "session.ended": admitted.map((v) => Math.max(0, Math.round(v * (0.85 + rand() * 0.2)))),
          "session.moved": admitted.map(() => (rand() < 0.05 ? 1 : 0)),
        },
        latency: {
          first_output_p50_ms: admitted.map((v) => (v === 0 ? null : Math.round(260 + rand() * 120))),
          reply_p50_ms: admitted.map((v) => (v === 0 ? null : Math.round(360 + rand() * 160))),
        },
      };
    },
    activity(apps, limit) {
      const fromSessions = apps.flatMap((a) => sessions(a).flatMap((s) => s.events));
      const fromWorkers = apps.flatMap((a) => workers(a).flatMap((w) => w.events));
      return [...fromSessions, ...fromWorkers].sort((a, b) => b.at.localeCompare(a.at)).slice(0, limit);
    },
    nextEvent(apps) {
      const app = apps[Math.floor(Math.random() * apps.length)];
      if (app === undefined) return undefined;
      const kinds = ["session.admitted", "session.connected", "session.ended", "session.ended", "replica.ready", "worker.running"];
      const kind = kinds[Math.floor(Math.random() * kinds.length)] ?? "session.admitted";
      return event(kind, app.app, hex(Math.random, 32), Date.now(), kind === "session.ended" ? { reason: "client_closed" } : {});
    },
    nextLogBatch(app) {
      logTick += 1;
      const fleet = workers(app).filter((w) => w.phase !== "starting");
      const worker = fleet[logTick % Math.max(fleet.length, 1)]?.id ?? `${app.app}-0`;
      const texts = [
        "session opened: audio 16 kHz mono",
        "asr partial in 412 ms",
        "llm first token after 288 ms",
        "tts first audio chunk after 121 ms",
        "turn done in 391 ms",
        "kv cache at 71% of budget",
      ];
      const line = texts[logTick % texts.length] ?? "";
      const stream = logTick % 5 === 0 ? "platform" : logTick % 11 === 0 ? "stderr" : "stdout";
      return {
        replica: `r-${worker}`, incarnation: "c1", dropped: logTick % 17 === 0 ? 120 : undefined,
        lines: [{ t: iso(Date.now()), stream, text: stream === "platform" ? "worker.ready" : stream === "stderr" ? "warn: vad threshold clipped 3 frames" : line }],
      };
    },
  };
}
