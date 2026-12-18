// Pieces of a realtime model page (Plan 39 R5, mockups 02a-02c): header with badges and the
// status line, samples, conformance, licence, price and the dedicated break-even calculator.
import { useMemo, useRef, useState, type ReactNode } from "react";
import { Link, NavLink } from "react-router";
import type { RealtimeDetail, RealtimeEntry } from "../../api/realtimeSchemas";
import { availability, breakEven, licenceView, microsPerMinute, perMinuteLabel, pinnedRef } from "../../lib/realtime/catalog";
import { formatUsd } from "../../lib/modelapi";
import { Icon } from "../Icon";
import { Badge, Card } from "../ui";

/** Placeholder marking (design-language rule 3): until R7 measures a figure it is dashed. */
export function Ph({ on, children }: { on: boolean | undefined; children: ReactNode }) {
  return on ? <span className="ph">{children}</span> : <>{children}</>;
}

export function Temp({ model }: { model: RealtimeEntry }) {
  const a = availability(model);
  return (
    <span className="pg-temp" data-temp={a.temp === "soon" ? "cold" : a.temp}>
      <i />
      {a.label}
    </span>
  );
}

export function StatusLine({ model }: { model: RealtimeEntry }) {
  const parts = (model.status_line || "").split(" · ").filter((p) => p !== "");
  if (parts.length === 0) return null;
  return (
    <div className="pg-status-line">
      {parts.map((p, i) => (
        <span key={p}>{i === 0 ? <b>{p}</b> : p}</span>
      ))}
    </div>
  );
}

export type ModelTab = "overview" | "playground" | "api" | "benchmarks";

export function ModelHeader({ model, base, eyebrow, actions, tabs = true }: { model: RealtimeEntry; base: string; eyebrow: ReactNode; actions: ReactNode; tabs?: boolean }) {
  const lic = licenceView(model.license_class, model.playground_allowed);
  const items: { id: ModelTab; label: string }[] = [
    { id: "overview", label: "Overview" },
    { id: "playground", label: "Playground" },
    { id: "api", label: "API" },
    { id: "benchmarks", label: "Benchmarks" },
  ];
  return (
    <>
      <header className="page-head">
        <div>
          <div className="eyebrow">{eyebrow}</div>
          <h1 className="page-title" style={{ display: "flex", alignItems: "center", gap: 14, flexWrap: "wrap" }}>
            {model.name}
            <Badge state={model.test_mode ? "test" : model.status} label={model.test_mode ? "Test" : model.serving_tier === "tuned" ? "Tuned" : "Preview"} tone={model.test_mode ? "warn" : "info"} />
            {!model.test_mode && <Badge state={lic.cls} label={lic.label} tone={lic.tone} />}
            <Temp model={model} />
          </h1>
          <p className="page-sub">{model.tagline}</p>
          <StatusLine model={model} />
        </div>
        <div className="head-actions">{actions}</div>
      </header>
      {tabs && (
        <nav className="tabs" aria-label="Model sections">
          {items.map((t) => (
            <NavLink key={t.id} to={t.id === "overview" ? base : `${base}/${t.id}`} end className={({ isActive }) => `tab${isActive ? " active" : ""}`}>
              {t.label}
              {t.id === "api" && !lic.api && (
                <>
                  {" "}
                  <Icon name="lock" size={12} />
                </>
              )}
            </NavLink>
          ))}
        </nav>
      )}
    </>
  );
}

function bars(seed: string, n: number): number[] {
  let h = 2166136261;
  for (const c of seed) h = Math.imul(h ^ c.charCodeAt(0), 16777619);
  return Array.from({ length: n }, () => {
    h = Math.imul(h ^ (h >>> 13), 1274126177);
    return 20 + ((h >>> 0) % 80);
  });
}

/** Recorded samples play without sign-in (adopted access tiers). */
export function Samples({ model }: { model: RealtimeEntry }) {
  const [playing, setPlaying] = useState<string | null>(null);
  const audio = useRef<HTMLAudioElement | null>(null);
  const toggle = (url: string) => {
    if (playing === url) {
      audio.current?.pause();
      setPlaying(null);
      return;
    }
    audio.current?.pause();
    const a = new Audio(url);
    a.onended = () => setPlaying(null);
    a.onerror = () => setPlaying(null);
    void a.play().catch(() => setPlaying(null));
    audio.current = a;
    setPlaying(url);
  };
  return (
    <Card title="Listen first" note="recorded during qualification runs · no sign-in needed">
      {model.samples.length === 0 ? (
        <p className="muted">No recorded samples yet. They are added after the model's qualification run.</p>
      ) : (
        <div className="pg-samples">
          {model.samples.map((s) => (
            <div className="pg-sample" key={s.url}>
              <button className="pg-play" type="button" aria-label={playing === s.url ? `Pause ${s.label}` : `Play ${s.label}`} onClick={() => toggle(s.url)}>
                <Icon name={playing === s.url ? "stop" : "play"} size={15} />
              </button>
              <div className="pg-sample-body">
                <span className="pg-sample-title">{s.label}</span>
                <div className="bars" aria-hidden="true">
                  {bars(s.url, 90).map((v, i) => (
                    <i key={i} className={i % 17 < 5 ? "user" : undefined} style={{ height: `${v}%` }} />
                  ))}
                </div>
              </div>
              <span className="pg-mini num">
                {s.duration_s !== undefined && `${Math.floor(s.duration_s / 60)}:${String(Math.round(s.duration_s % 60)).padStart(2, "0")}`}
                {s.median_first_audio_ms !== undefined && (
                  <>
                    {" "}
                    · first audio <b style={{ color: "var(--good)" }}>{Math.round(s.median_first_audio_ms)} ms</b> median
                  </>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
    </Card>
  );
}

interface Row {
  readonly feature: string;
  readonly status: string;
  readonly note?: string;
}

/**
 * Conformance rows. The suite's report (sema-bench realtime conformance, as R2 publishes it) is an
 * array with one object per model: each feature maps to {declared, verified}. A {rows: [...]}
 * object of {feature, status, note} is read too.
 */
export function rowsOf(data: unknown): Row[] | null {
  if (Array.isArray(data)) {
    const out = data.flatMap((model): Row[] =>
      typeof model === "object" && model !== null
        ? Object.entries(model as Record<string, unknown>).flatMap(([feature, v]): Row[] => {
            if (typeof v !== "object" || v === null || !("verified" in v)) return [];
            const r = v as { declared?: unknown; verified?: unknown };
            return [{ feature, status: String(r.verified ?? ""), note: r.declared === undefined ? undefined : `declared ${JSON.stringify(r.declared)}` }];
          })
        : [],
    );
    return out.length > 0 ? out : null;
  }
  const rows = typeof data === "object" && data !== null ? (data as { rows?: unknown }).rows : null;
  if (!Array.isArray(rows)) return null;
  return rows.flatMap((r) => (typeof r === "object" && r !== null && typeof (r as Row).feature === "string" ? [{ feature: (r as Row).feature, status: String((r as Row).status ?? ""), note: typeof (r as Row).note === "string" ? (r as Row).note : undefined }] : []));
}

const safeLink = (url: string | undefined): string | null => (url && /^https:\/\//.test(url) ? url : null);

export function Conformance({ detail }: { detail: RealtimeDetail }) {
  const rows = rowsOf(detail.conformance?.data);
  const report = safeLink(detail.conformance?.report);
  return (
    <Card
      title="What works (conformance)"
      note={
        <>
          OpenAI Realtime subset
          {report && (
            <>
              {" · "}
              <a className="pg-link" href={report} target="_blank" rel="noreferrer">
                raw results
              </a>
            </>
          )}
        </>
      }
      flush
    >
      {rows === null || rows.length === 0 ? (
        <p className="muted" style={{ padding: "12px 18px" }}>
          The conformance suite has not been published for this revision yet.
        </p>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>Feature</th>
                <th>Status</th>
                <th>Notes</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={r.feature}>
                  <td>{r.feature}</td>
                  <td>
                    {r.status === "supported" ? (
                      <span className="pg-yes">
                        <Icon name="check" size={14} />
                        Supported
                      </span>
                    ) : r.status === "unsupported" ? (
                      <span className="pg-no">
                        <Icon name="x" size={14} />
                        Not supported
                      </span>
                    ) : (
                      <span className="pg-part">
                        <Icon name="alert" size={14} />
                        Verify
                      </span>
                    )}
                  </td>
                  <td className="muted">{r.note ?? ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}

export function LicenceCard({ detail }: { detail: RealtimeDetail }) {
  const lic = licenceView(detail.licence?.class ?? detail.license_class, detail.licence?.playground_allowed ?? detail.playground_allowed);
  const url = safeLink(detail.licence?.url);
  const conditions = detail.licence?.conditions ?? detail.licence_conditions;
  return (
    <Card
      title="Licence and notices"
      note={
        <>
          licence class <span className="mono">{lic.cls}</span>
        </>
      }
    >
      <dl className="facts">
        <dt>Licence</dt>
        <dd>
          <span className="mono">{detail.licence?.id ?? "not recorded"}</span>
          {url && (
            <>
              {" · "}
              <a className="pg-link" href={url} target="_blank" rel="noreferrer">
                licence text
              </a>
            </>
          )}
        </dd>
        <dt>You may</dt>
        <dd>
          {lic.api
            ? lic.cls === "commercial_conditions"
              ? "Use it commercially through the API and deploy a dedicated copy, with the conditions below. They pass through to your customer terms."
              : "Use it in commercial products through the API, and deploy a dedicated copy."
            : (lic.reason ?? "")}
        </dd>
        {conditions?.attribution && (
          <>
            <dt>Attribution</dt>
            <dd>{conditions.attribution}</dd>
          </>
        )}
        {(conditions?.restrictions.length ?? 0) > 0 && (
          <>
            <dt>Restrictions</dt>
            <dd>
              <ul style={{ margin: 0, paddingLeft: 18 }}>
                {conditions?.restrictions.map((r) => <li key={r}>{r}</li>)}
              </ul>
            </dd>
          </>
        )}
        {(conditions?.caps.length ?? 0) > 0 && (
          <>
            <dt>Caps</dt>
            <dd>
              <ul style={{ margin: 0, paddingLeft: 18 }}>
                {conditions?.caps.map((c) => <li key={c}>{c}</li>)}
              </ul>
            </dd>
          </>
        )}
        {lic.cls === "commercial_conditions" && !conditions?.attribution && (
          <>
            <dt>Conditions</dt>
            <dd className="muted">The attribution and restrictions for this licence family are not published yet.</dd>
          </>
        )}
        <dt>Preview means</dt>
        <dd>Runs the lab's model on a stock open engine. No SLA. May be withdrawn with 30 days' notice; a tuned Semafore engine can replace it behind the same name.</dd>
        <dt>Revisions</dt>
        <dd>
          <span className="mono">{detail.id}</span> follows the newest revision. Pin <span className="mono">{pinnedRef(detail)}</span> to keep this one; pins get 90 days' notice before they retire.
        </dd>
        <dt>Prices</dt>
        <dd>30 days' notice before any increase.</dd>
      </dl>
    </Card>
  );
}

export function PriceKpi({ model }: { model: RealtimeEntry }) {
  const perMin = microsPerMinute(model);
  return (
    <div className="card kpi">
      <div className="kpi-label">
        Price {model.price?.illustrative && <span className="ph-tag">placeholder</span>}
      </div>
      <div className="kpi-value num">
        <Ph on={model.price?.illustrative}>{model.test_mode ? "Free" : perMinuteLabel(perMin).replace("/min", "")}</Ph>
        <small>{model.test_mode ? "test model" : "per connected minute"}</small>
      </div>
      <div className="kpi-foot">Billed per second from the model's first event. Queueing, warm-up and failed setup are free. Silence is billed at the full rate.</div>
    </div>
  );
}

/** Break-even: per-minute billing against dedicated replicas (02a, 07f). */
export function BreakEvenCard({ model, deployTo, minutes: initial = 40_000 }: { model: RealtimeEntry; deployTo: string | null; minutes?: number }) {
  const [minutes, setMinutes] = useState(initial);
  const perMin = microsPerMinute(model);
  const lic = licenceView(model.license_class, model.playground_allowed);
  const d = model.dedicated;
  const r = useMemo(
    () => (perMin !== null && d ? breakEven({ minutesPerMonth: minutes, peakConcurrent: Math.max(1, Math.ceil(minutes / (30 * 8 * 60))), perMinuteMicros: perMin, replicaMicrosPerHour: d.replica_price_micros_per_hour, sessionsPerReplica: d.sessions_per_replica_at_slo }) : null),
    [minutes, perMin, d],
  );
  if (!lic.dedicated || !d || perMin === null || r === null) {
    return (
      <Card title="Deploy a dedicated copy" note="your own replicas, your app name">
        <p className="muted">{!lic.dedicated ? `Not available: ${lic.reason ?? "the licence does not allow it."}` : "Dedicated pricing is published after the model's capacity benchmark."}</p>
      </Card>
    );
  }
  const ill = model.price?.illustrative;
  const max = Math.max(r.breakEvenMinutes * 2, 200_000);
  const x = (m: number) => Math.min(300, (m / max) * 300);
  const yShared = (m: number) => 92 - Math.min(86, ((m * perMin) / (r.dedicatedMicros * 2)) * 86);
  const yDed = 92 - Math.min(86, (r.dedicatedMicros / (r.dedicatedMicros * 2)) * 86);
  return (
    <Card title="Deploy a dedicated copy" note="your own replicas, your app name">
      <div className="pg-calc">
        <p className="pg-mini">
          Copies this revision into your org as an app. You call it with <span className="mono">model=&lt;your-app-name&gt;</span> and pay per replica-second instead of per minute.
        </p>
        <label className="pg-slider">
          <span className="pg-spread">
            <span>Your talk time per month</span>
            <span className="num">{minutes.toLocaleString()} min</span>
          </span>
          <input className="pg-range" type="range" min={1_000} max={max} step={1_000} value={minutes} onChange={(e) => setMinutes(Number(e.target.value))} aria-label="Talk time per month" />
        </label>
        <div className="pg-breakeven">
          <svg viewBox="0 0 300 96" preserveAspectRatio="none" role="img" aria-label="Break-even chart">
            <line x1="0" y1={yDed} x2="300" y2={yDed} stroke="var(--series-2)" strokeWidth="2" />
            <line x1="0" y1="92" x2="300" y2={yShared(max)} stroke="var(--series-1)" strokeWidth="2" />
            <line x1={x(r.breakEvenMinutes)} y1="0" x2={x(r.breakEvenMinutes)} y2="96" stroke="var(--border-strong)" strokeDasharray="3 3" />
            <line x1={x(minutes)} y1="0" x2={x(minutes)} y2="96" stroke="var(--brand)" strokeWidth="1.5" />
          </svg>
        </div>
        <div className="pg-legend">
          <span>
            <i style={{ background: "var(--series-1)" }} />
            Per minute (<Ph on={ill}>{perMinuteLabel(perMin)}</Ph>)
          </span>
          <span>
            <i style={{ background: "var(--series-2)" }} />
            Dedicated, {r.replicas} replica{r.replicas > 1 ? "s" : ""} ({d.gpu_set}, <Ph on={ill}>{formatUsd(d.replica_price_micros_per_hour)}/h</Ph>)
          </span>
        </div>
        <dl className="facts" style={{ fontSize: 13 }}>
          <dt>Per minute</dt>
          <dd className="num">
            <Ph on={ill}>{formatUsd(r.sharedMicros)}</Ph> / month
          </dd>
          <dt>Dedicated</dt>
          <dd className="num">
            <Ph on={ill}>{formatUsd(r.dedicatedMicros)}</Ph> / month always on · fits ~<Ph on={ill}>{d.sessions_per_replica_at_slo * r.replicas}</Ph> concurrent sessions
          </dd>
          <dt>Break-even</dt>
          <dd className="num">
            about <Ph on={ill}>{r.breakEvenMinutes.toLocaleString()}</Ph> min/month per replica
          </dd>
        </dl>
        <div className="notice" data-tone={r.cheaper === "dedicated" ? undefined : "info"}>
          <Icon name="info" />
          <div>
            At this volume <strong>{r.cheaper === "dedicated" ? "dedicated is cheaper" : r.cheaper === "even" ? "both cost the same" : "per-minute is cheaper"}</strong>. Dedicated pays off past break-even, for steady load, or when you need it warm and reserved.
          </div>
        </div>
        {deployTo && (
          <Link className="btn" to={deployTo}>
            <Icon name="rocket" size={15} />
            Deploy dedicated…
          </Link>
        )}
      </div>
    </Card>
  );
}
