import { useMemo } from "react";
import { Link } from "react-router";
import { useApps, useSummary } from "../api/hooks";
import { Sparkline } from "../components/charts";
import { FirstRun } from "../components/FirstRun";
import { FirstReplyKpi, LiveActivity, SessionsChart } from "../components/live-panels";
import { useOrg } from "../components/Shell";
import { Badge, Card, Freshness, Kpi, LoadError, Meter, Notice, PageHead } from "../components/ui";
import { formatCount, formatPercent } from "../lib/format";
import { attentionReason, fleetSummary } from "../lib/metrics";
import { useLiveHistory } from "../lib/useLiveHistory";

const SERVING = ["ready", "idle"];
const COMING = ["launching", "starting"];

export function Overview() {
  const { org } = useOrg();
  const apps = useApps(org.id);
  const summary = useSummary(org.id);
  const fleet = useMemo(() => (apps.data ? fleetSummary(apps.data) : undefined), [apps.data]);
  const history = useLiveHistory(fleet?.openSessions, apps.dataUpdatedAt);
  const attention = (apps.data ?? []).flatMap((a) => {
    const reason = attentionReason(a);
    return reason === null ? [] : [{ app: a, reason }];
  });
  const workers = summary.data?.workers ?? {};
  const count = (phases: readonly string[]): number => phases.reduce((n, p) => n + (workers[p] ?? 0), 0);
  const ready = count(SERVING);
  const starting = count(COMING);
  const total = Object.values(workers).reduce((a, b) => a + b, 0);
  const waiting = summary.data?.sessions.waiting ?? 0;

  return (
    <>
      <PageHead
        eyebrow={org.name}
        title="Overview"
        sub="What is serving now, and what your sessions used."
        actions={<Freshness updatedAt={Math.min(apps.dataUpdatedAt, summary.dataUpdatedAt || apps.dataUpdatedAt)} failing={apps.isError || summary.isError} />}
      />

      {apps.data !== undefined && apps.data.length === 0 && <FirstRun orgId={org.id} />}

      <h2 className="section-title">
        Right now <span className="source">live, updates as it happens</span>
      </h2>
      {apps.isError && apps.data === undefined ? (
        <LoadError error={apps.error} retry={() => void apps.refetch()} />
      ) : (
        <div className="grid kpis">
          <Kpi
            live
            label="Live sessions"
            value={fleet ? formatCount(fleet.openSessions) : "—"}
            foot={waiting > 0 ? `${formatCount(waiting)} waiting for a worker` : history.length > 1 ? "Trend since you opened this page" : `Across ${fleet?.apps ?? 0} apps`}
            spark={<Sparkline values={history} />}
          />
          <Kpi
            label="Workers ready"
            value={summary.data ? formatCount(ready) : "—"}
            unit={summary.data && total > 0 ? `of ${formatCount(total)}` : undefined}
            foot={starting > 0 ? `${formatCount(starting)} starting` : "None starting"}
          />
          <Kpi
            label="Slot use"
            value={fleet ? formatPercent(fleet.slotUse) : "—"}
            foot={
              fleet && (
                <div style={{ display: "grid", gap: 7 }}>
                  <Meter ratio={fleet.slotUse} label="Share of session slots in use" />
                  <span>{fleet.slotUse === null ? "No ready capacity" : `${formatCount(fleet.availableSlots)} slots free`}</span>
                </div>
              )
            }
          />
          <FirstReplyKpi org={org.id} />
          <Kpi
            label="Need attention"
            value={fleet ? formatCount(fleet.attention) : "—"}
            unit={fleet ? `of ${fleet.apps} apps` : undefined}
            foot={fleet && fleet.attention === 0 ? "All apps are serving normally" : "Listed below"}
          />
        </div>
      )}

      <div className="stack" style={{ marginTop: 14 }}>
        <SessionsChart org={org.id} />
        <div className="grid cols-2">
          <Card title="Needs attention" note={fleet ? `${attention.length} of ${fleet.apps} apps` : undefined} flush>
            {attention.length === 0 ? (
              <div className="card-body">
                <p className="muted">Every app is serving normally.</p>
              </div>
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <tbody>
                    {attention.map(({ app, reason }) => (
                      <tr key={app.app}>
                        <td>
                          <Link className="row-link" to={`apps/${app.app}`}>
                            {app.app}
                          </Link>
                          <span className="cell-sub">{reason}</span>
                        </td>
                        <td>
                          <Badge state={app.traffic_phase} />
                        </td>
                        <td className="actions">
                          <Link className="btn btn-sm" to={`apps/${app.app}${reason === "Rollout in progress" ? "/deployments" : reason === "No ready replica" ? "/workers" : ""}`}>
                            Open
                          </Link>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Card>
          <LiveActivity org={org.id} />
        </div>
        <Notice>
          Usage, end reasons and cost by app are on the <Link to="usage" style={{ textDecoration: "underline", textUnderlineOffset: 3 }}>Usage</Link> page.
        </Notice>
      </div>
    </>
  );
}
