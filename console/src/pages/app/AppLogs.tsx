import { Link } from "react-router";
import { useLogs } from "../../api/hooks";
import { Badge, Card, Empty, Freshness, LoadError, Notice, SkeletonRows } from "../../components/ui";
import { formatUtc, relativeTime } from "../../lib/format";
import { useAppContext } from "./AppLayout";

const STALE_MS = 120_000;

export function AppLogs() {
  const { org, app } = useAppContext();
  const logs = useLogs(org.id, app.app);
  return (
    <div className="stack">
      <Notice>
        <strong>These are snapshots, not a live tail.</strong> Each replica reports its most recent output every few seconds, and a snapshot can miss lines during startup or recycle. Each one shows when it was captured.
      </Notice>
      <div style={{ display: "flex", justifyContent: "flex-end" }}>
        <Freshness updatedAt={logs.dataUpdatedAt} failing={logs.isError} />
      </div>
      {logs.isPending ? (
        <Card flush>
          <SkeletonRows />
        </Card>
      ) : logs.isError && logs.data === undefined ? (
        <LoadError error={logs.error} retry={() => void logs.refetch()} />
      ) : (logs.data ?? []).length === 0 ? (
        <Card flush>
          <Empty title="No output captured" action={<Link className="btn" to="../settings">Open app settings</Link>}>
            Output is collected only when app output is turned on for this app, and only while a replica is running.
          </Empty>
        </Card>
      ) : (
        (logs.data ?? []).map((replica) => {
          const old = Date.now() - Date.parse(replica.updated_at) > STALE_MS;
          return (
            <Card
              key={replica.replica_id}
              flush
              title={
                <span style={{ display: "inline-flex", gap: 10, alignItems: "center" }}>
                  <span className="mono">{replica.replica_id}</span>
                  <Badge state={replica.state} />
                </span>
              }
              note={
                <span title={formatUtc(replica.updated_at)} style={old ? { color: "var(--warn)" } : undefined}>
                  Captured {relativeTime(replica.updated_at)}
                  {old && " · may be out of date"}
                </span>
              }
            >
              {/* App output is untrusted: rendered as text, never as markup. */}
              <pre className="log" tabIndex={0} aria-label={`Output from ${replica.replica_id}`}>
                {replica.tail === "" ? "(no output)" : replica.tail}
              </pre>
            </Card>
          );
        })
      )}
    </div>
  );
}
