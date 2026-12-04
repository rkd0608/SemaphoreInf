import { useEffect, useMemo, useRef, useState } from "react";
import { logStreamPath } from "../../api/hooks";
import { useLiveStream } from "../../api/live";
import * as s from "../../api/schemas";
import { Card, Empty, LoadError, Notice, Segmented } from "../../components/ui";
import { shortId } from "../../lib/format";
import { useAppContext } from "./AppLayout";

type Mode = "follow" | "pause";
type Stream = "all" | "platform" | "stdout" | "stderr";
const MODES: readonly { id: Mode; label: string }[] = [
  { id: "follow", label: "Follow" },
  { id: "pause", label: "Pause" },
];
const STREAMS: readonly { id: Stream; label: string }[] = [
  { id: "all", label: "All" },
  { id: "platform", label: "Infrastructure" },
  { id: "stdout", label: "stdout" },
  { id: "stderr", label: "stderr" },
];
const MAX_BATCHES = 600;
const REPLAY_SECONDS = 3600;

interface Row {
  readonly key: string;
  readonly at: string;
  readonly replica: string;
  readonly stream: string;
  readonly text: string;
  readonly dropped: boolean;
}

const time = (iso: string): string => {
  const d = new Date(iso);
  return `${String(d.getUTCHours()).padStart(2, "0")}:${String(d.getUTCMinutes()).padStart(2, "0")}:${String(d.getUTCSeconds()).padStart(2, "0")}.${String(d.getUTCMilliseconds()).padStart(3, "0")}`;
};

/** App output followed live (ADR-103). Output is untrusted: it is rendered as text, never markup. */
export function AppLogs() {
  const { org, app } = useAppContext();
  const [mode, setMode] = useState<Mode>("follow");
  const [stream, setStream] = useState<Stream>("all");
  const [replica, setReplica] = useState("all");
  const [filter, setFilter] = useState("");
  const live = useLiveStream(logStreamPath(org.id, app.app), s.logBatch, {
    kind: "log",
    max: MAX_BATCHES,
    order: "append",
    since: REPLAY_SECONDS,
    paused: mode === "pause",
  });
  const rows = useMemo<Row[]>(
    () =>
      live.items.flatMap((b, i) => [
        ...(b.dropped
          ? [{ key: `${i}-d`, at: b.lines[0]?.t ?? "", replica: b.replica, stream: "stderr", text: `[${b.dropped} lines dropped: the app wrote faster than its output limit]`, dropped: true }]
          : []),
        ...b.lines.map((l, j) => ({ key: `${i}-${j}`, at: l.t, replica: b.replica, stream: l.stream, text: l.text, dropped: false })),
      ]),
    [live.items],
  );
  const replicas = useMemo(() => [...new Set(rows.map((r) => r.replica))].sort(), [rows]);
  const needle = filter.trim().toLowerCase();
  const shown = rows.filter(
    (r) => (stream === "all" || r.stream === stream || r.dropped) && (replica === "all" || r.replica === replica) && (needle === "" || r.text.toLowerCase().includes(needle)),
  );
  const box = useRef<HTMLDivElement>(null);
  const atEnd = useRef(true);
  useEffect(() => {
    // Follow the newest line unless the reader has scrolled up to read.
    const el = box.current;
    if (el && mode === "follow" && atEnd.current) el.scrollTop = el.scrollHeight;
  }, [live.items, shown.length, mode]);
  const state = mode === "pause" ? "Paused" : live.status === "live" ? "Following" : live.status === "ended" ? "Stopped" : live.status === "retrying" ? "Reconnecting…" : "Connecting…";

  return (
    <div className="stack">
      <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 10 }}>
        <Segmented label="Following" value={mode} options={MODES} onChange={setMode} />
        <Segmented label="Stream" value={stream} options={STREAMS} onChange={setStream} />
        <select className="select" aria-label="Worker" value={replica} onChange={(e) => setReplica(e.target.value)}>
          <option value="all">All workers</option>
          {replicas.map((r) => (
            <option key={r} value={r}>
              {shortId(r)}
            </option>
          ))}
        </select>
        <span style={{ flex: "1 1 auto" }} />
        <span className="freshness">
          <span className="live-dot" data-state={mode === "follow" && live.status === "live" ? "live" : "stale"} aria-hidden="true" />
          {state}
        </span>
        <input className="input" type="search" placeholder="Filter lines" aria-label="Filter lines" value={filter} onChange={(e) => setFilter(e.target.value)} style={{ width: 200 }} />
      </div>
      {live.gap && (
        <Notice tone="warn">
          <strong>Some output was removed by its retention</strong> before it could be shown here.
        </Notice>
      )}
      {live.error ? (
        <LoadError error={live.error} />
      ) : (
        <Card title="Logs" note="Last hour, then live" flush>
          {shown.length === 0 ? (
            <Empty title={rows.length === 0 ? "No logs in this window" : "No line matches"}>
              {rows.length === 0 ? "Worker activity and application output appear here as they arrive." : undefined}
            </Empty>
          ) : (
            <div className="log" ref={box} onScroll={(e) => {
              const el = e.currentTarget;
              atEnd.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
            }} tabIndex={0} aria-label={`Logs for ${app.app}`} style={{ marginTop: 12, maxHeight: 560 }}>
              {shown.map((r) => (
                <div key={r.key} style={{ display: "grid", gridTemplateColumns: "96px 92px minmax(0, 1fr)", gap: 12, color: r.dropped ? "var(--warn)" : r.stream === "stderr" ? "var(--bad)" : undefined }}>
                  <span className="faint">{time(r.at)}</span>
                  <span className="faint" title={r.replica}>
                    {shortId(r.replica)}
                  </span>
                  <span>{r.stream === "platform" && <span className="faint">[Infrastructure] </span>}{r.text}</span>
                </div>
              ))}
            </div>
          )}
        </Card>
      )}
      <Notice>
        Follow it from a terminal with <span className="mono">sema-app app logs --org {org.id} --name {app.app} --follow</span>.
      </Notice>
    </div>
  );
}
