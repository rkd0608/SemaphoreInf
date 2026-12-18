// Response shapes of the organization API (pkg/appapi, pkg/directory/appdir). Every response is
// parsed here before the UI uses it. Unknown extra fields are ignored; missing or mistyped
// fields fail loudly.
import { z } from "zod";

const time = z.string().min(1);
const list = <T extends z.ZodType>(item: T) => z.array(item).nullish().transform((v) => v ?? []);

export const organization = z.object({ id: z.string(), name: z.string(), role: z.string(), state: z.string() });
export type Organization = z.infer<typeof organization>;
export const organizations = list(organization);

export const identity = z.object({ subject: z.string(), email: z.string() });

/** Sign-in choices the hosted API offers (Auth0 connections). Names only, never secrets. */
export const loginProviders = z.object({ providers: z.array(z.string()), signup: z.boolean(), emailCode: z.boolean().optional() });
export type LoginProviders = z.infer<typeof loginProviders>;
export type Identity = z.infer<typeof identity>;

export const appStatus = z.object({
  app: z.string(),
  app_id: z.string().optional(),
  version: z.number(),
  spec_sha256: z.string(),
  state: z.string(),
  active_revision_id: z.string(),
  desired_revision_id: z.string(),
  admission_mode: z.string(),
  traffic_phase: z.string(),
  open_sessions: z.number(),
  ready_replicas: z.number(),
  starting_replicas: z.number(),
  available_slots: z.number(),
  session_path: z.string(),
  // The serving revision's GPU set per replica (Plan 38): count 0 is CPU only.
  spec_summary: z.looseObject({ gpu: z.object({ type: z.string().optional().default(""), count: z.number().optional().default(0) }).optional(), realtime_adapter: z.string().optional() }).optional(),
});
export type AppStatus = z.infer<typeof appStatus>;

export const appPage = z.object({ apps: list(appStatus), next_after: z.string().optional() });

const resolvedImage = z.looseObject({ digest: z.string().optional(), reference: z.string().optional() });

export const appDetail = appStatus.extend({
  secret_versions: list(z.string()),
  resolved_image: resolvedImage.nullish(),
});
export type AppDetail = z.infer<typeof appDetail>;

// What a warming app is doing right now: each machine's stage, its weight download, and each
// replica's start-up step. Read from the app's runtime view.
const weightProgress = z.object({ downloaded_bytes: z.number(), total_bytes: z.number(), updated_at: time });
/** A revision the crash-loop guard stopped: it failed start-up the same way too often (ADR-144). */
const startFailed = z.object({
  phase: z.string(),
  reason: z.string(),
  failures: z.number(),
  window_seconds: z.number(),
  replica_id: z.string(),
  failed_at: time,
  message: z.string(),
});
export type StartFailed = z.infer<typeof startFailed>;

export const appRuntime = z.object({
  runtime: z
    .looseObject({
      allocations: list(z.looseObject({ allocation_id: z.string(), revision_id: z.string(), phase: z.string(), weights: weightProgress.optional() })),
      replicas: list(z.looseObject({ replica_id: z.string(), revision_id: z.string().optional().default(""), phase: z.string(), startup_phase: z.string().optional().default("") })),
      revisions: list(z.looseObject({ revision_id: z.string(), preparation: z.string().optional().default(""), preparation_failure: z.string().optional().default(""), start_failed: startFailed.nullish() })),
    })
    .nullish(),
});
export type AppRuntime = z.infer<typeof appRuntime>;

const startupFailure = z.object({ replica_id: z.string(), phase: z.string(), reason: z.string(), failed_at: time });
export type StartupFailure = z.infer<typeof startupFailure>;
export const startupFailureLog = startupFailure.extend({ tail: z.string() });

export const deployment = z.object({
  id: z.string(),
  app: z.string(),
  revision_id: z.string(),
  rollback_source_revision_id: z.string().optional(),
  state: z.string(),
  created_at: time,
  updated_at: time,
  candidate_ready: z.boolean().optional(),
  startup_failure: startupFailure.nullish(),
  start_failed: startFailed.nullish(),
});
export type Deployment = z.infer<typeof deployment>;
export const deployments = list(deployment);

export const replicaLog = z.object({ replica_id: z.string(), state: z.string(), tail: z.string(), updated_at: time });
export type ReplicaLog = z.infer<typeof replicaLog>;
export const replicaLogs = list(replicaLog);


const diagnosticEvent = z.object({
  at: time,
  revision: z.string(),
  allocation: z.string().optional(),
  replica: z.string().optional(),
  generation: z.number().optional(),
  kind: z.string(),
  name: z.string(),
});
export type DiagnosticEvent = z.infer<typeof diagnosticEvent>;
const diagnosticFailure = z.object({
  kind: z.string(),
  revision: z.string(),
  replica: z.string(),
  generation: z.number(),
  phase: z.string(),
  reason: z.string(),
  at: time,
  untrusted_app_output: z.string().optional(),
});
export type DiagnosticFailure = z.infer<typeof diagnosticFailure>;
export const diagnostics = z.object({
  app: z.string(),
  output_retention_hours: z.number(),
  events: list(diagnosticEvent),
  failures: list(diagnosticFailure),
});
export type Diagnostics = z.infer<typeof diagnostics>;

export const usageSession = z.object({
  session_id: z.string(),
  org_id: z.string(),
  app: z.string(),
  app_id: z.string().optional(),
  revision_id: z.string(),
  replica_id: z.string(),
  started_at: time,
  ended_at: time,
  end_reason: z.string(),
  session_minutes: z.number(),
});
export type UsageSession = z.infer<typeof usageSession>;
const usageUnconnected = usageSession.omit({ started_at: true }).extend({ admitted_at: time });
export type UsageUnconnected = z.infer<typeof usageUnconnected>;
export const usageReport = z.object({
  next_cursor: z.string().optional(),
  from: time,
  to: time,
  app: z.string().optional(),
  session_count: z.number(),
  session_minutes: z.number(),
  sessions: list(usageSession),
  unconnected_count: z.number(),
  unconnected: list(usageUnconnected),
});
export type UsageReport = z.infer<typeof usageReport>;

// Attributed cost (ADR-108, P22-A5): integer micro-units of the operator's currency, split by
// the wall-clock minutes each worker served. Session plus idle always equals billed.
export const costTotals = z.object({
  workers: z.number(),
  unpriced: z.number().optional(),
  worker_seconds: z.number(),
  gpu_seconds: z.number(),
  billed_micros: z.number(),
  session_micros: z.number(),
  idle_micros: z.number(),
  session_minutes: z.number(),
  micros_per_session_minute: z.number().optional(),
  session_micros_per_minute: z.number().optional(),
});
export type CostTotals = z.infer<typeof costTotals>;
export const costGroup = costTotals.extend({ app: z.string(), revision: z.string().optional() });
export type CostGroup = z.infer<typeof costGroup>;
export const costBudget = z.object({
  app: z.string().optional(),
  period: z.string(),
  limit_micros: z.number(),
  alert_percent: z.number(),
  spent_micros: z.number(),
  percent: z.number(),
  alerted_percent: z.number().optional(),
  updated_at: time.optional(),
});
export type CostBudget = z.infer<typeof costBudget>;
export const consoleCost = z.object({
  from: time,
  to: time,
  window: z.string(),
  app: z.string().optional(),
  totals: costTotals,
  groups: list(costGroup),
  budget: costBudget.nullish(),
});
export type ConsoleCost = z.infer<typeof consoleCost>;

export const member = z.object({ subject: z.string(), email: z.string(), role: z.string() });
export type Member = z.infer<typeof member>;
export const members = list(member);

export const invitation = z.object({
  id: z.string(),
  email: z.string(),
  role: z.string(),
  invited_by: z.string(),
  state: z.string(),
  expires_at: time,
  redeemed_at: time.nullish(),
  cancelled_at: time.nullish(),
});
export type Invitation = z.infer<typeof invitation>;
export const invitationPage = z.object({ invitations: list(invitation), next: z.string().optional() });
export const issuedInvite = z.object({ id: z.string(), token: z.string(), expires_at: time });
export type IssuedInvite = z.infer<typeof issuedInvite>;

export const serviceKey = z.object({
  id: z.string(),
  name: z.string(),
  app: z.string().optional(),
  scopes: list(z.string()),
  expires_at: time,
  revoked_at: time.nullish(),
  rotated_to: z.string().optional(),
  last_used_at: time.nullish(),
  token: z.string().optional(),
});
export type ServiceKey = z.infer<typeof serviceKey>;
export const serviceKeys = list(serviceKey);
export const sessionGrant = z.object({ token: z.string(), expires_at: time.optional() });
export const empty = z.unknown();

export const auditEvent = z.object({
  id: z.number(),
  actor_kind: z.string(),
  actor_id: z.string(),
  action: z.string(),
  target: z.string(),
  created_at: time,
  result: z.string(),
  request_id: z.string().optional(),
});
export type AuditEvent = z.infer<typeof auditEvent>;
export const auditEvents = list(auditEvent);

export const archiveStatus = z.object({
  org_id: z.string(),
  phase: z.string(),
  requested_at: time.nullish(),
  archived_at: time.nullish(),
  open_sessions: z.number(),
  unreleased_replicas: z.number(),
  open_allocations: z.number(),
});
export type ArchiveStatus = z.infer<typeof archiveStatus>;

export const nothing = z.unknown().transform(() => null);

/** A CLI sign-in waiting for approval in the console (ADR-098). */
export const deviceLogin = z.object({
  user_code: z.string(),
  label: z.string().optional(),
  requested_at: z.string(),
  expires_at: z.string(),
});
export type DeviceLogin = z.infer<typeof deviceLogin>;
export const deviceDecision = z.object({ approved: z.boolean() });

// Console reads and live streams (ADR-102, ADR-103).
const eventFields = z.record(z.string(), z.unknown()).nullish().transform((v) => v ?? {});

export const consoleEvent = z.object({
  id: z.number(),
  at: time,
  kind: z.string(),
  app: z.string(),
  revision: z.string().optional(),
  subject: z.string(),
  fields: eventFields,
});
export type ConsoleEvent = z.infer<typeof consoleEvent>;
export const activityPage = z.object({ events: list(consoleEvent), next: z.number().optional() });

export const consoleSummary = z.object({
  sessions: z.object({ waiting: z.number(), connected: z.number() }),
  workers: z.record(z.string(), z.number()).nullish().transform((v) => v ?? {}),
  apps_serving: z.number(),
  // Medians over sessions that ended in the last 15 minutes (ADR-107); absent from older servers.
  latency: z
    .object({
      first_output_p50_ms: z.number().optional(),
      first_output_p95_ms: z.number().optional(),
      reply_p50_ms: z.number().optional(),
      sessions: z.number(),
    })
    .optional()
    .transform((v) => v ?? { sessions: 0 }),
  at: time,
});
export type ConsoleSummary = z.infer<typeof consoleSummary>;

export const consoleSession = z.object({
  id: z.string(),
  app: z.string(),
  revision: z.string().optional(),
  worker: z.string().optional(),
  state: z.string(),
  admitted_at: time,
  started_at: time.optional(),
  ended_at: time.optional(),
  end_reason: z.string().optional(),
  moved: z.boolean(),
  // What the gateway measured (ADR-107); absent until the session's first output.
  timing: z
    .object({
      first_output_ms: z.number().optional(),
      first_response_ms: z.number().optional(),
      replies: z.number().optional(),
      reply_p50_ms: z.number().optional(),
      reply_p95_ms: z.number().optional(),
      reply_max_ms: z.number().optional(),
      max_stall_ms: z.number().optional(),
      reply_ms: list(z.number()),
    })
    .optional(),
  events: list(consoleEvent),
});
export type SessionTiming = NonNullable<z.infer<typeof consoleSession>["timing"]>;
export type ConsoleSession = z.infer<typeof consoleSession>;
export const sessionPage = z.object({ sessions: list(consoleSession), next: z.string().optional() });
export type SessionPage = z.infer<typeof sessionPage>;

// The latest GPU reading from a worker's agent, with a short trend on the worker read (ADR-107).
export const gpuReading = z.object({
  index: z.number(),
  uuid: z.string().optional(),
  name: z.string(),
  util_pct: z.number(),
  mem_used_mib: z.number(),
  mem_total_mib: z.number(),
  temp_c: z.number().optional(),
  power_w: z.number().optional(),
  // The host's NVIDIA driver and the newest CUDA it supports (older agents omit them).
  driver_version: z.string().optional(),
  cuda_version: z.string().optional(),
});
export const workerGpu = z.object({
  sampled_at: time,
  gpus: list(gpuReading),
  history: list(z.object({ t: time, util_pct: z.number(), mem_used_mib: z.number(), mem_total_mib: z.number() })),
});
export type WorkerGPU = z.infer<typeof workerGpu>;

// One GPU of a shared-host worker's set and its health (Plan 38 M7). A quarantined GPU is
// listed until the host's cleanup releases the set.
export const workerDevice = z.object({
  uuid: z.string(),
  health: z.string(),
  reason: z.string().optional(),
  changed_at: time.optional(),
});
export type WorkerDevice = z.infer<typeof workerDevice>;

const launchMilestone = z.object({
  name: z.string(),
  at: time,
  since_intent_seconds: z.number(),
  step_seconds: z.number(),
});
const launch = z.object({
  started_at: time,
  milestones: list(launchMilestone),
  admittable_seconds: z.number().optional(),
});

export const consoleWorker = z.object({
  id: z.string(),
  app: z.string(),
  revision: z.string().optional(),
  phase: z.string(),
  profile: z.string().optional(),
  placement: z.string().optional(),
  slots: z.number(),
  busy: z.number(),
  launched_at: time,
  stopped_at: time.optional(),
  release_reason: z.string().optional(),
  gpu: workerGpu.optional(),
  devices: list(workerDevice).optional(),
  events: list(consoleEvent),
  // The worker's first launch milestones, on detail reads only (ADR-102, P22-A2/A4).
  launch: launch.nullish(),
});
export type ConsoleWorker = z.infer<typeof consoleWorker>;
export const workerList = z.object({ workers: list(consoleWorker) });

// Cold start by step (P22-A2/A4): launch milestones aggregated per app over a fixed window.
export const coldStartStep = z.object({ name: z.string(), count: z.number(), p50_seconds: z.number(), p95_seconds: z.number() });
export type ColdStartStep = z.infer<typeof coldStartStep>;
export const consoleColdStart = z.object({
  from: time,
  to: time,
  window: z.string(),
  app: z.string().optional(),
  launches: z.number(),
  admittable_p50_seconds: z.number().optional(),
  admittable_p95_seconds: z.number().optional(),
  steps: list(coldStartStep),
});
export type ConsoleColdStart = z.infer<typeof consoleColdStart>;

// P22-C1 worker actions: a drain receipt and a replace request.
export const workerDrainReceipt = z.object({ allocation_id: z.string(), release_requested_at: time });
export const workerReplacement = z.object({
  replacement_id: z.string(),
  worker_id: z.string(),
  app: z.string(),
  revision_id: z.string(),
  state: z.string(),
  requested_by: z.string().optional(),
  requested_at: time,
  done_at: time.optional(),
});
export type WorkerReplacement = z.infer<typeof workerReplacement>;

export const series = z.object({
  window: z.string(),
  step_seconds: z.number(),
  buckets: list(time),
  counts: z.record(z.string(), list(z.number())),
  latency: z.record(z.string(), list(z.number().nullable())).nullish().transform((v) => v ?? {}),
});
export type Series = z.infer<typeof series>;
export type SeriesWindow = "1h" | "6h" | "24h" | "7d";

export const logLine = z.object({ t: time, stream: z.string(), text: z.string() });
export type LogLine = z.infer<typeof logLine>;
export const logBatch = z.object({
  replica: z.string(),
  revision: z.string().optional(),
  incarnation: z.string(),
  lines: list(logLine),
  dropped: z.number().optional(),
});
export type LogBatch = z.infer<typeof logBatch>;
export const logNotice = z.object({ output: z.string(), hint: z.string() });

// ── Model APIs (docs/plan/model-apis.md) ─────────────────────────────────────
// Models we choose, tune on our engines and run, called with an organization API key and paid
// per use from prepaid credit. Every amount is integer micro-USD, like the cost pages (ADR-108).

export const MODEL_STATUSES = ["live", "preview", "coming_soon"] as const;
export const MODEL_CATEGORIES = ["speech", "speech_to_speech", "speech_recognition", "world_model"] as const;

const modelPrice = z.object({
  /** What one unit is, such as "1M characters" or "session minute". */
  unit: z.string(),
  micros_per_unit: z.number().int().nonnegative(),
});
const modelVoice = z.object({ id: z.string(), name: z.string() });

export const modelEntry = z.object({
  id: z.string(),
  name: z.string(),
  category: z.enum(MODEL_CATEGORIES),
  status: z.enum(MODEL_STATUSES),
  tagline: z.string(),
  provider: z.string(),
  price: modelPrice.nullable(),
  /** First audio p95 at the stated load; absent until measured. */
  first_audio_p95_ms: z.number().nullish(),
  latency_note: z.string().optional(),
  endpoint: z.string().optional(),
  engine: z.string().optional(),
  sample_rate_hz: z.number().int().positive().optional(),
  max_input_characters: z.number().int().positive().optional(),
  voices: list(modelVoice),
  languages: list(z.string()),
});
export type ModelEntry = z.infer<typeof modelEntry>;
export const modelCatalog = list(modelEntry);

export const billingAccount = z.object({
  balance_micros: z.number().int(),
  /** Credit reserved by requests still in flight; released if they fail. */
  held_micros: z.number().int().nonnegative(),
  month_spent_micros: z.number().int().nonnegative(),
  month_requests: z.number().int().nonnegative(),
  month_characters: z.number().int().nonnegative(),
  /** Null means no monthly limit. */
  monthly_limit_micros: z.number().int().nonnegative().nullable(),
  checkout_enabled: z.boolean(),
  min_topup_micros: z.number().int().positive(),
  max_topup_micros: z.number().int().positive(),
  /** When the first paid top-up landed; sent with the realtime playground enabled. */
  first_paid_at: z.string().nullish(),
});
export type BillingAccount = z.infer<typeof billingAccount>;

export const CHARGE_KINDS = ["charge", "credit", "refused"] as const;
export const billingCharge = z.object({
  id: z.string(),
  at: time,
  kind: z.enum(CHARGE_KINDS),
  model: z.string().optional(),
  key_name: z.string().optional(),
  characters: z.number().int().nonnegative().optional(),
  audio_seconds: z.number().nonnegative().optional(),
  /** Positive for credit added, the charged amount for a charge, zero when not charged. */
  amount_micros: z.number().int().nonnegative(),
  /** charged | not_charged | credit_added | insufficient_credit | spend_limit_reached */
  status: z.string(),
});
export type BillingCharge = z.infer<typeof billingCharge>;
export const billingCharges = z.object({ charges: list(billingCharge), next_cursor: z.string().optional() });

export const checkoutSession = z.object({ url: z.string().min(1) });

export const capabilities = z.object({ model_apis: z.boolean() });

export const organizationsPage = z.object({ organizations, next_cursor: z.string().optional() });
export const membersPage = z.object({ members, next_cursor: z.string().optional() });
