import { useMemo, useState } from "react";
import { Link } from "react-router";
import { useApps, useCosts, useUsage } from "../api/hooks";
import { client } from "../api/runtime";
import { usageReportPath } from "../api/usage";
import { Icon } from "../components/Icon";
import { useOrg } from "../components/Shell";
import { useToast } from "../components/toast";
import { Badge, Card, Empty, LoadError, PageHead, Segmented, SkeletonRows } from "../components/ui";
import { byApp, byRevision, EndReasons, Ranked, revisionLabel, UsageKpis, UsageTrend } from "../components/usage-panels";
import { CostBudgetCard, CostKpis, CostTable } from "../components/spend-panels";
import { formatMinutes, formatUtc, shortId, titleCase } from "../lib/format";
import { HOUR, hourOf, RANGE_PRESETS, usageWindow, type RangePreset } from "../lib/time";
import { useNow } from "../lib/useNow";

const PAGE = 50;

export function Usage() {
  const { org } = useOrg();
  const [range, setRange] = useState<RangePreset>("7d");
  const [app, setApp] = useState("");
  const [shown, setShown] = useState(PAGE);
  const [exporting, setExporting] = useState(false);
  const toast = useToast();
  const hour = hourOf(useNow());
  const window = useMemo(() => usageWindow(range, hour * HOUR), [range, hour]);
  const query = useMemo(() => ({ ...window, app: app || undefined }), [window, app]);
  const apps = useApps(org.id);
  const usage = useUsage(org.id, query);
  const costs = useCosts(org.id, range, app || undefined);
  const newest = useMemo(() => [...(usage.data?.sessions ?? [])].reverse(), [usage.data]);

  const download = async () => {
    setExporting(true);
    try {
      const blob = await client.download(usageReportPath(org.id, query, true));
      const url = URL.createObjectURL(blob);
      const link = Object.assign(document.createElement("a"), { href: url, download: `usage-${org.id}-${new Date(window.from).toISOString().slice(0, 10)}-${range}.csv` });
      link.click();
      URL.revokeObjectURL(url);
    } catch (error) {
      toast.fail(error);
    } finally {
      setExporting(false);
    }
  };

  return (
    <>
      <PageHead
        eyebrow={org.name}
        title="Usage"
        sub="Settled sessions by the UTC time they ended. The totals here are the same numbers as the CSV export."
        actions={
          <>
            <select className="select" aria-label="App" value={app} onChange={(e) => { setApp(e.target.value); setShown(PAGE); }}>
              <option value="">All apps</option>
              {(apps.data ?? []).map((a) => (
                <option key={a.app} value={a.app}>
                  {a.app}
                </option>
              ))}
            </select>
            <Segmented label="Time range" value={range} options={RANGE_PRESETS} onChange={(r) => { setRange(r); setShown(PAGE); }} />
            <button className="btn" type="button" onClick={() => void download()} disabled={exporting || usage.isPending}>
              <Icon name="download" />
              {exporting ? "Preparing…" : "Export CSV"}
            </button>
          </>
        }
      />
      <p className="faint" style={{ margin: "-12px 0 18px", fontSize: 12.5 }}>
        Window: {formatUtc(new Date(window.from).toISOString())} to {formatUtc(new Date(window.to).toISOString())} (end not included)
      </p>
      {usage.isPending ? (
        <Card flush>
          <SkeletonRows rows={6} />
        </Card>
      ) : usage.isError ? (
        <LoadError error={usage.error} retry={() => void usage.refetch()} />
      ) : (
        <div className="stack" style={{ opacity: usage.isPlaceholderData ? 0.6 : 1, transition: "opacity .15s" }}>
          {costs.data ? (
            <>
              <CostKpis cost={costs.data} />
              <CostTable cost={costs.data} />
              <div className="grid cols-2">
                <CostBudgetCard cost={costs.data} />
              </div>
            </>
          ) : costs.isError ? (
            <LoadError error={costs.error} retry={() => void costs.refetch()} />
          ) : null}
          <UsageKpis report={usage.data} />
          <div className="grid cols-2">
            <UsageTrend report={usage.data} window={window} />
            <EndReasons report={usage.data} />
          </div>
          <div className="grid cols-even">
            {app === "" && <Ranked title="By app" note="Session-minutes" groups={byApp(usage.data)} label={(key) => <Link to={`../apps/${key}`}>{key}</Link>} />}
            <Ranked title="By revision" note="Session-minutes" groups={byRevision(usage.data)} label={revisionLabel} />
          </div>
          <Card title="Sessions" note={`${usage.data.session_count.toLocaleString("en-US")} settled · newest first`} flush>
            {newest.length === 0 ? (
              <Empty title="No sessions in this window">Try a longer range or a different app.</Empty>
            ) : (
              <>
                <div className="table-wrap">
                  <table className="data">
                    <thead>
                      <tr>
                        <th>Session</th>
                        <th>App</th>
                        <th>Revision</th>
                        <th>Started (UTC)</th>
                        <th>Ended (UTC)</th>
                        <th className="right">Duration</th>
                        <th>End reason</th>
                      </tr>
                    </thead>
                    <tbody>
                      {newest.slice(0, shown).map((s) => (
                        <tr key={s.session_id}>
                          <td className="mono" title={s.session_id}>
                            {shortId(s.session_id)}
                          </td>
                          <td>{s.app}</td>
                          <td className="mono">{shortId(s.revision_id)}</td>
                          <td className="num">{formatUtc(s.started_at).replace(" UTC", "")}</td>
                          <td className="num">{formatUtc(s.ended_at).replace(" UTC", "")}</td>
                          <td className="right num">{formatMinutes(s.session_minutes)}</td>
                          <td>
                            <Badge state={s.end_reason} label={titleCase(s.end_reason)} tone={s.end_reason === "gateway_lost" ? "warn" : "neutral"} />
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {newest.length > shown && (
                  <div style={{ padding: 14, textAlign: "center", borderTop: "1px solid var(--border)" }}>
                    <button className="btn btn-sm" type="button" onClick={() => setShown((n) => n + PAGE)}>
                      Show {Math.min(PAGE, newest.length - shown)} more of {(newest.length - shown).toLocaleString("en-US")}
                    </button>
                  </div>
                )}
              </>
            )}
          </Card>
        </div>
      )}
    </>
  );
}
