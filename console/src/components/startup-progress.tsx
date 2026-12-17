import type { AppRuntime } from "../api/schemas";
import { Card, Meter } from "./ui";

type Runtime = NonNullable<AppRuntime["runtime"]>;

const GB = 1e9;
const gb = (bytes: number): string => (bytes / GB).toFixed(bytes < 100 * GB ? 1 : 0);

const PREPARATION: Readonly<Record<string, string>> = {
  pending: "Preparing weights: queued",
  expired: "Preparing weights: queued",
  preparing: "Preparing weights",
  retrying: "Preparing weights: retrying",
  failed: "Weights could not be prepared",
};

/** One step of a warming app: a label, an optional detail and an optional download meter. */
export type StartupStep = { key: string; label: string; detail?: string; ratio?: number; failed?: boolean };

/** startupSteps explains what a warming revision is waiting on, machine by machine. */
export function startupSteps(runtime: Runtime, revision: string): StartupStep[] {
  const steps: StartupStep[] = [];
  for (const r of runtime.revisions) {
    if (r.revision_id !== revision) continue;
    if (r.start_failed) {
      // The crash-loop guard stopped this revision: nothing else is starting (ADR-144).
      return [{ key: `failed-${r.revision_id}`, label: "Start-up failed", detail: `${r.start_failed.message}. No new workers start for this revision; fix the app and deploy again.`, failed: true }];
    }
    const label = PREPARATION[r.preparation];
    if (label) steps.push({ key: `prep-${r.revision_id}`, label, detail: r.preparation_failure || undefined });
  }
  const replicas = runtime.replicas.filter((r) => r.revision_id === revision);
  for (const a of runtime.allocations) {
    if (a.revision_id !== revision) continue;
    const key = `alloc-${a.allocation_id}`;
    if (a.phase === "booting") {
      steps.push({ key, label: "Machine booting" });
    } else if (a.phase !== "running") {
      steps.push({ key, label: `Machine ${a.phase.replaceAll("_", " ")}` });
    } else if (a.weights && a.weights.downloaded_bytes < a.weights.total_bytes) {
      const w = a.weights;
      steps.push({ key, label: "Downloading weights", detail: `${gb(w.downloaded_bytes)} of ${gb(w.total_bytes)} GB`, ratio: w.downloaded_bytes / w.total_bytes });
    } else if (replicas.length === 0) {
      steps.push({ key, label: a.weights ? "Weights downloaded, starting the app" : "Machine starting", detail: a.weights ? undefined : "Joining the platform and fetching weights" });
    }
  }
  for (const r of replicas) {
    steps.push({ key: `rep-${r.replica_id}`, label: `Replica ${r.phase}`, detail: r.startup_phase ? r.startup_phase.replaceAll("_", " ") : undefined });
  }
  return steps;
}

export function StartupProgress({ runtime, revision }: { runtime: Runtime; revision: string }) {
  const steps = startupSteps(runtime, revision);
  if (steps.length === 0) return null;
  return (
    <Card title="Starting up">
      <ul className="stack" style={{ listStyle: "none", margin: 0, padding: 0, gap: 10 }}>
        {steps.map((s) => (
          <li key={s.key}>
            <strong style={s.failed ? { color: "var(--bad)" } : undefined}>{s.label}</strong>
            {s.detail && <span className="muted"> · {s.detail}</span>}
            {s.ratio !== undefined && <Meter plain ratio={s.ratio} label={s.label} />}
          </li>
        ))}
      </ul>
    </Card>
  );
}
