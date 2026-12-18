// Response shapes for the realtime model catalog and playground (Plan 39 R5, backend R5b): GET
// /v1/models entries with an endpoint of /v1/realtime (pkg/modelapi/realtime_entry.go), the model
// detail route, the playground and test client secrets, the billing read and dedicated copies.
// Optional fields are ones the backend sends only when they apply.
import { z } from "zod";

const list = <T extends z.ZodType>(item: T) => z.array(item).nullish().transform((v) => v ?? []);

/** ADR-152 §5 (amended 2026-12-17): four classes, plus needs_review as the intake state. */
export const LICENCE_CLASSES = ["commercial", "commercial_conditions", "needs_agreement", "non_commercial", "needs_review"] as const;
export type LicenceClass = (typeof LICENCE_CLASSES)[number];

const sample = z.object({
  url: z.string(),
  label: z.string(),
  duration_s: z.number().nonnegative().optional(),
  median_first_audio_ms: z.number().nonnegative().optional(),
  transcript_url: z.string().optional(),
});
export type Sample = z.infer<typeof sample>;

// illustrative is never sent by the catalog (its prices are reviewed records); the console's own
// demo fixtures use it for placeholder figures.
const price = z.object({ unit: z.string(), micros_per_unit: z.number().int().nonnegative(), illustrative: z.boolean().optional() });

/** An approved licence family's template as applied to a commercial_conditions model (ADR-152 §5). */
const licenceConditions = z.looseObject({
  family: z.string(),
  attribution: z.string(),
  restrictions: list(z.string()),
  caps: list(z.string()),
});
export type LicenceConditions = z.infer<typeof licenceConditions>;

/** The per-model playground control schema (semafore-realtime controls.py, schema_version 1). */
const controlOption = z.object({ value: z.unknown(), label: z.string() });
export const control = z.looseObject({
  id: z.string(),
  label: z.string(),
  path: z.string(),
  type: z.enum(["select", "text", "number", "integer", "toggle"]),
  options: list(controlOption),
  default: z.unknown().optional(),
  min: z.number().optional(),
  max: z.number().optional(),
  step: z.number().optional(),
  multiline: z.boolean().optional(),
  editable: z.enum(["never", "before_first_audio", "any_time"]).optional(),
  visible_when: z.record(z.string(), z.unknown()).optional(),
  advanced: z.boolean().optional(),
  on_value: z.unknown().optional(),
  off_value: z.unknown().optional(),
});
export type Control = z.infer<typeof control>;
export const controlSchema = z.looseObject({
  schema_version: z.number().optional(),
  mode: z.string().nullish(),
  controls: list(control),
  actions: list(z.string()),
  tools: z.boolean().optional(),
  limits: z.record(z.string(), z.number().nullable()).optional(),
  notes: list(z.string()),
});
export type ControlSchema = z.infer<typeof controlSchema>;

export const realtimeEntry = z.looseObject({
  id: z.string(),
  name: z.string(),
  category: z.string(),
  status: z.string(),
  tagline: z.string(),
  provider: z.string(),
  price: price.nullable(),
  endpoint: z.string(),
  engine: z.string().optional(),
  voices: list(z.object({ id: z.string(), name: z.string() })),
  languages: list(z.string()),
  serving_tier: z.string().optional(),
  license_class: z.string().optional(),
  revision: z.string().optional(),
  capabilities: z.record(z.string(), z.unknown()).nullish(),
  start_on_request: z.boolean().optional().default(false),
  withdraws_at: z.string().optional(),
  status_line: z.string().optional().default(""),
  licence_badge: z.string().optional(),
  playground_allowed: z.boolean().optional().default(false),
  test_mode: z.boolean().optional().default(false),
  replica_state: z.string().optional(),
  control_schema: controlSchema.nullish(),
  samples: list(sample),
  licence_conditions: licenceConditions.nullish(),
  // Not sent by the backend: availability falls back to replica_state (warm or cold) and the
  // ~20 minute cold start. Kept for the demo fixtures.
  availability: z.object({ state: z.string(), eta_seconds: z.number().nullish(), warm_until: z.string().nullish() }).optional(),
  // Dedicated-copy economics from the revision's GPU set and the reviewed GPU price; absent when
  // the licence forbids a copy or no price is reviewed.
  dedicated: z
    .looseObject({
      gpu_set: z.string(),
      gpu_type: z.string().optional(),
      gpus_per_replica: z.number().int().positive().optional(),
      replica_price_micros_per_hour: z.number().int().nonnegative(),
      sessions_per_replica_at_slo: z.number().positive(),
      slo_ms: z.number().optional(),
    })
    .nullish(),
});
export type RealtimeEntry = z.infer<typeof realtimeEntry>;

/** GET /v1/models lists legacy speech entries too; only /v1/realtime ones belong here. */
export const catalogListing = z.array(z.unknown()).transform((items) =>
  items.flatMap((item) => {
    const parsed = realtimeEntry.safeParse(item);
    return parsed.success && parsed.data.endpoint === "/v1/realtime" ? [parsed.data] : [];
  }),
);

const revision = z.looseObject({
  id: z.string(),
  state: z.string(),
  serving_tier: z.string().optional(),
  engine: z.string().optional(),
  engine_version: z.string().optional(),
  published_at: z.string().optional(),
  retires_at: z.string().optional(),
  replacement: z.string().optional(),
});
const evidence = z.looseObject({ data: z.unknown(), report: z.string().optional(), sha256: z.string().optional() });

export const realtimeDetail = realtimeEntry.extend({
  revisions: list(revision),
  conformance: evidence.nullish(),
  benchmark: evidence.nullish(),
  alias_history: list(z.looseObject({ from: z.string().optional(), to: z.string(), moved_at: z.string(), reason: z.string() })),
  licence: z
    .looseObject({
      id: z.string(),
      url: z.string().optional(),
      class: z.string(),
      playground_allowed: z.boolean(),
      // Set for commercial_conditions (ADR-152 §5 "Applying conditions").
      conditions: licenceConditions.nullish(),
    })
    .nullish(),
});
export type RealtimeDetail = z.infer<typeof realtimeDetail>;

/** POST /v1/orgs/{org}/realtime/playground_secrets (pkg/appapi/realtime_playground.go). */
export const playgroundSecret = z.object({
  value: z.string().regex(/^sg_[a-f0-9]{64}$/),
  expires_at: z.number(),
  session: z.record(z.string(), z.unknown()).optional(),
  x_semafore: z.object({
    resolved_model: z.string(),
    max_session_seconds: z.number().int().positive(),
    idle_timeout_seconds: z.number().int().positive(),
    locked: list(z.string()),
    // TURN relay credentials for WebRTC (ADR-151 §4.2), when the deployment issues them.
    ice_servers: list(z.looseObject({ urls: z.union([z.string(), z.array(z.string())]), username: z.string().optional(), credential: z.string().optional() })),
  }),
});
export type PlaygroundSecret = z.infer<typeof playgroundSecret>;

/** The billing read with R4's realtime fields (appdir.CreditAccount). */
export const realtimeBilling = z.looseObject({
  balance_micros: z.number().int(),
  held_micros: z.number().int().optional().default(0),
  regime: z.enum(["strict", "paying"]).optional(),
  floor_micros: z.number().int().optional(),
  checkout_enabled: z.boolean().optional().default(false),
  // With the playground enabled (appdir.RealtimeBillingStatus): a strict user's playground time
  // left today, the free playground's kill switch, and the funnel's server-side signals.
  playground_seconds_left_today: z.number().int().nonnegative().optional(),
  free_playground: z.object({ open: z.boolean(), reopens_at: z.string().optional() }).optional(),
  first_paid_at: z.string().nullish(),
  first_api_session_at: z.string().nullish(),
  signup_credit: z.object({ granted: z.boolean(), org_id: z.string().optional(), granted_at: z.string().optional(), micros: z.number().int() }).optional(),
  model_minutes_this_month: list(z.object({ model: z.string(), seconds: z.number().int(), minutes: z.number(), charged_micros: z.number().int() })),
});
export type RealtimeBilling = z.infer<typeof realtimeBilling>;

/** A dedicated copy: POST /v1/orgs/{org}/apps:from-catalog (appdir.CatalogCopy). */
export const dedicatedApp = z.looseObject({
  app: z.string(),
  state: z.string(),
  model: z.string().optional(),
  revision: z.string().optional(),
  licence_class: z.string().optional(),
  licence_conditions: licenceConditions.nullish(),
  replicas: z.number().int().optional(),
  created: z.boolean().optional(),
});
export type DedicatedApp = z.infer<typeof dedicatedApp>;
