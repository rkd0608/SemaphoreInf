import { useMemo, useState } from "react";
import { useAudit } from "../api/hooks";
import { Pager, usePaged } from "../components/pager";
import { useOrg } from "../components/Shell";
import { AdminsOnly, Badge, Card, Empty, Freshness, LoadError, PageHead, Segmented, SkeletonRows } from "../components/ui";
import { can } from "../lib/permissions";
import { succeeded } from "../lib/status";
import { formatUtc, relativeTime, shortId, titleCase } from "../lib/format";

const RESULTS = [
  { id: "all", label: "All" },
  { id: "ok", label: "Succeeded" },
  { id: "other", label: "Refused or failed" },
] as const;

export function Audit() {
  const { org } = useOrg();
  const allowed = can(org.role, "manage");
  const audit = useAudit(org.id, allowed);
  const [result, setResult] = useState<(typeof RESULTS)[number]["id"]>("all");
  const [text, setText] = useState("");
  const shown = useMemo(() => {
    const needle = text.trim().toLowerCase();
    return (audit.data ?? []).filter(
      (e) => (result === "all" || (result === "ok") === succeeded(e.result)) && (needle === "" || `${e.action} ${e.target} ${e.actor_id}`.toLowerCase().includes(needle)),
    );
  }, [audit.data, result, text]);
  const paged = usePaged(shown, `${result}|${text}`);

  return (
    <>
      <PageHead
        eyebrow={org.name}
        title="Audit log"
        sub="A record of changes made through the console, the CLI and API keys. The 100 most recent events are shown."
        actions={
          <>
            <Freshness updatedAt={audit.dataUpdatedAt} failing={audit.isError} />
            <Segmented label="Result" value={result} options={RESULTS} onChange={setResult} />
            <input className="input" type="search" placeholder="Filter by action, target or actor" aria-label="Filter events" value={text} onChange={(e) => setText(e.target.value)} style={{ width: 260 }} />
          </>
        }
      />
      {!allowed ? (
        <AdminsOnly what="The audit log" role={org.role} />
      ) : (
      <Card flush>
        {audit.isPending ? (
          <SkeletonRows rows={6} />
        ) : audit.isError && audit.data === undefined ? (
          <div className="card-body">
            <LoadError error={audit.error} retry={() => void audit.refetch()} />
          </div>
        ) : shown.length === 0 ? (
          <Empty title={(audit.data ?? []).length === 0 ? "Nothing recorded yet" : "No event matches"} />
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>When</th>
                  <th>Actor</th>
                  <th>Action</th>
                  <th>Target</th>
                  <th>Result</th>
                  <th>Request</th>
                </tr>
              </thead>
              <tbody>
                {paged.rows.map((e) => (
                  <tr key={e.id}>
                    <td title={formatUtc(e.created_at)} style={{ whiteSpace: "nowrap" }}>
                      {relativeTime(e.created_at)}
                    </td>
                    <td>
                      <span title={e.actor_id}>{shortId(e.actor_id)}</span>
                      <span className="cell-sub">{titleCase(e.actor_kind)}</span>
                    </td>
                    <td className="mono">{e.action}</td>
                    <td className="muted" title={e.target}>
                      {shortId(e.target)}
                    </td>
                    <td>
                      <Badge state={e.result} tone={succeeded(e.result) ? "good" : "bad"} label={titleCase(e.result)} />
                    </td>
                    <td className="mono faint">{e.request_id ?? "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {shown.length > 0 && <Pager paged={paged} noun="events" />}
      </Card>
      )}
    </>
  );
}
