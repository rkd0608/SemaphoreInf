import { useMemo, useState } from "react";
import { Link } from "react-router";
import { useApps, useAudit, useUsage } from "../api/hooks";
import { Sparkline } from "../components/charts";
import { useOrg } from "../components/Shell";
import { Badge, Card, Empty, Freshness, Kpi, LoadError, Meter, PageHead, Segmented, SkeletonRows } from "../components/ui";
import { byApp, EndReasons, Ranked, UsageKpis, UsageTrend } from "../components/usage-panels";
import { formatCount, formatPercent, relativeTime, shortId, titleCase } from "../lib/format";
import { attentionReason, fleetSummary } from "../lib/metrics";
import { can } from "../lib/permissions";
import { succeeded } from "../lib/status";
import { HOUR, hourOf, RANGE_PRESETS, usageWindow, type RangePreset } from "../lib/time";
import { useNow } from "../lib/useNow";
import { useLiveHistory } from "../lib/useLiveHistory";

export function Overview() {
  const { org } = useOrg();
  const [range, setRange] = useState<RangePreset>("7d");
  const hour = hourOf(useNow());
  const window = useMemo(() => usageWindow(range, hour * HOUR), [range, hour]);
  const apps = useApps(org.id);
  const usage = useUsage(org.id, window);
  const seesAudit = can(org.role, "manage");
  const audit = useAudit(org.id, seesAudit);
  const fleet = useMemo(() => (apps.data ? fleetSummary(apps.data) : undefined), [apps.data]);
  const history = useLiveHistory(fleet?.openSessions, apps.dataUpdatedAt);
  const attention = (apps.data ?? []).flatMap((a) => {
    const reason = attentionReason(a);
    return reason === null ? [] : [{ app: a, reason }];
  });
  const rangeLabel = RANGE_PRESETS.find((p) => p.id === range)?.label ?? "";

  return (
    <>
      <PageHead
        eyebrow={org.name}
        title="Overview"
        sub="What is serving now, and what your sessions used."
        actions={<Freshness updatedAt={apps.dataUpdatedAt} failing={apps.isError} />}
      />

      <h2 className="section-title">
        Right now <span className="source">live status, refreshed every 5 seconds</span>
      </h2>
      {apps.isError && apps.data === undefined ? (
        <LoadError error={apps.error} retry={() => void apps.refetch()} />
      ) : (
        <div className="grid kpis">
          <Kpi
            live
            label="Live sessions"
            value={fleet ? formatCount(fleet.openSessions) : "—"}
            foot={history.length > 1 ? "Trend since you opened this page" : `Across ${fleet?.apps ?? 0} apps`}
            spark={<Sparkline values={history} />}
          />
          <Kpi
            label="Ready replicas"
            value={fleet ? formatCount(fleet.readyReplicas) : "—"}
            foot={fleet && fleet.startingReplicas > 0 ? `${fleet.startingReplicas} more starting` : "None starting"}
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
          <Kpi
            label="Need attention"
            value={fleet ? formatCount(fleet.attention) : "—"}
            unit={fleet ? `of ${fleet.apps} apps` : undefined}
            foot={fleet && fleet.attention === 0 ? "All apps are serving normally" : "Listed below"}
          />
        </div>
      )}

      {attention.length > 0 && (
        <div className="stack" style={{ marginTop: 14 }}>
          <Card flush>
            <div className="table-wrap">
              <table className="data">
                <tbody>
                  {attention.map(({ app, reason }) => (
                    <tr key={app.app}>
                      <td>
                        <Link className="row-link" to={`apps/${app.app}`}>
                          {app.app}
                        </Link>
                      </td>
                      <td>
                        <Badge state={app.traffic_phase} />
                      </td>
                      <td className="muted">{reason}</td>
                      <td className="actions">
                        <Link className="btn btn-sm" to={`apps/${app.app}${reason === "Rollout in progress" ? "/deployments" : reason === "No ready replica" ? "/diagnostics" : ""}`}>
                          Open
                        </Link>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </Card>
        </div>
      )}

      <h2 className="section-title">
        Usage <span className="source">settled sessions, last {rangeLabel}, UTC</span>
        <span style={{ order: 3, letterSpacing: 0, textTransform: "none" }}>
          <Segmented label="Time range" value={range} options={RANGE_PRESETS} onChange={setRange} />
        </span>
      </h2>
      {usage.isPending ? (
        <Card flush>
          <SkeletonRows rows={5} />
        </Card>
      ) : usage.isError ? (
        <LoadError error={usage.error} retry={() => void usage.refetch()} />
      ) : (
        <div className="stack" style={{ opacity: usage.isPlaceholderData ? 0.6 : 1, transition: "opacity .15s" }}>
          <UsageKpis report={usage.data} />
          <div className="grid cols-2">
            <UsageTrend report={usage.data} window={window} />
            <EndReasons report={usage.data} />
          </div>
          <div className="grid cols-2">
            <Ranked title="Usage by app" note="Session-minutes" groups={byApp(usage.data)} label={(key) => <Link to={`apps/${key}`}>{key}</Link>} />
            <Card title="Recent activity" action={seesAudit ? <Link className="card-note" to="audit">View audit log →</Link> : undefined} flush>
              {!seesAudit ? (
                <Empty title="Admins only">The audit log is visible to admins and owners of this organization.</Empty>
              ) : audit.isPending ? (
                <SkeletonRows />
              ) : audit.isError ? (
                <div className="card-body">
                  <LoadError error={audit.error} />
                </div>
              ) : audit.data.length === 0 ? (
                <Empty title="Nothing recorded yet" />
              ) : (
                <ul className="timeline">
                  {audit.data.slice(0, 6).map((e) => (
                    <li key={e.id}>
                      <span className="dot" data-kind={succeeded(e.result) ? "state" : "other"} />
                      <span>
                        {titleCase(e.action.replace(/\./g, " "))} <span className="muted" title={e.target}>· {shortId(e.target)}</span>
                        <span className="cell-sub" title={e.actor_id}>{shortId(e.actor_id)}</span>
                      </span>
                      <time dateTime={e.created_at}>{relativeTime(e.created_at)}</time>
                    </li>
                  ))}
                </ul>
              )}
            </Card>
          </div>
        </div>
      )}
    </>
  );
}
