// The Benchmarks tab (mockup 02b): per-engine rows from the published report, each with its run
// id and method link, and the raw report.json. Public, like the samples.
import type { RealtimeDetail } from "../../api/realtimeSchemas";
import { Ph } from "../../components/realtime/ModelParts";
import { Card } from "../../components/ui";
import { formatUsd } from "../../lib/modelapi";

interface BenchRow {
  readonly engine: string;
  readonly p50_ms?: number;
  readonly p95_ms?: number;
  readonly sessions_at_slo?: number;
  readonly cost_per_min_micros?: number;
  readonly run_id?: string;
  readonly method_url?: string;
}

const https = (url: unknown): string | null => (typeof url === "string" && /^https:\/\//.test(url) ? url : null);
const n = (v: unknown): number | undefined => (typeof v === "number" && Number.isFinite(v) ? v : undefined);

function readBench(data: unknown): { rows: BenchRow[]; slo: number | undefined; illustrative: boolean } {
  const rec = typeof data === "object" && data !== null ? (data as Record<string, unknown>) : {};
  const rows = Array.isArray(rec.rows)
    ? rec.rows.flatMap((r): BenchRow[] => {
        if (typeof r !== "object" || r === null || typeof (r as BenchRow).engine !== "string") return [];
        const x = r as Record<string, unknown>;
        return [{ engine: String(x.engine), p50_ms: n(x.p50_ms), p95_ms: n(x.p95_ms), sessions_at_slo: n(x.sessions_at_slo), cost_per_min_micros: n(x.cost_per_min_micros), run_id: typeof x.run_id === "string" ? x.run_id : undefined, method_url: https(x.method_url) ?? undefined }];
      })
    : [];
  return { rows, slo: n(rec.slo_ms), illustrative: rec.illustrative === true };
}

export function Benchmarks({ detail }: { detail: RealtimeDetail }) {
  const { rows, slo, illustrative } = readBench(detail.benchmark?.data);
  const report = https(detail.benchmark?.report);
  return (
    <div className="stack">
      <Card
        title="Ours against open engines"
        note={
          <>
            {slo !== undefined && <>SLO: first audio under {slo} ms · </>}
            {report ? (
              <a className="pg-link" href={report} target="_blank" rel="noreferrer">
                raw report.json
              </a>
            ) : (
              "no report published yet"
            )}
            {detail.benchmark?.sha256 && <span className="mono faint"> · sha256 {detail.benchmark.sha256.slice(0, 12)}…</span>}
          </>
        }
        flush
      >
        {rows.length === 0 ? (
          <p className="muted" style={{ padding: "12px 18px" }}>
            This revision has no published benchmark yet. Benchmarks are measured on the platform and published with their method and raw data.
          </p>
        ) : (
          <div className="table-wrap">
            <table className="data" data-testid="benchmarks">
              <thead>
                <tr>
                  <th>Engine</th>
                  <th className="num">First audio p50</th>
                  <th className="num">p95</th>
                  <th className="num">Sessions at SLO</th>
                  <th className="num">Cost / min</th>
                  <th>Run</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((r) => (
                  <tr key={`${r.engine}-${r.run_id ?? ""}`}>
                    <td>{r.engine}</td>
                    <td className="num">
                      <Ph on={illustrative}>{r.p50_ms !== undefined ? `${Math.round(r.p50_ms)} ms` : "—"}</Ph>
                    </td>
                    <td className="num">
                      <Ph on={illustrative}>{r.p95_ms !== undefined ? `${Math.round(r.p95_ms)} ms` : "—"}</Ph>
                    </td>
                    <td className="num">
                      <Ph on={illustrative}>{r.sessions_at_slo ?? "—"}</Ph>
                    </td>
                    <td className="num">
                      <Ph on={illustrative}>{r.cost_per_min_micros !== undefined ? formatUsd(r.cost_per_min_micros) : "—"}</Ph>
                    </td>
                    <td>
                      <span className="mono">{r.run_id ?? "—"}</span>
                      {r.method_url && (
                        <>
                          {" · "}
                          <a className="pg-link" href={r.method_url} target="_blank" rel="noreferrer">
                            method
                          </a>
                        </>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
      {illustrative && <p className="pg-mini">Dashed figures are placeholders until the measured run is published.</p>}
    </div>
  );
}
