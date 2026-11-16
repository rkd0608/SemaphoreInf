import { useMemo, useState } from "react";
import { Link } from "react-router";
import { useApps } from "../api/hooks";
import type { AppStatus } from "../api/schemas";
import { useOrg } from "../components/Shell";
import { Badge, Card, Empty, Freshness, LoadError, Meter, PageHead, SkeletonRows } from "../components/ui";
import { formatCount, shortId } from "../lib/format";
import { attentionReason } from "../lib/metrics";

function Replicas({ app }: { app: AppStatus }) {
  return (
    <>
      <span className="num">{app.ready_replicas}</span> ready
      {app.starting_replicas > 0 && <span className="cell-sub">{app.starting_replicas} starting</span>}
    </>
  );
}

export function Apps() {
  const { org } = useOrg();
  const apps = useApps(org.id);
  const [filter, setFilter] = useState("");
  const shown = useMemo(() => (apps.data ?? []).filter((a) => a.app.includes(filter.trim().toLowerCase())), [apps.data, filter]);

  return (
    <>
      <PageHead
        eyebrow={org.name}
        title="Apps"
        sub="Each app is one container and one spec. Sessions are admitted to a ready replica and pinned to it."
        actions={
          <>
            <Freshness updatedAt={apps.dataUpdatedAt} failing={apps.isError} />
            <input className="input" type="search" placeholder="Filter apps" aria-label="Filter apps" value={filter} onChange={(e) => setFilter(e.target.value)} style={{ width: 200 }} />
          </>
        }
      />
      <Card flush>
        {apps.isPending ? (
          <SkeletonRows rows={5} />
        ) : apps.isError && apps.data === undefined ? (
          <div className="card-body">
            <LoadError error={apps.error} retry={() => void apps.refetch()} />
          </div>
        ) : (apps.data ?? []).length === 0 ? (
          <Empty title="No apps yet">
            Deploy your first app from the CLI with <span className="mono">sema-app deploy</span>. It will appear here as soon as the API accepts it.
          </Empty>
        ) : shown.length === 0 ? (
          <Empty title="No app matches that filter" />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>App</th>
                  <th>Traffic</th>
                  <th>Revision</th>
                  <th>Replicas</th>
                  <th className="right">Live sessions</th>
                  <th style={{ width: 190 }}>Slot use</th>
                </tr>
              </thead>
              <tbody>
                {shown.map((app) => {
                  const capacity = app.open_sessions + app.available_slots;
                  const reason = attentionReason(app);
                  const rolling = app.desired_revision_id !== "" && app.desired_revision_id !== app.active_revision_id;
                  return (
                    <tr key={app.app}>
                      <td>
                        <Link className="row-link" to={app.app}>
                          {app.app}
                        </Link>
                        {reason && <span className="cell-sub">{reason}</span>}
                      </td>
                      <td>
                        <Badge state={app.traffic_phase} />
                      </td>
                      <td>
                        <span className="chip">{shortId(app.active_revision_id)}</span>
                        {rolling && (
                          <span className="cell-sub">
                            → <span className="mono">{shortId(app.desired_revision_id)}</span>
                          </span>
                        )}
                      </td>
                      <td>
                        <Replicas app={app} />
                      </td>
                      <td className="right num">{formatCount(app.open_sessions)}</td>
                      <td>
                        <div style={{ display: "grid", gap: 6 }}>
                          <Meter ratio={capacity === 0 ? null : app.open_sessions / capacity} label={`${app.app} slot use`} />
                          <span className="cell-sub num">{capacity === 0 ? "No ready capacity" : `${app.open_sessions} of ${capacity} slots`}</span>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </>
  );
}
