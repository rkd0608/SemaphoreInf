import { useMemo, useState } from "react";
import { Link } from "react-router";
import { useSessions, useTraffic, useUsage } from "../../api/hooks";
import { useAppRuntime, useColdStart } from "../../api/hooks";
import { StartupProgress } from "../../components/startup-progress";
import { ColdStartCard } from "../../components/start-panels";
import { FirstReplyKpi, SessionsChart } from "../../components/live-panels";
import { useToast } from "../../components/toast";
import { Badge, Card, Confirm, Copy, Empty, Kpi, LoadError, Meter, Notice, Segmented, SkeletonRows } from "../../components/ui";
import { byRevision, EndReasons, Ranked, revisionLabel, UsageKpis, UsageTrend } from "../../components/usage-panels";
import { sessionState } from "../../lib/events";
import { formatCount, formatPercent, relativeTime, shortId } from "../../lib/format";
import { can } from "../../lib/permissions";
import { HOUR, hourOf, usageWindow } from "../../lib/time";
import { useNow } from "../../lib/useNow";
import { useAppContext } from "./AppLayout";
import { gpuSetLabel } from "../../lib/gpu";

type TrafficAction = "pause" | "resume" | "suspend";
const COPY: Readonly<Record<TrafficAction, { title: string; body: string; confirm: string; done: string }>> = {
  pause: {
    title: "Pause new sessions?",
    body: "New session requests are refused. Sessions that are already open keep running, and replicas stay warm.",
    confirm: "Pause app",
    done: "New sessions are paused.",
  },
  resume: { title: "Resume traffic?", body: "The app starts admitting new sessions again as replicas become ready.", confirm: "Resume app", done: "The app is admitting sessions." },
  suspend: {
    title: "Suspend this app?",
    body: "Open sessions are drained, then every replica is stopped and its worker released. Resuming later needs a cold start.",
    confirm: "Suspend app",
    done: "Suspension has started.",
  },
};

export function AppOverview() {
  const { org, app } = useAppContext();
  const [asking, setAsking] = useState<TrafficAction | null>(null);
  const [startWindow, setStartWindow] = useState<"24h" | "7d">("24h");
  const traffic = useTraffic(org.id, app.app);
  const toast = useToast();
  const hour = hourOf(useNow());
  const window = useMemo(() => usageWindow("7d", hour * HOUR), [hour]);
  const usage = useUsage(org.id, { ...window, app: app.app });
  const coldStart = useColdStart(org.id, app.app, startWindow);
  const capacity = app.open_sessions + app.available_slots;
  const slotUse = capacity === 0 ? null : app.open_sessions / capacity;
  const rolling = app.desired_revision_id !== "" && app.desired_revision_id !== app.active_revision_id;
  const mayDeploy = can(org.role, "deploy");
  const phase = app.traffic_phase;
  const starting = phase === "warming" || rolling;
  const runtime = useAppRuntime(org.id, app.app, starting);
  const failedRevision = app.desired_revision_id || app.active_revision_id;
  const startFailed = runtime.data?.runtime?.revisions.find((r) => r.revision_id === failedRevision)?.start_failed;
  const actions: TrafficAction[] = phase === "serving" || phase === "warming" ? ["pause", "suspend"] : phase === "paused" ? ["resume", "suspend"] : phase === "suspended" ? ["resume"] : [];

  const run = (action: TrafficAction) =>
    traffic.mutate(action, {
      onSuccess: () => {
        toast.ok(COPY[action].done);
        setAsking(null);
      },
    });

  return (
    <div className="stack">
      {rolling && (
        <Notice tone="info">
          <strong>A new revision is staged.</strong> <span className="mono">{shortId(app.desired_revision_id)}</span> is warming alongside the active revision. <Link to="deployments" style={{ textDecoration: "underline" }}>Review the deployment</Link>
        </Notice>
      )}
      {(phase === "draining" || phase === "cleanup_pending") && (
        <Notice tone="warn">
          <strong>{phase === "draining" ? "Draining sessions." : "Waiting for workers to confirm they stopped."}</strong> The app can be resumed once this finishes.
        </Notice>
      )}
      {startFailed && (
        <Notice tone="bad">
          <strong>{startFailed.message}.</strong> No new workers start for revision <span className="mono">{shortId(failedRevision)}</span> and its workers are released{rolling ? "; the active revision keeps serving" : ""}. Fix the app and deploy again, or deploy the same release again to retry. <Link to="diagnostics" style={{ textDecoration: "underline" }}>See the app's output</Link>
        </Notice>
      )}
      {starting && runtime.data?.runtime && <StartupProgress runtime={runtime.data.runtime} revision={app.desired_revision_id || app.active_revision_id} />}
      <div className="grid kpis">
        <Kpi live label="Live sessions" value={formatCount(app.open_sessions)} foot={`Admission ${app.admission_mode}`} />
        <Kpi
          label="Ready replicas"
          value={formatCount(app.ready_replicas)}
          foot={[(app.spec_summary?.gpu?.count ?? 0) > 0 && `${gpuSetLabel(app.spec_summary?.gpu)} each`, app.starting_replicas > 0 ? `${app.starting_replicas} more starting` : "None starting"].filter(Boolean).join(" · ")}
        />
        <Kpi
          label="Slot use"
          value={formatPercent(slotUse)}
          foot={
            <div style={{ display: "grid", gap: 7 }}>
              <Meter ratio={slotUse} label="Share of session slots in use" />
              <span>{capacity === 0 ? "No ready capacity" : `${app.available_slots} of ${capacity} slots free`}</span>
            </div>
          }
        />
        <FirstReplyKpi org={org.id} app={app.app} />
      </div>

      <SessionsChart org={org.id} app={app.app} />
      {coldStart.data ? (
        <ColdStartCard
          start={coldStart.data}
          action={
            <Segmented
              label="Cold start window"
              value={startWindow}
              options={[
                { id: "24h", label: "24 hours" },
                { id: "7d", label: "7 days" },
              ] as const}
              onChange={setStartWindow}
            />
          }
        />
      ) : coldStart.isError ? (
        <LoadError error={coldStart.error} retry={() => void coldStart.refetch()} />
      ) : (
        <Card flush>
          <SkeletonRows rows={4} />
        </Card>
      )}
      <LatestSessions org={org.id} app={app.app} />

      <div className="grid cols-2">
        <Card title="Details">
          <dl className="facts">
            <dt>Session endpoint</dt>
            <dd>
              <Copy value={`${globalThis.location?.origin ?? ""}${app.session_path}`} />
            </dd>
            <dt>Active revision</dt>
            <dd>{app.active_revision_id ? <Copy value={app.active_revision_id} display={shortId(app.active_revision_id)} /> : "None"}</dd>
            {rolling && (
              <>
                <dt>Staged revision</dt>
                <dd>
                  <Copy value={app.desired_revision_id} display={shortId(app.desired_revision_id)} />
                </dd>
              </>
            )}
            <dt>Image</dt>
            <dd>{app.resolved_image?.reference ? <Copy value={app.resolved_image.reference} display={`${app.resolved_image.reference.split("@")[0]}@${(app.resolved_image.digest ?? "").slice(0, 19)}…`} /> : <span className="faint">Not resolved</span>}</dd>
            <dt>Spec</dt>
            <dd>
              <span className="mono">v{app.version}</span> <span className="faint mono">sha256:{app.spec_sha256.slice(0, 12)}</span>
            </dd>
            <dt>Secrets bound</dt>
            <dd>
              {app.secret_versions.length === 0 ? (
                <span className="faint">None</span>
              ) : (
                <span style={{ display: "inline-flex", gap: 6, flexWrap: "wrap" }}>
                  {app.secret_versions.map((v) => (
                    <span key={v} className="chip">
                      {v}
                    </span>
                  ))}
                </span>
              )}
            </dd>
          </dl>
        </Card>
        <Card title="Traffic control">
          <p className="muted" style={{ marginBottom: 14 }}>
            {phase === "serving" && "This app is admitting new sessions."}
            {phase === "paused" && "New sessions are refused. Open sessions continue."}
            {phase === "suspended" && "The app is stopped. Its replicas and workers are released."}
            {phase === "warming" && "Replicas are starting. Sessions are admitted as they become ready."}
            {(phase === "draining" || phase === "cleanup_pending") && "A suspension is in progress."}
          </p>
          {!mayDeploy ? (
            <p className="faint">Your role ({org.role}) can view this app but not change its traffic.</p>
          ) : actions.length === 0 ? (
            <p className="faint">No action is available until the current change finishes.</p>
          ) : (
            <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
              {actions.map((a) => (
                <button key={a} className={`btn ${a === "suspend" ? "btn-danger" : a === "resume" ? "btn-primary" : ""}`} type="button" onClick={() => { traffic.reset(); setAsking(a); }}>
                  {COPY[a].confirm}
                </button>
              ))}
            </div>
          )}
        </Card>
      </div>

      <h2 className="section-title">
        Usage <span className="source">settled sessions, last 7 days, UTC</span>
      </h2>
      {usage.isPending ? (
        <Card flush>
          <SkeletonRows />
        </Card>
      ) : usage.isError ? (
        <LoadError error={usage.error} retry={() => void usage.refetch()} />
      ) : (
        <>
          <UsageKpis report={usage.data} />
          <div className="grid cols-2">
            <UsageTrend report={usage.data} window={window} />
            <div className="stack">
              <EndReasons report={usage.data} />
              <Ranked title="Usage by revision" note="Session-minutes" groups={byRevision(usage.data)} label={revisionLabel} />
            </div>
          </div>
        </>
      )}

      {asking && (
        <Confirm
          open
          onClose={() => setAsking(null)}
          onConfirm={() => run(asking)}
          title={COPY[asking].title}
          description={COPY[asking].body}
          confirmLabel={COPY[asking].confirm}
          danger={asking === "suspend"}
          typed={asking === "suspend" ? app.app : undefined}
          pending={traffic.isPending}
          error={traffic.error ?? undefined}
        />
      )}
    </div>
  );
}

function LatestSessions({ org, app }: { org: string; app: string }) {
  const live = useSessions(org, app, "live");
  const rows = live.data?.pages[0]?.sessions.slice(0, 5) ?? [];
  return (
    <Card title="Latest live sessions" action={<Link className="card-note" to="sessions">All sessions →</Link>} flush>
      {live.isPending ? (
        <SkeletonRows rows={3} />
      ) : live.isError && live.data === undefined ? (
        <div className="card-body">
          <LoadError error={live.error} retry={() => void live.refetch()} />
        </div>
      ) : rows.length === 0 ? (
        <Empty title="No live sessions">Sessions show up here the moment they are admitted.</Empty>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>Session</th>
                <th>State</th>
                <th className="right">Started</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => {
                const st = sessionState(row);
                return (
                  <tr key={row.id}>
                    <td>
                      <Link className="row-link mono" to={`sessions/${row.id}`}>
                        {shortId(row.id)}
                      </Link>
                    </td>
                    <td>
                      <Badge state={row.state} label={st.label} tone={st.tone} />
                    </td>
                    <td className="right muted">{relativeTime(row.admitted_at)}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}
