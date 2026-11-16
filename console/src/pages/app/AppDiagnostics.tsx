import { useDiagnostics } from "../../api/hooks";
import { Badge, Card, Empty, LoadError, SkeletonRows } from "../../components/ui";
import { formatUtc, relativeTime, shortId, titleCase } from "../../lib/format";
import { useAppContext } from "./AppLayout";

export function AppDiagnostics() {
  const { org, app } = useAppContext();
  const diagnostics = useDiagnostics(org.id, app.app);
  if (diagnostics.isPending) {
    return (
      <Card flush>
        <SkeletonRows rows={6} />
      </Card>
    );
  }
  if (diagnostics.isError && diagnostics.data === undefined) return <LoadError error={diagnostics.error} retry={() => void diagnostics.refetch()} />;
  const view = diagnostics.data;
  if (view === undefined) return null;
  const events = [...view.events].reverse();

  return (
    <div className="grid cols-2">
      <Card title="Platform events" note={`Latest ${events.length}, newest first`} flush>
        {events.length === 0 ? (
          <Empty title="No events yet">Events appear when workers are allocated and replicas start, serve and recycle.</Empty>
        ) : (
          <ul className="timeline">
            {events.map((e, i) => (
              <li key={`${e.at}-${e.name}-${i}`}>
                <span className="dot" data-kind={e.kind} />
                <span>
                  {titleCase(e.name)}
                  <span className="cell-sub">
                    {titleCase(e.kind)}
                    {e.replica && (
                      <>
                        {" · "}
                        <span className="mono">{shortId(e.replica)}</span>
                      </>
                    )}
                    {e.generation !== undefined && ` · generation ${e.generation}`}
                    {" · "}
                    <span className="mono">{shortId(e.revision)}</span>
                  </span>
                </span>
                <time dateTime={e.at} title={formatUtc(e.at)}>
                  {relativeTime(e.at)}
                </time>
              </li>
            ))}
          </ul>
        )}
      </Card>
      <div className="stack">
        <Card title="Failure reports" note={view.failures.length === 0 ? undefined : `${view.failures.length} recent`}>
          {view.failures.length === 0 ? (
            <p className="muted">No failed starts or recycles on record.</p>
          ) : (
            <div className="stack">
              {view.failures.map((f, i) => (
                <div key={`${f.at}-${i}`} className="stack" style={{ gap: 9 }}>
                  <div style={{ display: "flex", alignItems: "center", gap: 9, flexWrap: "wrap" }}>
                    <Badge state="failed" label={`${titleCase(f.kind)} failed`} />
                    <span>{titleCase(f.reason)}</span>
                    <span className="faint" title={formatUtc(f.at)} style={{ marginLeft: "auto", fontSize: 12 }}>
                      {relativeTime(f.at)}
                    </span>
                  </div>
                  <span className="cell-sub">
                    Phase {titleCase(f.phase).toLowerCase()} · <span className="mono">{shortId(f.replica)}</span> · generation {f.generation} · <span className="mono">{shortId(f.revision)}</span>
                  </span>
                  {f.untrusted_app_output && (
                    <>
                      <span className="faint" style={{ fontSize: 12 }}>
                        Output from your app, shown as plain text
                      </span>
                      <pre className="log inset">{f.untrusted_app_output}</pre>
                    </>
                  )}
                </div>
              ))}
            </div>
          )}
        </Card>
        <Card title="App output">
          <p className="muted">
            {view.output_retention_hours === 0 ? "Off. Failure reports carry the reason and phase but none of your app's own output." : `Kept for ${view.output_retention_hours} hours, then deleted.`} Change this in the app's settings.
          </p>
        </Card>
      </div>
    </div>
  );
}
