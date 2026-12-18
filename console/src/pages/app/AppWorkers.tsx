import { Link } from "react-router";
import { useWorkers } from "../../api/hooks";
import type { ConsoleWorker } from "../../api/schemas";
import { Pager, usePaged } from "../../components/pager";
import { Badge, Card, Empty, Freshness, LoadError, Meter, Notice, SkeletonRows } from "../../components/ui";
import { phaseLabel, phaseTone, workerId, workerRegion } from "../../lib/events";
import { formatMinutes, formatPercent, shortId } from "../../lib/format";
import { faultedGPUs, gpuSummary } from "../../lib/gpu";
import { useNow } from "../../lib/useNow";
import { useAppContext } from "./AppLayout";

/** How long a worker has been up, or was up. */
export function workerUptime(w: ConsoleWorker, now: number): string {
  const to = w.stopped_at ? Date.parse(w.stopped_at) : now;
  return formatMinutes(Math.max(0, to - Date.parse(w.launched_at)) / 60_000);
}

const ORDER = ["ready", "idle", "starting", "launching", "suspect", "draining", "stopping", "lost", "failed", "stopped"];

export function AppWorkers() {
  const { org, app } = useAppContext();
  const workers = useWorkers(org.id, app.app);
  const now = useNow();
  const list = [...(workers.data?.workers ?? [])].sort((a, b) => ORDER.indexOf(a.phase) - ORDER.indexOf(b.phase));
  const paged = usePaged(list);
  const counts = list.reduce<Record<string, number>>((acc, w) => ({ ...acc, [w.phase]: (acc[w.phase] ?? 0) + 1 }), {});
  const shown = ORDER.filter((p) => (counts[p] ?? 0) > 0);

  return (
    <div className="stack">
      <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: "8px 10px", fontSize: 13, color: "var(--text-2)" }}>
        {shown.map((p) => (
          <Badge key={p} state={p} tone={phaseTone(p)} label={`${counts[p]} ${phaseLabel(p).toLowerCase()}`} />
        ))}
        <span style={{ flex: "1 1 auto" }} />
        <Freshness updatedAt={workers.dataUpdatedAt} failing={workers.isError} />
      </div>
      <Card flush>
        {workers.isPending ? (
          <SkeletonRows rows={5} />
        ) : workers.isError && workers.data === undefined ? (
          <div className="card-body">
            <LoadError error={workers.error} retry={() => void workers.refetch()} />
          </div>
        ) : list.length === 0 ? (
          <Empty title="No workers right now">A worker starts when a session needs one, or to keep the app's warm floor.</Empty>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>Worker</th>
                  <th>State</th>
                  <th>Region</th>
                  <th style={{ width: 190 }}>Sessions</th>
                  <th className="right">GPU use</th>
                  <th className="right">Up for</th>
                </tr>
              </thead>
              <tbody>
                {paged.rows.map((w) => {
                  const ratio = w.slots === 0 ? null : w.busy / w.slots;
                  const gpu = gpuSummary(w.gpu, now);
                  const faulted = faultedGPUs(w.devices);
                  return (
                    <tr key={w.id}>
                      <td>
                        <Link className="row-link mono" to={w.id}>
                          {workerId(w.id)}
                        </Link>
                        {w.revision && w.revision !== app.active_revision_id && <span className="cell-sub">revision {shortId(w.revision)}</span>}
                      </td>
                      <td>
                        <Badge state={w.phase} tone={phaseTone(w.phase)} label={phaseLabel(w.phase)} />
                        {faulted > 0 && <span className="cell-sub">{faulted === 1 ? "GPU failed" : `${faulted} GPUs failed`}</span>}
                      </td>
                      <td>{workerRegion(w.placement)}</td>
                      <td>
                        <div style={{ display: "grid", gap: 6 }}>
                          <Meter ratio={ratio} label={`${w.id} sessions`} />
                          <span className="cell-sub num">{w.slots === 0 ? "No slots yet" : `${w.busy} of ${w.slots}`}</span>
                        </div>
                      </td>
                      <td className="right num">
                        {gpu === null ? <span className="faint">—</span> : <span className={gpu.stale ? "faint" : undefined} title={gpu.stale ? "No reading in the last minute" : gpu.devices}>{formatPercent(gpu.util)}</span>}
                      </td>
                      <td className="right num">{workerUptime(w, now)}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
        {list.length > 0 && <Pager paged={paged} noun="workers" />}
      </Card>
      <Notice>
        <strong>Semafore chooses where workers run.</strong> Each new worker goes where your app's hardware is available at the lowest price; stopped workers stay listed for an hour.
      </Notice>
    </div>
  );
}
