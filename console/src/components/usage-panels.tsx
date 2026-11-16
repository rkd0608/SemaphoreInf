import { useMemo, useState } from "react";
import type { UsageReport } from "../api/schemas";
import { formatCount, formatDay, formatMinutes, formatMinuteTotal, formatPercent, shortId, titleCase } from "../lib/format";
import { bucketSeries, durationStats, groupTotals, peakConcurrency, unconnectedShare, type GroupTotal } from "../lib/metrics";
import { DAY, type UsageWindow } from "../lib/time";
import { BarChart, ShareBar, type Part } from "./charts";
import { Card, Empty, Kpi, Meter, Segmented } from "./ui";

/** The settled-usage tiles. Totals come from the report itself so they match the CSV export. */
export function UsageKpis({ report }: { report: UsageReport }) {
  const stats = useMemo(() => durationStats(report.sessions), [report.sessions]);
  const peak = useMemo(() => peakConcurrency(report.sessions), [report.sessions]);
  const missed = unconnectedShare(report.session_count, report.unconnected_count);
  return (
    <div className="grid kpis">
      <Kpi label="Sessions" value={formatCount(report.session_count)} foot="Settled in this window" />
      <Kpi label="Session-minutes" value={formatMinuteTotal(report.session_minutes)} foot={`Mean ${formatMinutes(stats.mean)} per session`} />
      <Kpi label="Median duration" value={formatMinutes(stats.p50)} foot={`p95 ${formatMinutes(stats.p95)} · longest ${formatMinutes(stats.max)}`} />
      <Kpi label="Peak concurrency" value={formatCount(peak)} foot="Most sessions open at once" />
      <Kpi label="Never connected" value={formatCount(report.unconnected_count)} foot={missed === null ? "No admissions" : `${formatPercent(missed)} of admissions · not billed`} />
    </div>
  );
}

type Measure = "sessions" | "minutes";
const MEASURES = [
  { id: "sessions", label: "Sessions" },
  { id: "minutes", label: "Minutes" },
] as const;

export function UsageTrend({ report, window }: { report: UsageReport; window: UsageWindow }) {
  const [measure, setMeasure] = useState<Measure>("sessions");
  const hourly = window.step < DAY;
  const data = useMemo(
    () =>
      bucketSeries(report.sessions, window.from, window.to, window.step).map((b) => ({
        key: b.start,
        value: measure === "sessions" ? b.sessions : b.minutes,
        label: hourly ? `${String(new Date(b.start).getUTCHours()).padStart(2, "0")}:00` : formatDay(b.start),
        detail: (
          <>
            <b>{formatDay(b.start, hourly)} UTC</b>
            <span>
              {formatCount(b.sessions)} sessions · {formatMinuteTotal(b.minutes)} min
            </span>
          </>
        ),
      })),
    [report.sessions, window, measure, hourly],
  );
  return (
    <Card title={measure === "sessions" ? `Sessions per ${hourly ? "hour" : "day"}` : `Session-minutes per ${hourly ? "hour" : "day"}`} action={<Segmented label="Measure" value={measure} options={MEASURES} onChange={setMeasure} />}>
      {report.session_count === 0 ? (
        <Empty title="No sessions in this window">Sessions appear here once they end and are settled.</Empty>
      ) : (
        <BarChart
          data={data}
          series={measure === "sessions" ? 1 : 2}
          formatTick={formatCount}
          ariaLabel={`${measure === "sessions" ? "Sessions" : "Session-minutes"} per ${hourly ? "hour" : "day"}, by the UTC time each session ended`}
        />
      )}
    </Card>
  );
}

const toParts = (groups: readonly GroupTotal[], label: (key: string) => string): Part[] =>
  groups.map((g) => ({ key: g.key, label: label(g.key), value: g.sessions, share: g.share, detail: formatCount(g.sessions) }));

export function EndReasons({ report }: { report: UsageReport }) {
  const parts = useMemo(() => toParts(groupTotals(report.sessions, (s) => s.end_reason || "unknown"), titleCase), [report.sessions]);
  return (
    <Card title="How sessions ended" note="Share of settled sessions">
      {parts.length === 0 ? <p className="muted">Nothing to show yet.</p> : <ShareBar parts={parts} ariaLabel="Share of sessions by end reason" />}
    </Card>
  );
}

/** A ranked list with one neutral bar per row: magnitude only, so a single hue. */
export function Ranked({ title, note, groups, label }: { title: string; note: string; groups: readonly GroupTotal[]; label: (key: string) => React.ReactNode }) {
  const top = groups[0]?.minutes ?? 0;
  return (
    <Card title={title} note={note}>
      {groups.length === 0 ? (
        <p className="muted">Nothing to show yet.</p>
      ) : (
        <div className="rank">
          {groups.slice(0, 6).map((g) => (
            <div className="rank-row" key={g.key}>
              <div className="rank-top">
                <span>{label(g.key)}</span>
                <span className="num muted">
                  {formatMinuteTotal(g.minutes)} min · {formatCount(g.sessions)} sessions
                </span>
              </div>
              <Meter plain ratio={top === 0 ? 0 : g.minutes / top} label={`${g.key} session-minutes`} />
            </div>
          ))}
        </div>
      )}
    </Card>
  );
}

export const byApp = (report: UsageReport): GroupTotal[] => [...groupTotals(report.sessions, (s) => s.app)].sort((a, b) => b.minutes - a.minutes);
export const byRevision = (report: UsageReport): GroupTotal[] => [...groupTotals(report.sessions, (s) => s.revision_id)].sort((a, b) => b.minutes - a.minutes);
export const revisionLabel = (key: string) => <span className="mono">{shortId(key)}</span>;
