import { useState } from "react";
import { Link, useParams } from "react-router";
import { ApiError } from "../../api/client";
import { useSession } from "../../api/hooks";
import { EventTimeline, SessionTimingCard } from "../../components/live-panels";
import { useToast } from "../../components/toast";
import { Badge, Card, Confirm, Copy, Empty, LoadError, SkeletonRows } from "../../components/ui";
import { endReason, sessionState, workerId } from "../../lib/events";
import { formatUtc, shortId } from "../../lib/format";
import { can } from "../../lib/permissions";
import { useNow } from "../../lib/useNow";
import { useEndSession } from "./sessionActions";
import { sessionDuration } from "./AppSessions";
import { useAppContext } from "./AppLayout";

export function SessionDetail() {
  const { org, app } = useAppContext();
  const { session: id = "" } = useParams();
  const session = useSession(org.id, app.app, id);
  const now = useNow();
  const end = useEndSession(org.id, app.app, id);
  const toast = useToast();
  const [asking, setAsking] = useState(false);

  if (session.isPending) {
    return (
      <Card flush>
        <SkeletonRows rows={6} />
      </Card>
    );
  }
  if (session.isError && session.data === undefined) {
    if (session.error instanceof ApiError && session.error.kind === "not_found") {
      return (
        <Card>
          <Empty title="Session not found" action={<Link className="btn" to="../sessions">Back to sessions</Link>}>
            It may belong to another app, or its record is older than this organization keeps.
          </Empty>
        </Card>
      );
    }
    return <LoadError error={session.error} retry={() => void session.refetch()} />;
  }
  const s = session.data;
  const st = sessionState(s);
  const live = s.state !== "ended";
  return (
    <div className="stack">
      <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 10 }}>
        <Link className="card-note" to="../sessions">
          ← Sessions
        </Link>
        <h2 className="card-title mono" style={{ fontSize: 15 }}>
          {shortId(s.id)}
        </h2>
        <Badge state={s.state} label={st.label} tone={st.tone} />
        <span style={{ flex: "1 1 auto" }} />
        {live && can(org.role, "manage") && (
          <button className="btn btn-danger" type="button" onClick={() => { end.reset(); setAsking(true); }}>
            End session
          </button>
        )}
      </div>
      <div className="grid cols-2">
        <Card title="What happened" note="times in UTC" flush>
          <EventTimeline events={s.events} />
        </Card>
        <Card title="Details">
          <dl className="facts">
            <dt>Session ID</dt>
            <dd>
              <Copy value={s.id} display={shortId(s.id)} />
            </dd>
            <dt>Revision</dt>
            <dd>{s.revision ? <span className="chip">{shortId(s.revision)}</span> : "—"}</dd>
            <dt>Worker</dt>
            <dd>
              {s.worker ? <Link className="mono" to={`../workers/${s.worker}`}>{workerId(s.worker)}</Link> : "—"}
              {s.moved && <span className="muted"> (moved once)</span>}
            </dd>
            <dt>Admitted</dt>
            <dd>{formatUtc(s.admitted_at)}</dd>
            <dt>{live ? "Running for" : "Lasted"}</dt>
            <dd className="num">{sessionDuration(s, now)}</dd>
            {!live && (
              <>
                <dt>Ended</dt>
                <dd>
                  {formatUtc(s.ended_at)}
                  {s.end_reason && <span className="cell-sub">{endReason(s.end_reason)}</span>}
                </dd>
              </>
            )}
          </dl>
        </Card>
      </div>
      <SessionTimingCard timing={s.timing} />
      {asking && (
        <Confirm
          open
          onClose={() => setAsking(false)}
          onConfirm={() =>
            end.mutate(undefined, {
              onSuccess: () => {
                toast.ok("The session is ending.");
                setAsking(false);
              },
            })
          }
          title="End this session?"
          description="The client is disconnected and the session is settled. This cannot be undone."
          confirmLabel="End session"
          danger
          pending={end.isPending}
          error={end.error ?? undefined}
        />
      )}
    </div>
  );
}
