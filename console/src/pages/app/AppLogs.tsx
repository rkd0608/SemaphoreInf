import { useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router";
import { logStreamPath } from "../../api/hooks";
import { useLiveStream } from "../../api/live";
import * as s from "../../api/schemas";
import { Card, Empty, LoadError, Notice, Segmented } from "../../components/ui";
import { shortId } from "../../lib/format";
import { useAppContext } from "./AppLayout";

type Mode = "follow" | "pause";
type Stream = "all" | "stdout" | "stderr";
const MODES: readonly { id: Mode; label: string }[] = [
  { id: "follow", label: "Follow" },
  { id: "pause", label: "Pause" },
];
const STREAMS: readonly { id: Stream; label: string }[] = [
  { id: "all", label: "All" },
  { id: "stdout", label: "stdout" },
  { id: "stderr", label: "stderr" },
];
const MAX_BATCHES = 600;
const REPLAY_SECONDS = 120;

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
  useEffect(() => {
    // Follow the newest line unless the reader has scrolled up to read.
    const el = box.current;
    if (el && mode === "follow" && el.scrollHeight - el.scrollTop - el.clientHeight < 80) el.scrollTop = el.scrollHeight;
  }, [shown.length, mode]);
  const state = mode === "pause" ? "Paused" : live.status === "live" ? "Following" : live.status === "ended" ? "Stopped" : "Connecting…";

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
      {live.notice && (
        <Notice tone="warn">
          <strong>Output collection is off for this app.</strong> Turn it on in <Link to="../settings" style={{ textDecoration: "underline" }}>settings</Link> to follow its output here.
        </Notice>
      )}
      {live.gap && (
        <Notice tone="warn">
          <strong>Some output was removed by its retention</strong> before it could be shown here.
        </Notice>
      )}
      {live.error ? (
        <LoadError error={live.error} />
      ) : (
        <Card title="Output" note={`last ${REPLAY_SECONDS / 60} minutes, then live`} flush>
          {shown.length === 0 ? (
            <Empty title={rows.length === 0 ? "No output yet" : "No line matches"}>
              {rows.length === 0 ? "Lines appear here as soon as the app writes them." : undefined}
            </Empty>
          ) : (
            <div className="log" ref={box} tabIndex={0} aria-label={`Output from ${app.app}`} style={{ marginTop: 12, maxHeight: 560 }}>
              {shown.map((r) => (
                <div key={r.key} style={{ display: "grid", gridTemplateColumns: "96px 92px minmax(0, 1fr)", gap: 12, color: r.dropped ? "var(--warn)" : r.stream === "stderr" ? "var(--bad)" : undefined }}>
                  <span className="faint">{time(r.at)}</span>
                  <span className="faint" title={r.replica}>
                    {shortId(r.replica)}
                  </span>
                  <span>{r.text}</span>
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
