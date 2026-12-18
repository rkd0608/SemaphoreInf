import { useState } from "react";
import { Link, useParams } from "react-router";
import { ApiError } from "../../api/client";
import { useDrainWorker, useReplaceWorker, useSessions, useWorker, useWorkerReplacement } from "../../api/hooks";
import { isReplaceGap, REPLACE_GAP_EXPLANATION } from "../../lib/workerReplace";
import { Sparkline } from "../../components/charts";
import { EventTimeline } from "../../components/live-panels";
import { useToast } from "../../components/toast";
import { Badge, Card, Confirm, Copy, Empty, Kpi, LoadError, Meter, Notice, SkeletonRows } from "../../components/ui";
import { phaseLabel, phaseTone, sessionState, workerId, workerRegion } from "../../lib/events";
import { formatLatency, formatMinutes, formatPercent, formatUtc, relativeTime, shortId } from "../../lib/format";
import { faultedGPUs, formatMiB, gpuSetRows, gpuSummary } from "../../lib/gpu";
import { startStepLabel } from "../../components/start-panels";
import { can } from "../../lib/permissions";
import { useNow } from "../../lib/useNow";
import { sessionDuration } from "./AppSessions";
import { workerUptime } from "./AppWorkers";
import { useAppContext } from "./AppLayout";

export function WorkerDetail() {
  const { org, app } = useAppContext();
  const { worker: id = "" } = useParams();
  const worker = useWorker(org.id, app.app, id);
  const live = useSessions(org.id, app.app, "live");
  const now = useNow();
  const replacement = useWorkerReplacement(org.id, app.app, id);
  const drain = useDrainWorker(org.id, app.app, id);
  const replace = useReplaceWorker(org.id, app.app, id);
  const toast = useToast();
  const [asking, setAsking] = useState<"drain" | "replace" | "replace-gap" | null>(null);

  if (worker.isPending) {
    return (
      <Card flush>
        <SkeletonRows rows={6} />
      </Card>
    );
  }
  if (worker.isError && worker.data === undefined) {
    if (worker.error instanceof ApiError && worker.error.kind === "not_found") {
      return (
        <Card>
          <Empty title="Worker not found" action={<Link className="btn" to="../workers">Back to workers</Link>}>
            Stopped workers are listed for an hour.
          </Empty>
        </Card>
      );
    }
    return <LoadError error={worker.error} retry={() => void worker.refetch()} />;
  }
  const w = worker.data;
  const ratio = w.slots === 0 ? null : w.busy / w.slots;
  const sessions = (live.data?.pages ?? []).flatMap((p) => p.sessions).filter((s) => s.worker === w.id);
  const gpu = gpuSummary(w.gpu, now);
  const set = gpuSetRows(w.gpu, w.devices);
  const faulted = faultedGPUs(w.devices);
  const single = w.gpu?.gpus.length === 1 ? w.gpu.gpus[0] : undefined;
  const heat = single && [single.temp_c === undefined ? null : `${Math.round(single.temp_c)} °C`, single.power_w === undefined ? null : `${Math.round(single.power_w)} W`].filter(Boolean).join(" · ");
  const mayDeploy = can(org.role, "deploy");
  const replacing = replacement.data?.state === "pending";
  const mutate = asking === "drain" ? drain : replace;
  return (
    <div className="stack">
      <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 10 }}>
        <Link className="card-note" to="../workers">
          ← Workers
        </Link>
        <h2 className="card-title mono" style={{ fontSize: 15 }}>
          {workerId(w.id)}
        </h2>
        <Badge state={w.phase} tone={phaseTone(w.phase)} label={phaseLabel(w.phase)} />
        {replacing && <Badge state="pending" tone="warn" label="Replacement pending" />}
        {mayDeploy && w.phase !== "stopped" && w.phase !== "failed" && (
          <div style={{ marginLeft: "auto", display: "flex", gap: 8 }}>
            {w.phase !== "draining" && (
              <button className="btn btn-sm" type="button" onClick={() => { drain.reset(); setAsking("drain"); }}>
                Drain
              </button>
            )}
            <button className="btn btn-sm btn-primary" type="button" disabled={replacing} onClick={() => { replace.reset(); setAsking("replace"); }}>
              Replace
            </button>
          </div>
        )}
      </div>
      {faulted > 0 && (
        <Notice tone="warn">
          <strong>{faulted === 1 ? "A GPU in this worker's set failed." : `${faulted} GPUs in this worker's set failed.`}</strong> A failed GPU stays out of service.
        </Notice>
      )}
      {replacing && (
        <Notice tone="info">
          <strong>A replacement is starting.</strong> This worker drains only after a new worker of the revision is admittable.
        </Notice>
      )}
      <div className="grid kpis">
        <Kpi
          label="Sessions"
          value={String(w.busy)}
          unit={w.slots > 0 ? `of ${w.slots} slots` : undefined}
          foot={
            <div style={{ display: "grid", gap: 7 }}>
              <Meter ratio={ratio} label="Share of this worker's slots in use" />
              <span>{ratio === 1 ? "New sessions go to other workers" : "Accepting new sessions"}</span>
            </div>
          }
        />
        <Kpi label="Up for" value={workerUptime(w, now)} foot={`Since ${formatUtc(w.launched_at)}`} />
        <Kpi label="Region" value={workerRegion(w.placement)} foot={w.revision ? `Revision ${shortId(w.revision)}` : undefined} />
        {gpu && w.gpu && (
          <>
            <Kpi
              label="GPU use"
              value={formatPercent(gpu.util)}
              foot={gpu.stale ? `Last reading ${relativeTime(w.gpu.sampled_at, now)}` : heat ? `${gpu.devices} · ${heat}` : gpu.devices}
              spark={<Sparkline values={w.gpu.history.map((p) => p.util_pct)} />}
            />
            <Kpi
              label="GPU memory"
              value={formatMiB(gpu.memUsed)}
              unit={`of ${formatMiB(gpu.memTotal)}`}
              foot={<Meter ratio={gpu.memTotal === 0 ? null : gpu.memUsed / gpu.memTotal} label="Share of GPU memory in use" />}
            />
            {gpu.cuda && (
              <Kpi label="CUDA (driver maximum)" value={gpu.cuda} foot={gpu.driver ? `NVIDIA driver ${gpu.driver}` : undefined} />
            )}
          </>
        )}
      </div>
      {(set.length > 1 || faulted > 0) && (
        <Card title="GPUs" note={w.gpu && gpu?.stale ? `last reading ${relativeTime(w.gpu.sampled_at, now)}` : "every 10 seconds"} flush>
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>Device</th>
                  <th>Health</th>
                  <th className="right">Use</th>
                  <th className="right">Memory</th>
                  <th className="right">Temperature</th>
                  <th className="right">Power</th>
                </tr>
              </thead>
              <tbody>
                {set.map(({ uuid, health, fault, changedAt, reading: g }) => (
                  <tr key={uuid}>
                    <td>
                      {g ? (
                        <>
                          <span className="num">{g.index}</span> <span className="muted">{g.name}</span>
                        </>
                      ) : (
                        <span className="mono faint" title={uuid}>{uuid.slice(0, 12)}</span>
                      )}
                    </td>
                    <td>
                      {health === "healthy" ? (
                        <Badge state="healthy" tone="good" label="Healthy" />
                      ) : health === "unknown" ? (
                        <span className="faint" title="This worker does not report GPU health">—</span>
                      ) : (
                        <span title={changedAt ? `Since ${formatUtc(changedAt)}` : undefined}>
                          <Badge state="quarantined" tone="bad" label="Out of service" /> <span className="cell-sub">{fault}</span>
                        </span>
                      )}
                    </td>
                    <td className="right num">{g ? formatPercent(g.util_pct / 100) : "—"}</td>
                    <td className="right num">
                      {g ? (
                        <>
                          {formatMiB(g.mem_used_mib)} <span className="faint">of {formatMiB(g.mem_total_mib)}</span>
                        </>
                      ) : (
                        "—"
                      )}
                    </td>
                    <td className="right num">{g?.temp_c === undefined ? "—" : `${Math.round(g.temp_c)} °C`}</td>
                    <td className="right num">{g?.power_w === undefined ? "—" : `${Math.round(g.power_w)} W`}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
      {w.launch && w.launch.milestones.length > 0 && (
        <Card
          title="Cold start"
          note={w.launch.admittable_seconds === undefined ? "still in progress" : `${formatMinutes(w.launch.admittable_seconds / 60)} from intent to admittable`}
          flush
        >
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>Step</th>
                  <th className="right">Step time</th>
                  <th className="right">Since intent</th>
                </tr>
              </thead>
              <tbody>
                {w.launch.milestones.map((m) => (
                  <tr key={m.name}>
                    <td>{startStepLabel(m.name)}</td>
                    <td className="right num">{formatLatency(m.step_seconds * 1000)}</td>
                    <td className="right num">{formatLatency(m.since_intent_seconds * 1000)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
      <div className="grid cols-2">
        <Card title="Sessions on this worker" action={<Link className="card-note" to="../sessions">All sessions →</Link>} flush>
          {sessions.length === 0 ? (
            <Empty title="No live sessions">{w.phase === "ready" || w.phase === "idle" ? "It is ready for the next one." : undefined}</Empty>
          ) : (
            <div className="table-wrap scroll-region">
              <table className="data">
                <thead>
                  <tr>
                    <th>Session</th>
                    <th>State</th>
                    <th className="right">Running for</th>
                  </tr>
                </thead>
                <tbody>
                  {sessions.map((s) => {
                    const st = sessionState(s);
                    return (
                      <tr key={s.id}>
                        <td>
                          <Link className="row-link mono" to={`../sessions/${s.id}`}>
                            {shortId(s.id)}
                          </Link>
                        </td>
                        <td>
                          <Badge state={s.state} label={st.label} tone={st.tone} />
                        </td>
                        <td className="right num">{sessionDuration(s, now)}</td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </Card>
        <Card title="How it started" note="times in UTC" flush>
          <EventTimeline events={w.events} />
        </Card>
      </div>
      <Card title="Details">
        <dl className="facts">
          <dt>Worker ID</dt>
          <dd>
            <Copy value={w.id} display={workerId(w.id)} />
          </dd>
          <dt>Started</dt>
          <dd>{formatUtc(w.launched_at)}</dd>
          {w.stopped_at && (
            <>
              <dt>Stopped</dt>
              <dd>
                {formatUtc(w.stopped_at)}
                {w.release_reason && <span className="cell-sub">{w.release_reason.replace(/_/g, " ")}</span>}
              </dd>
            </>
          )}
        </dl>
      </Card>
      {asking && (
        <Confirm
          open
          onClose={() => setAsking(null)}
          onConfirm={() => {
            const done = {
              onSuccess: () => {
                toast.ok(asking === "drain" ? "Draining; no new sessions are admitted." : "Replacement requested.");
                setAsking(null);
              },
              onError: (error: Error) => {
                // The API asks to confirm a gap in service: explain it and ask again.
                if (asking === "replace" && isReplaceGap(error)) {
                  replace.reset();
                  setAsking("replace-gap");
                  return;
                }
                toast.fail(error);
              },
            };
            if (asking === "drain") drain.mutate(undefined, done);
            else replace.mutate(asking === "replace-gap", done);
          }}
          title={asking === "drain" ? "Drain this worker?" : asking === "replace-gap" ? "Replace with a gap in service?" : "Replace this worker?"}
          description={
            asking === "drain"
              ? "No new sessions are admitted. The worker stops when its last session ends."
              : asking === "replace-gap"
                ? REPLACE_GAP_EXPLANATION
                : "A new worker starts first. The old one drains only once the new worker is admittable."
          }
          confirmLabel={asking === "drain" ? "Drain worker" : asking === "replace-gap" ? "Replace anyway" : "Replace worker"}
          pending={mutate.isPending}
          error={mutate.error ?? undefined}
        />
      )}
    </div>
  );
}
