import { useState } from "react";
import { Link } from "react-router";
import { useSessions } from "../../api/hooks";
import type { ConsoleSession } from "../../api/schemas";
import { Pager, usePaged } from "../../components/pager";
import { Badge, Card, Empty, Freshness, LoadError, Segmented, SkeletonRows } from "../../components/ui";
import { endReason, sessionState, workerId } from "../../lib/events";
import { formatMinutes, relativeTime, shortId } from "../../lib/format";
import { useNow } from "../../lib/useNow";
import { useAppContext } from "./AppLayout";

type View = "live" | "ended";
const VIEWS: readonly { id: View; label: string }[] = [
  { id: "live", label: "Live" },
  { id: "ended", label: "Ended" },
];

/** How long a session has run, or ran. */
export function sessionDuration(s: ConsoleSession, now: number): string {
  const from = Date.parse(s.started_at ?? s.admitted_at);
  const to = s.ended_at ? Date.parse(s.ended_at) : now;
  return formatMinutes(Math.max(0, to - from) / 60_000);
}

export function AppSessions() {
  const { org, app } = useAppContext();
  const [view, setView] = useState<View>("live");
  const [find, setFind] = useState("");
  const sessions = useSessions(org.id, app.app, view);
  const now = useNow();
  const rows = (sessions.data?.pages ?? []).flatMap((p) => p.sessions).filter((s) => s.id.includes(find.trim().toLowerCase()));
  const paged = usePaged(rows, `${view}|${find}`);

  return (
    <div className="stack">
      <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 10 }}>
        <Segmented label="Which sessions" value={view} options={VIEWS} onChange={setView} />
        <span style={{ flex: "1 1 auto" }} />
        <Freshness updatedAt={sessions.dataUpdatedAt} failing={sessions.isError} />
        <input className="input" type="search" placeholder="Find a session ID" aria-label="Find a session ID" value={find} onChange={(e) => setFind(e.target.value)} style={{ width: 220 }} />
      </div>
      <Card flush>
        {sessions.isPending ? (
          <SkeletonRows rows={6} />
        ) : sessions.isError && sessions.data === undefined ? (
          <div className="card-body">
            <LoadError error={sessions.error} retry={() => void sessions.refetch()} />
          </div>
        ) : rows.length === 0 ? (
          <Empty title={find ? "No session matches that ID" : view === "live" ? "No live sessions" : "No ended sessions yet"}>
            {view === "live" && !find ? "Sessions show up here the moment they are admitted." : undefined}
          </Empty>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>Session</th>
                  <th>State</th>
                  <th>Started</th>
                  <th className="right">Duration</th>
                  <th>Worker</th>
                  <th>Revision</th>
                </tr>
              </thead>
              <tbody>
                {paged.rows.map((s) => {
                  const st = sessionState(s);
                  return (
                    <tr key={s.id}>
                      <td>
                        <Link className="row-link mono" to={s.id}>
                          {shortId(s.id)}
                        </Link>
                        {s.end_reason && <span className="cell-sub">{endReason(s.end_reason)}</span>}
                      </td>
                      <td>
                        <Badge state={s.state} label={st.label} tone={st.tone} />
                      </td>
                      <td className="muted">{relativeTime(s.admitted_at, now)}</td>
                      <td className="right num">{sessionDuration(s, now)}</td>
                      <td>{s.worker ? <Link className="mono" to={`../workers/${s.worker}`}>{workerId(s.worker)}</Link> : <span className="faint">—</span>}</td>
                      <td>{s.revision ? <span className="chip">{shortId(s.revision)}</span> : <span className="faint">—</span>}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
        {rows.length > 0 && (
          <Pager
            paged={paged}
            noun="sessions"
            hasMore={sessions.hasNextPage}
            loadingMore={sessions.isFetchingNextPage}
            onLoadMore={() => sessions.fetchNextPage()}
          />
        )}
      </Card>
    </div>
  );
}
