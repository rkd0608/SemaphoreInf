// Deterministic fixture data for demo mode (npm run demo). Nothing here is real customer data.
import type {
  AppStatus,
  AuditEvent,
  Deployment,
  Diagnostics,
  Invitation,
  Member,
  Organization,
  ReplicaLog,
  ServiceKey,
  UsageSession,
  UsageUnconnected,
} from "../schemas";

const MIN = 60_000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;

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

const hex = (rand: () => number, n: number): string =>
  Array.from({ length: n }, () => Math.floor(rand() * 16).toString(16)).join("");
const iso = (ms: number): string => new Date(ms).toISOString();

export interface DemoState {
  orgs: Organization[];
  identity: { subject: string; email: string };
  apps: Record<string, AppStatus[]>;
  images: Record<string, string>;
  deployments: Record<string, Deployment[]>;
  logs: Record<string, ReplicaLog[]>;
  diagnostics: Record<string, Diagnostics>;
  outputRetention: Record<string, number>;
  sessions: Record<string, UsageSession[]>;
  unconnected: Record<string, UsageUnconnected[]>;
  members: Record<string, Member[]>;
  invitations: Record<string, Invitation[]>;
  keys: Record<string, ServiceKey[]>;
  audit: Record<string, AuditEvent[]>;
  archive: Record<string, string>;
  nextId: number;
}

interface AppSeed {
  name: string;
  image: string;
  perDay: number;
  meanMinutes: number;
  replicas: number;
  slots: number;
  phase: string;
  rollout?: boolean;
  starting?: number;
}

const APP_SEEDS: readonly AppSeed[] = [
  { name: "voice-concierge", image: "registry.example.test/northwind/voice-concierge", perDay: 46, meanMinutes: 7.5, replicas: 4, slots: 2, phase: "serving" },
  { name: "live-translate", image: "registry.example.test/northwind/live-translate", perDay: 28, meanMinutes: 14, replicas: 3, slots: 2, phase: "serving", rollout: true, starting: 1 },
  { name: "world-sim", image: "registry.example.test/northwind/world-sim", perDay: 9, meanMinutes: 31, replicas: 2, slots: 1, phase: "serving" },
  { name: "avatar-stream", image: "registry.example.test/northwind/avatar-stream", perDay: 14, meanMinutes: 11, replicas: 0, slots: 1, phase: "paused" },
  { name: "tutor-duplex", image: "registry.example.test/northwind/tutor-duplex", perDay: 5, meanMinutes: 18, replicas: 0, slots: 1, phase: "serving", starting: 1 },
];

const END_REASONS: readonly [string, number][] = [
  ["closed", 0.74],
  ["client_disconnected", 0.13],
  ["max_duration", 0.07],
  ["idle_timeout", 0.04],
  ["gateway_lost", 0.02],
];

function pickReason(rand: () => number): string {
  let roll = rand();
  for (const [reason, weight] of END_REASONS) {
    if (roll < weight) return reason;
    roll -= weight;
  }
  return "closed";
}

function buildOrg(state: DemoState, org: Organization, seeds: readonly AppSeed[], now: number, seed: number): void {
  const rand = rng(seed);
  const apps: AppStatus[] = [];
  const sessions: UsageSession[] = [];
  const unconnected: UsageUnconnected[] = [];
  for (const s of seeds) {
    const active = `rev_${hex(rand, 20)}`;
    const candidate = `rev_${hex(rand, 20)}`;
    const previous = `rev_${hex(rand, 20)}`;
    const replicaIds = Array.from({ length: Math.max(s.replicas, 1) }, () => `rep_${hex(rand, 12)}`);
    const open = s.phase === "serving" ? Math.floor(s.replicas * s.slots * (0.35 + rand() * 0.4)) : 0;
    apps.push({
      app: s.name,
      version: 3 + Math.floor(rand() * 20),
      spec_sha256: hex(rand, 64),
      state: "active",
      active_revision_id: active,
      desired_revision_id: s.rollout ? candidate : active,
      admission_mode: s.phase === "paused" ? "paused" : "open",
      traffic_phase: s.phase,
      open_sessions: open,
      ready_replicas: s.replicas,
      starting_replicas: s.starting ?? 0,
      available_slots: Math.max(s.replicas * s.slots - open, 0),
      session_path: `/v1/apps/${s.name}/sessions`,
    });
    state.images[`${org.id}/${s.name}`] = `${s.image}@sha256:${hex(rand, 64)}`;

    for (let day = 30; day >= 0; day -= 1) {
      const growth = 0.55 + (30 - day) / 55;
      const weekday = new Date(now - day * DAY).getUTCDay();
      const weekend = weekday === 0 || weekday === 6 ? 0.55 : 1;
      const count = Math.round(s.perDay * growth * weekend * (0.75 + rand() * 0.5));
      for (let i = 0; i < count; i += 1) {
        const hour = 7 + Math.floor((rand() + rand() + rand()) * 5);
        const dayStart = Math.floor((now - day * DAY) / DAY) * DAY;
        const start = dayStart + hour * HOUR + Math.floor(rand() * HOUR);
        const minutes = Math.max(0.2, -Math.log(1 - rand() * 0.98) * s.meanMinutes);
        const end = start + Math.round(minutes * MIN);
        if (end >= now) continue;
        const base = {
          session_id: `ses_${hex(rand, 16)}`,
          org_id: org.id,
          app: s.name,
          revision_id: day > 9 ? previous : active,
          replica_id: replicaIds[Math.floor(rand() * replicaIds.length)] ?? "rep_0",
          ended_at: iso(end),
        };
        if (rand() < 0.035) {
          unconnected.push({ ...base, admitted_at: iso(start), ended_at: iso(start + 20_000), end_reason: "handshake_failed", session_minutes: 0 });
        } else {
          sessions.push({ ...base, started_at: iso(start), end_reason: pickReason(rand), session_minutes: (end - start) / MIN });
        }
      }
    }

    const key = `${org.id}/${s.name}`;
    const ops: Deployment[] = [];
    if (s.rollout) {
      ops.push({ id: `dep_${hex(rand, 16)}`, app: s.name, revision_id: candidate, state: "staged", created_at: iso(now - 14 * MIN), updated_at: iso(now - 3 * MIN), candidate_ready: true });
    }
    ops.push({ id: `dep_${hex(rand, 16)}`, app: s.name, revision_id: active, state: "promoted", created_at: iso(now - 9 * DAY - 2 * HOUR), updated_at: iso(now - 9 * DAY) });
    if (s.name === "tutor-duplex") {
      ops.unshift({
        id: `dep_${hex(rand, 16)}`,
        app: s.name,
        revision_id: candidate,
        state: "staged",
        created_at: iso(now - 26 * MIN),
        updated_at: iso(now - 21 * MIN),
        startup_failure: { replica_id: replicaIds[0] ?? "rep_0", phase: "readiness", reason: "readiness_timeout", failed_at: iso(now - 21 * MIN) },
      });
    }
    ops.push(
      { id: `dep_${hex(rand, 16)}`, app: s.name, revision_id: `rev_${hex(rand, 20)}`, state: "superseded", created_at: iso(now - 16 * DAY), updated_at: iso(now - 16 * DAY + 4 * MIN) },
      { id: `dep_${hex(rand, 16)}`, app: s.name, revision_id: previous, state: "promoted", created_at: iso(now - 31 * DAY), updated_at: iso(now - 31 * DAY + 6 * MIN) },
    );
    state.deployments[key] = ops;

    state.logs[key] = replicaIds.slice(0, Math.max(s.replicas, s.starting ?? 0)).map((id, i) => ({
      replica_id: id,
      state: i < s.replicas ? "ready" : "starting",
      updated_at: iso(now - (i + 1) * 9_000),
      tail: [
        `${iso(now - 6 * MIN)} INFO  loading weights from /models (${(2.1 + i).toFixed(1)} GB)`,
        `${iso(now - 5 * MIN)} INFO  cuda device 0 ready, warmup pass 1/2`,
        `${iso(now - 4 * MIN)} INFO  warmup pass 2/2 complete in 3.${i}8s`,
        `${iso(now - 4 * MIN + 2000)} INFO  listening on 0.0.0.0:8000`,
        `${iso(now - 2 * MIN)} INFO  session accepted peer=gateway frames=pcm16/24k`,
        `${iso(now - 1 * MIN)} WARN  input jitter 84ms above target 60ms`,
        `${iso(now - 20_000)} INFO  session closed duration=96.4s`,
      ].join("\n"),
    }));

    const failures: Diagnostics["failures"] =
      s.name === "tutor-duplex"
        ? [{ kind: "startup", revision: candidate, replica: replicaIds[0] ?? "rep_0", generation: 1, phase: "readiness", reason: "readiness_timeout", at: iso(now - 21 * MIN), untrusted_app_output: "Traceback (most recent call last):\n  File \"/app/serve.py\", line 41, in <module>\n    model = load(os.environ[\"MODEL_DIR\"])\nRuntimeError: checkpoint tokenizer.json not found in /models" }]
        : s.name === "world-sim"
          ? [{ kind: "recycle", revision: active, replica: replicaIds[0] ?? "rep_0", generation: 14, phase: "gpu_baseline", reason: "gpu_memory_not_released", at: iso(now - 2 * DAY) }]
          : [];
    state.diagnostics[key] = {
      app: s.name,
      output_retention_hours: s.name === "tutor-duplex" ? 72 : 0,
      failures,
      events: [
        ["phase", "spec_validation", 50],
        ["phase", "worker_configuration", 46],
        ["phase", "image_pull", 44],
        ["phase", "container_creation", 43],
        ["state", "ready", 41],
        ["session", "held", 12],
        ["state", "draining", 8],
        ["state", "recycling", 8],
        ["phase", "device_baseline", 7],
        ["state", "ready", 7],
      ].map(([kind, name, ago], i) => ({
        at: iso(now - Number(ago) * MIN),
        revision: active,
        allocation: `alc_${hex(rand, 10)}`,
        replica: replicaIds[0],
        generation: i < 7 ? 1 : 2,
        kind: String(kind),
        name: String(name),
      })),
    };
    state.outputRetention[key] = state.diagnostics[key]?.output_retention_hours ?? 0;
  }
  state.apps[org.id] = apps;
  state.sessions[org.id] = sessions.sort((a, b) => a.ended_at.localeCompare(b.ended_at));
  state.unconnected[org.id] = unconnected.sort((a, b) => a.ended_at.localeCompare(b.ended_at));
}

export function createDemoState(now: number = Date.now()): DemoState {
  const state: DemoState = {
    orgs: [
      { id: "org_7f3k2m9x4q1b", name: "Northwind Labs", role: "owner", state: "active" },
      { id: "org_2c8d5n6p0r3t", name: "Northwind Sandbox", role: "developer", state: "active" },
    ],
    identity: { subject: "oid_demo_owner", email: "maya@northwind.example" },
    apps: {},
    images: {},
    deployments: {},
    logs: {},
    diagnostics: {},
    outputRetention: {},
    sessions: {},
    unconnected: {},
    members: {},
    invitations: {},
    keys: {},
    audit: {},
    archive: {},
    nextId: 1000,
  };
  const [main, sandbox] = state.orgs as [Organization, Organization];
  buildOrg(state, main, APP_SEEDS, now, 20261115);
  buildOrg(state, sandbox, [{ name: "echo-probe", image: "registry.example.test/northwind/echo", perDay: 3, meanMinutes: 2, replicas: 1, slots: 2, phase: "serving" }], now, 7);

  state.members[main.id] = [
    { subject: "oid_demo_owner", email: "maya@northwind.example", role: "owner" },
    { subject: "oid_demo_admin", email: "tomas@northwind.example", role: "admin" },
    { subject: "oid_demo_dev1", email: "priya@northwind.example", role: "developer" },
    { subject: "oid_demo_dev2", email: "lin@northwind.example", role: "developer" },
    { subject: "oid_demo_view", email: "finance@northwind.example", role: "viewer" },
  ];
  state.members[sandbox.id] = [
    { subject: "oid_demo_admin", email: "tomas@northwind.example", role: "owner" },
    { subject: "oid_demo_owner", email: "maya@northwind.example", role: "developer" },
  ];
  state.invitations[main.id] = [
    { id: "iv_4h7j2k9m", email: "omar@northwind.example", role: "developer", invited_by: "maya@northwind.example", state: "pending", expires_at: iso(now + 5 * DAY) },
    { id: "iv_1b3c5d7f", email: "ines@northwind.example", role: "viewer", invited_by: "tomas@northwind.example", state: "redeemed", expires_at: iso(now - 2 * DAY), redeemed_at: iso(now - 6 * DAY) },
  ];
  state.invitations[sandbox.id] = [];
  state.keys[main.id] = [
    { id: "key_9a8b7c6d5e", name: "ci-deploy", scopes: ["apps:read", "deploy:write"], expires_at: iso(now + 21 * DAY), last_used_at: iso(now - 14 * MIN) },
    { id: "key_1f2e3d4c5b", name: "billing-export", scopes: ["usage:read"], expires_at: iso(now + 3 * DAY), last_used_at: iso(now - 26 * HOUR) },
    { id: "key_6g7h8i9j0k", name: "voice-web-client", app: "voice-concierge", scopes: ["sessions:mint"], expires_at: iso(now + 12 * DAY), last_used_at: iso(now - 40_000) },
    { id: "key_0z9y8x7w6v", name: "old-ci", scopes: ["apps:read", "deploy:write"], expires_at: iso(now + 2 * DAY), revoked_at: iso(now - 9 * DAY), rotated_to: "key_9a8b7c6d5e" },
  ];
  state.keys[sandbox.id] = [];
  const audit = (id: number, ago: number, actor: string, kind: string, action: string, target: string, result = "succeeded"): AuditEvent => ({
    id,
    actor_kind: kind,
    actor_id: actor,
    action,
    target,
    created_at: iso(now - ago),
    result,
    request_id: `req_${id.toString(16)}a41c`,
  });
  state.audit[main.id] = [
    audit(418, 3 * MIN, "key_9a8b7c6d5e", "service_key", "deployment.stage", "app/live-translate"),
    audit(417, 21 * MIN, "key_9a8b7c6d5e", "service_key", "deployment.stage", "app/tutor-duplex"),
    audit(416, 2 * HOUR, "priya@northwind.example", "human", "app.pause", "app/avatar-stream"),
    audit(415, 5 * HOUR, "lin@northwind.example", "human", "deployment.promote", "app/world-sim", "denied"),
    audit(414, 26 * HOUR, "maya@northwind.example", "human", "invitation.create", "omar@northwind.example"),
    audit(413, 2 * DAY, "tomas@northwind.example", "human", "app_output.set", "app/tutor-duplex"),
    audit(412, 6 * DAY, "tomas@northwind.example", "human", "member.role", "ines@northwind.example"),
    audit(411, 9 * DAY, "maya@northwind.example", "human", "key.rotate", "key/old-ci"),
    audit(410, 9 * DAY + HOUR, "key_0z9y8x7w6v", "service_key", "deployment.promote", "app/voice-concierge"),
    audit(409, 12 * DAY, "maya@northwind.example", "human", "key.issue", "key/voice-web-client"),
  ];
  state.audit[sandbox.id] = [audit(12, 3 * DAY, "tomas@northwind.example", "human", "app.deploy", "app/echo-probe")];
  return state;
}
