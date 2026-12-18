// The API tab (mockup 02c, 07d): the access checklist (the funnel in miniature), code pinned to
// the revision, the revisions table, and the wait for the first API session.
import { useEffect } from "react";
import { Link } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { seg } from "../../api/client";
import { client } from "../../api/runtime";
import { billingCharges } from "../../api/schemas";
import type { RealtimeBilling, RealtimeDetail } from "../../api/realtimeSchemas";
import { Icon } from "../../components/Icon";
import { Card } from "../../components/ui";
import { licenceView, pinnedRef } from "../../lib/realtime/catalog";
import { funnel } from "../../lib/realtime/funnel";
import { realtimeSnippet } from "../../lib/realtime/snippets";

/**
 * The first API session: the billing read's first_api_session_at (any model) when the API sends
 * it; otherwise a charge for this model made with a named key (the playground's have no key).
 */
function useFirstApiSession(orgId: string, model: string, enabled: boolean, serverSignal: boolean): boolean {
  const charges = useQuery({
    queryKey: ["rt-charges", orgId],
    enabled,
    refetchInterval: 15_000,
    queryFn: ({ signal }) => client.get(`/v1/orgs/${seg(orgId)}/billing/charges`, billingCharges, signal),
  });
  const seen = serverSignal || (charges.data?.charges ?? []).some((c) => c.key_name !== undefined && c.key_name !== "" && c.model !== undefined && c.model.split("@")[0] === model);
  useEffect(() => {
    if (seen) funnel("first_api_session", orgId, model);
  }, [seen, orgId, model]);
  return seen;
}

export function ModelApi({ detail, orgId, billing, onGetCode, onCreateKey, keyReason }: { detail: RealtimeDetail; orgId: string | null; billing: RealtimeBilling | undefined; onGetCode: () => void; onCreateKey: () => void; keyReason: string | null }) {
  const lic = licenceView(detail.license_class, detail.playground_allowed);
  const serverSignal = billing?.first_api_session_at != null;
  const firstSession = useFirstApiSession(orgId ?? "", detail.id, orgId !== null && lic.api && !serverSignal, serverSignal);
  const paying = billing?.regime === "paying";
  const steps: { what: string; small: string; state: "done" | "now" | "" }[] = [
    { what: "Talk in the playground", small: "free credit works here", state: orgId ? "done" : "now" },
    { what: "Add credit", small: "the first paid top-up opens live keys and 60-minute sessions", state: paying ? "done" : orgId ? "now" : "" },
    { what: "Create an API key", small: "scope models:invoke", state: paying ? "now" : "" },
    { what: "Run your code", small: firstSession ? "First API session received" : "Waiting for your first API session…", state: firstSession ? "done" : "" },
  ];
  return (
    <div className="grid cols-2">
      <div className="stack">
        {!lic.api ? (
          <Card title="API access" note={lic.refusalCode ?? ""}>
            <div className="notice" data-tone="warn">
              <Icon name="lock" />
              <div>
                <strong>{lic.label}.</strong> {lic.reason} An API session is refused with <span className="mono">403 {lic.refusalCode}</span>, even on a paid account.
              </div>
            </div>
          </Card>
        ) : (
          <Card title="Code" note={`pinned to ${pinnedRef(detail)}`}>
            <pre className="pg-code">{realtimeSnippet("server", { model: pinnedRef(detail), alias: detail.id, preset: {}, test: detail.test_mode })}</pre>
            <div className="pg-row" style={{ marginTop: 12 }}>
              <button className="btn" type="button" onClick={onGetCode}>
                <Icon name="code" size={14} />
                All languages
              </button>
              <button className="btn btn-primary" type="button" disabled={keyReason !== null || orgId === null} title={keyReason ?? ""} onClick={onCreateKey}>
                <Icon name="plus" size={14} />
                Create API key
              </button>
            </div>
          </Card>
        )}
        <Card title="Revisions" note="the alias follows the newest; pins get 90 days' notice" flush>
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>Revision</th>
                  <th>State</th>
                  <th>Engine</th>
                  <th>Retires</th>
                </tr>
              </thead>
              <tbody>
                {detail.revisions.map((r) => (
                  <tr key={r.id}>
                    <td className="mono">
                      {detail.id}@{r.id}
                    </td>
                    <td>{r.state}</td>
                    <td>{[r.engine, r.engine_version].filter(Boolean).join(" ") || "—"}</td>
                    <td>{r.retires_at ? new Date(r.retires_at).toISOString().slice(0, 10) : "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      </div>
      <div className="stack">
        <Card title="Your access" note={billing?.regime ?? ""}>
          <ul className="pg-checklist" data-testid="access-checklist">
            {steps.map((s, i) => (
              <li key={s.what} data-s={s.state}>
                <span className="n">{s.state === "done" ? <Icon name="check" size={13} /> : i + 1}</span>
                <span className="what">
                  {s.what}
                  <small>{s.small}</small>
                </span>
                <span />
              </li>
            ))}
          </ul>
          {orgId !== null && !paying && (
            <Link className="btn btn-primary" to={`/${orgId}/billing`} style={{ marginTop: 12 }}>
              Add credit
            </Link>
          )}
          {orgId !== null && (
            <p className="pg-mini" style={{ marginTop: 12 }}>
              Want to build before paying? <Link className="pg-link" to={`/${orgId}/test-mode`}>Use a free test key</Link> with the semafore/* test models.
            </p>
          )}
        </Card>
      </div>
    </div>
  );
}
