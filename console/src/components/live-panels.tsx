import { useMemo, useState } from "react";
import { ApiError } from "../api/client";
import { eventStreamPath, useSeries, useSummary } from "../api/hooks";
import { useLiveStream } from "../api/live";
import * as s from "../api/schemas";
import { formatCount, formatDay, formatLatency, relativeTime } from "../lib/format";
import { describeEvent } from "../lib/events";
import { BarChart, Sparkline } from "./charts";
import { Card, Empty, Kpi, LoadError, Segmented, SkeletonRows } from "./ui";

const WINDOWS: readonly { id: s.SeriesWindow; label: string }[] = [
  { id: "1h", label: "1h" },
  { id: "6h", label: "6h" },
  { id: "24h", label: "24h" },
  { id: "7d", label: "7d" },
];

const clock = (iso: string): string => {
  const d = new Date(iso);
  return `${String(d.getUTCHours()).padStart(2, "0")}:${String(d.getUTCMinutes()).padStart(2, "0")}`;
};

/** Sessions started per bucket, from the minute rollups (ADR-102). */
export function SessionsChart({ org, app }: { org: string; app?: string }) {
  const [window, setWindow] = useState<s.SeriesWindow>("6h");
  const series = useSeries(org, window, app);
  const started = series.data?.counts["session.admitted"] ?? [];
  const ended = series.data?.counts["session.ended"] ?? [];
  const data = useMemo(
    () =>
      (series.data?.buckets ?? []).map((bucket, i) => ({
        key: Date.parse(bucket),
        value: started[i] ?? 0,
        label: window === "7d" ? formatDay(Date.parse(bucket)) : clock(bucket),
        detail: (
          <>
            <b>{window === "7d" ? formatDay(Date.parse(bucket), true) : clock(bucket)} UTC</b>
            <span>
              {formatCount(started[i] ?? 0)} started · {formatCount(ended[i] ?? 0)} ended
            </span>
          </>
        ),
      })),
    [series.data, started, ended, window],
  );
  const total = started.reduce((a, b) => a + b, 0);
  const peak = data.reduce((best, d) => (d.value > best.value ? d : best), { value: -1, label: "" });
  return (
    <Card title="Sessions started" action={<Segmented label="Time range" value={window} options={WINDOWS} onChange={setWindow} />}>
      {series.isPending ? (
        <SkeletonRows rows={3} />
      ) : series.isError && series.data === undefined ? (
        series.error instanceof ApiError && series.error.kind === "server" ? (
          <Empty title="Charts are catching up">The time-series store is not answering. Live numbers above are unaffected.</Empty>
        ) : (
          <LoadError error={series.error} retry={() => void series.refetch()} />
        )
      ) : (
        <div style={{ opacity: series.isPlaceholderData ? 0.6 : 1, transition: "opacity .15s" }}>
          <BarChart data={data} height={190} formatTick={(v) => formatCount(Math.round(v))} ariaLabel="Sessions started per interval" />
          <div style={{ display: "flex", flexWrap: "wrap", gap: "6px 22px", marginTop: 12, fontSize: 12.5, color: "var(--text-2)" }}>
            <span>
              <strong className="num" style={{ color: "var(--text)" }}>{formatCount(total)}</strong> started
            </span>
            {peak.value > 0 && (
              <span>
                Peak <strong className="num" style={{ color: "var(--text)" }}>{formatCount(peak.value)}</strong> at {peak.label}
              </span>
            )}
            <span>
              <strong className="num" style={{ color: "var(--text)" }}>{formatCount(ended.reduce((a, b) => a + b, 0))}</strong> ended
            </span>
          </div>
        </div>
      )}
    </Card>
  );
}

const MAX_ACTIVITY = 40;

/** What is happening now, from the commit-ordered event stream (ADR-103). */
export function LiveActivity({ org, app, limit = 8 }: { org: string; app?: string; limit?: number }) {
  const live = useLiveStream(eventStreamPath(org, app), s.consoleEvent, { kind: "event", max: MAX_ACTIVITY, order: "prepend", since: 3600 });
  const note = live.status === "live" ? "live" : live.status === "ended" ? "stopped" : "connecting…";
  return (
    <Card title="Live activity" note={note} flush>
      {live.error ? (
        <div className="card-body">
          <LoadError error={live.error} />
        </div>
      ) : live.items.length === 0 ? (
        <Empty title="Nothing yet">New sessions, workers and deployments show up here as they happen.</Empty>
      ) : (
        <ul className="timeline">
          {live.items.slice(0, limit).map((e) => {
            const d = describeEvent(e);
            return (
              <li key={e.id}>
                <span className="dot" data-kind={d.dot} />
                <span>
                  {d.text} {!app && <span className="muted">· {e.app}</span>}
                  {d.sub && <span className="cell-sub">{d.sub}</span>}
                </span>
                <time dateTime={e.at}>{relativeTime(e.at)}</time>
              </li>
            );
          })}
        </ul>
      )}
    </Card>
  );
}

/** A timeline of one subject's events, oldest first (a session or a worker). */
export function EventTimeline({ events }: { events: readonly s.ConsoleEvent[] }) {
  if (events.length === 0) return <Empty title="No events kept">Events are kept for seven days.</Empty>;
  return (
    <div className="scroll-region" tabIndex={0} aria-label="Events">
      <ul className="timeline">
        {events.map((e) => {
          const d = describeEvent(e);
          return (
            <li key={e.id}>
              <span className="dot" data-kind={d.dot} />
              <span>
                {d.text}
                {d.sub && <span className="cell-sub">{d.sub}</span>}
              </span>
              <time dateTime={e.at} className="num">
                {clock(e.at)}
              </time>
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/**
 * Time from a client's connection to the app's first message, as the gateway measured it
 * (ADR-107): the median over sessions that ended in the last 15 minutes, with a 6-hour trend.
 */
export function FirstReplyKpi({ org, app }: { org: string; app?: string }) {
  const summary = useSummary(org, app);
  const series = useSeries(org, "6h", app);
  const latency = summary.data?.latency;
  const trend = useMemo(() => (series.data?.latency.first_output_p50_ms ?? []).filter((v): v is number => v !== null), [series.data]);
  const measured = latency !== undefined && latency.sessions > 0 && latency.first_output_p50_ms !== undefined;
  return (
    <Kpi
      label="First reply"
      value={measured ? formatLatency(latency.first_output_p50_ms) : "—"}
      unit={measured ? "median" : undefined}
      foot={measured ? `95th percentile ${formatLatency(latency.first_output_p95_ms)} · ${formatCount(latency.sessions)} sessions` : "No session ended in the last 15 minutes"}
      spark={<Sparkline values={trend} />}
    />
  );
}

/** One session's reply times, exchange by exchange, from its gateway measurement (ADR-107). */
export function SessionTimingCard({ timing }: { timing: s.SessionTiming | undefined }) {
  const replies = timing?.reply_ms ?? [];
  const data = useMemo(
    () =>
      replies.map((ms, i) => ({
        key: i,
        value: ms,
        label: String(i + 1),
        detail: (
          <>
            <b>Exchange {i + 1}</b>
            <span>Replied in {formatLatency(ms)}</span>
          </>
        ),
      })),
    [replies],
  );
  if (timing === undefined) {
    return (
      <Card title="Timing">
        <Empty title="Nothing measured yet">Timing appears once the app sends its first message.</Empty>
      </Card>
    );
  }
  const more = (timing.replies ?? 0) - replies.length;
  return (
    <Card title="Timing" note="measured at the gateway">
      <dl className="facts">
        <dt>First message from the app</dt>
        <dd className="num">{formatLatency(timing.first_output_ms)}</dd>
        <dt>First answer after the client spoke</dt>
        <dd className="num">{formatLatency(timing.first_response_ms)}</dd>
        <dt>Reply time</dt>
        <dd className="num">
          {timing.reply_p50_ms === undefined ? "—" : `${formatLatency(timing.reply_p50_ms)} median · ${formatLatency(timing.reply_p95_ms)} p95`}
        </dd>
        <dt>Longest silence</dt>
        <dd className="num">{formatLatency(timing.max_stall_ms)}</dd>
      </dl>
      {data.length > 1 && (
        <div style={{ marginTop: 14 }}>
          <BarChart data={data} height={150} formatTick={(v) => formatLatency(v)} ariaLabel="Reply time for each exchange" />
          {more > 0 && <p className="card-note" style={{ marginTop: 8 }}>The first {formatCount(replies.length)} of {formatCount(timing.replies ?? 0)} exchanges are shown.</p>}
        </div>
      )}
    </Card>
  );
}
