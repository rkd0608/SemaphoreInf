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
export type Identity = z.infer<typeof identity>;

export const appStatus = z.object({
  app: z.string(),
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
});
export type AppStatus = z.infer<typeof appStatus>;

export const appPage = z.object({ apps: list(appStatus), next_after: z.string().optional() });

const resolvedImage = z.looseObject({ digest: z.string().optional(), reference: z.string().optional() });

export const appDetail = appStatus.extend({
  secret_versions: list(z.string()),
  resolved_image: resolvedImage.nullish(),
});
export type AppDetail = z.infer<typeof appDetail>;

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
});
export type Deployment = z.infer<typeof deployment>;
export const deployments = list(deployment);

export const replicaLog = z.object({ replica_id: z.string(), state: z.string(), tail: z.string(), updated_at: time });
export type ReplicaLog = z.infer<typeof replicaLog>;
export const replicaLogs = list(replicaLog);

export const appOutput = z.object({ app: z.string(), retention_hours: z.number() });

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
