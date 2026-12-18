// The playground session's panels (mockup 03): meter bar, step line, transcript, raw event log,
// controls generated from the control schema, and the limits card.
import { useMemo, useState, type ReactNode } from "react";
import type { Control, ControlSchema } from "../../api/realtimeSchemas";
import { editable, unsupported, visible, type ControlValues } from "../../lib/realtime/controls";
import { formatUsd } from "../../lib/modelapi";
import type { MeterView } from "../../lib/realtime/meter";
import { clock, type LoggedEvent, type Phase, type SessionState } from "../../lib/realtime/session";
import { Icon } from "../Icon";
import { Ph } from "./ModelParts";

export type Host = "catalog" | "app" | "test";

const STATE_COPY: Readonly<Record<Phase, string>> = {
  ready: "Ready",
  mic_blocked: "Microphone blocked",
  checking: "Credit check",
  queued: "Queued",
  warming: "Starting the model",
  connecting: "Connecting",
  live: "Live",
  ended: "Ended",
  refused: "Not started",
};

const DOT: Readonly<Record<Phase, string>> = { ready: "ready", mic_blocked: "error", checking: "connecting", queued: "queued", warming: "warming", connecting: "connecting", live: "live", ended: "ended", refused: "error" };

export interface MeterBarProps {
  readonly host: Host;
  readonly state: SessionState;
  readonly connectedS: number;
  readonly view: MeterView;
  readonly perMinuteMicros: number | null;
  readonly illustrative?: boolean;
  readonly regime: "strict" | "paying" | undefined;
  readonly floorMicros: number;
  readonly rttMs: number | null;
  readonly lastLatency: number | null;
  readonly medianLatency: number | null;
  readonly replica?: { readonly label: string; readonly microsPerHour: number | null };
  readonly onEnd: () => void;
}

export function MeterBar(p: MeterBarProps) {
  const { state } = p;
  const live = state.phase === "live";
  const low = live && p.view.secondsLeft !== null && p.view.secondsLeft <= 60;
  const sub =
    state.phase === "live"
      ? `${state.transport === "websocket" ? "WebSocket" : "WebRTC"}${state.goingAway ? ` · ${state.goingAway.reason}` : ""}`
      : state.phase === "ended"
        ? `${state.ended?.reason ?? ""}${state.ended?.code ? ` · ${state.ended.code}` : ""}`
        : state.phase === "refused"
          ? (state.refusal?.code ?? "")
          : ["checking", "queued", "warming", "connecting"].includes(state.phase)
            ? "free · the clock has not started"
            : "Billing starts when the model answers";
  const cap = state.maxSessionSeconds;
  const credit = p.view.creditLeftMicros;
  return (
    <div className="pg-meterbar" role="status" aria-live="polite" data-testid="meter">
      <div className="pg-state" data-state={low ? "live" : DOT[state.phase]}>
        <span className="pg-state-dot" />
        <span>
          <span className="pg-state-name">{low ? "Live · ending soon" : STATE_COPY[state.phase]}</span>
          <br />
          <span className="pg-state-sub">{sub}</span>
        </span>
      </div>
      <div>
        <span className="lbl">Connected</span>
        <span className="val num" data-testid="meter-time">
          {clock(p.connectedS)}
          {cap !== null && <small>/ {clock(cap)}</small>}
        </span>
        <span className="sub">{p.host === "app" ? "app spec session cap" : p.host === "test" ? "test session" : p.regime === "paying" ? "API session cap" : "playground session cap"}</span>
      </div>
      {p.host === "app" ? (
        <div>
          <span className="lbl">Replica</span>
          <span className="val num">{p.replica?.microsPerHour != null ? formatUsd(p.replica.microsPerHour) : "—"}<small>/h</small></span>
          <span className="sub">{p.replica?.label ?? "billed to your app"}</span>
        </div>
      ) : (
        <div>
          <span className="lbl">{p.host === "test" ? "Cost (test)" : "Cost so far"}</span>
          <span className="val num" data-testid="meter-cost">
            <Ph on={p.illustrative}>{formatUsd(p.view.costMicros)}</Ph>
          </span>
          <span className="sub">{p.host === "test" ? "test models are free" : p.perMinuteMicros === null ? "not priced" : `at ${formatUsd(p.perMinuteMicros)}/min · per second`}</span>
        </div>
      )}
      {p.host === "app" ? (
        <div>
          <span className="lbl">This session</span>
          <span className="val num">$0<small>per minute</small></span>
          <span className="sub">sessions on your own app aren't charged</span>
        </div>
      ) : (
        <div>
          <span className="lbl">Credit left</span>
          <span className="val num" data-testid="meter-credit" style={low && p.view.stopsBy === "credit" ? { color: "var(--warn)" } : undefined}>
            {credit === null ? "—" : formatUsd(credit)}
          </span>
          {p.view.creditRatio !== null && (
            <div className="meter" data-level={p.view.creditRatio < 0.1 ? "high" : ""}>
              <span style={{ width: `${Math.round(p.view.creditRatio * 100)}%` }} />
              {p.regime === "strict" && <span className="cut" style={{ left: 0 }} title="Cut-off at $0.00" />}
            </div>
          )}
          <span className="sub">{p.regime === "strict" ? "session stops at $0.00" : p.regime === "paying" ? `may go to ${formatUsd(p.floorMicros)}, then stops` : "estimated in this browser"}</span>
        </div>
      )}
      <div>
        <span className="lbl">First audio</span>
        <span className="val num" data-testid="meter-latency">
          {p.lastLatency === null ? "—" : Math.round(p.lastLatency)}
          <small>ms</small>
        </span>
        <span className="sub">{p.medianLatency === null ? "per turn, from semafore.latency" : `last turn · median ${Math.round(p.medianLatency)} ms`}</span>
      </div>
      <div>
        <span className="lbl">Network RTT</span>
        <span className="val num">
          {p.rttMs === null ? "—" : Math.round(p.rttMs)}
          <small>ms</small>
        </span>
        <span className="sub">{state.transport === "websocket" ? "WebRTC only" : "your browser ↔ Semafore"}</span>
      </div>
      <div className="pg-end">
        {["checking", "queued", "warming", "connecting", "live"].includes(state.phase) ? (
          <button className="btn btn-danger" type="button" onClick={p.onEnd}>
            <Icon name="x" size={14} />
            {live ? "End" : "Cancel"}
          </button>
        ) : (
          <span className="pg-mini">{state.phase === "ended" ? "Ended" : "Not started"}</span>
        )}
      </div>
    </div>
  );
}

const STEPS = ["Credit check", "Queue", "Start model", "Connect", "Live", "Ended"];
const STEP_OF: Readonly<Record<Phase, number>> = { ready: -1, mic_blocked: -1, checking: 0, queued: 1, warming: 2, connecting: 3, live: 4, ended: 5, refused: 0 };

export function Steps({ phase }: { phase: Phase }) {
  const at = STEP_OF[phase];
  return (
    <ol className="pg-steps" aria-label="Session progress">
      {STEPS.map((s, i) => {
        const st = i < at || (phase === "ended" && i === at) ? "done" : i === at ? "now" : "";
        return (
          <li key={s} data-s={st}>
            <i />
            {s}
            {i >= 1 && i <= 3 && <span className="free"> free</span>}
          </li>
        );
      })}
    </ol>
  );
}

export function Transcript({ state, who }: { state: SessionState; who: string }) {
  const turns = state.turns;
  return (
    <section className="card">
      <header className="card-head">
        <h2 className="card-title">Transcript</h2>
        <span className="card-note">from the model's transcript events</span>
      </header>
      {turns.length === 0 ? (
        <div className="empty" style={{ padding: "30px 18px" }}>
          <p>What you and the model say appears here, turn by turn, with each turn's first-audio latency.</p>
        </div>
      ) : (
        <div className="pg-transcript" data-testid="transcript">
          {turns.map((t) =>
            t.role === "system" ? (
              <div key={t.id} className="pg-sysline" data-tone={t.tone}>
                {t.text}
              </div>
            ) : (
              <div key={t.id} className="pg-turn" data-role={t.role} data-cut={t.cut ? "true" : undefined} data-live={!t.done ? "true" : undefined}>
                <span className="who">
                  {t.role === "user" ? "You" : who}{" "}
                  {t.firstAudioMs !== undefined && (
                    <span className="lat">
                      first audio <b>{Math.round(t.firstAudioMs)} ms</b>
                    </span>
                  )}
                </span>
                <div className="bubble">{t.text}</div>
              </div>
            ),
          )}
          {state.phase === "ended" && state.ended && <div className="pg-sysline">Session ended · {state.ended.reason}</div>}
        </div>
      )}
    </section>
  );
}

type Filter = "all" | "out" | "in" | "sem" | "errors";
const FILTERS: readonly { id: Filter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "out", label: "Client →" },
  { id: "in", label: "Server ←" },
  { id: "sem", label: "semafore.*" },
  { id: "errors", label: "Errors" },
];

const stamp = (t: number): string => `${String(Math.floor(t / 60_000)).padStart(2, "0")}:${((t % 60_000) / 1000).toFixed(3).padStart(6, "0")}`;

export function EventLog({ state }: { state: SessionState }) {
  const [filter, setFilter] = useState<Filter>("all");
  const [hideAudio, setHideAudio] = useState(true);
  const [open, setOpen] = useState<number | null>(null);
  const shown = useMemo(
    () =>
      state.events.filter((e: LoggedEvent) => {
        if (hideAudio && /audio(_transcript)?\.delta$/.test(e.type)) return false;
        if (filter === "out") return e.dir === "out";
        if (filter === "in") return e.dir === "in";
        if (filter === "sem") return e.type.startsWith("semafore.");
        if (filter === "errors") return e.tone === "bad";
        return true;
      }),
    [state.events, filter, hideAudio],
  );
  return (
    <section className="card">
      <header className="card-head">
        <h2 className="card-title">Events</h2>
        <span className="card-note">
          {state.events.length}
          {state.droppedEvents > 0 && ` (+${state.droppedEvents} older)`} · raw JSON on click
        </span>
      </header>
      <div className="pg-filter" role="group" aria-label="Event filter">
        {FILTERS.map((f) => (
          <button key={f.id} type="button" aria-pressed={filter === f.id} onClick={() => setFilter(f.id)}>
            {f.label}
          </button>
        ))}
        <button type="button" aria-pressed={hideAudio} onClick={() => setHideAudio((v) => !v)}>
          Hide audio deltas
        </button>
      </div>
      {shown.length === 0 ? (
        <div className="empty" style={{ padding: "28px 18px" }}>
          <p>
            Every client and server event appears here as raw JSON. Platform events (<span className="mono">semafore.*</span>) are highlighted.
          </p>
        </div>
      ) : (
        <ul className="pg-events" data-testid="events">
          {shown.map((e) => (
            <li
              key={e.seq}
              data-dir={e.dir === "out" ? "out" : "in"}
              data-sem={e.type.startsWith("semafore.") ? "true" : undefined}
              data-tone={e.tone}
              className={open === e.seq ? "open" : undefined}
              onClick={() => e.raw !== undefined && setOpen(open === e.seq ? null : e.seq)}
            >
              <span className="t">{stamp(e.t)}</span>
              <span className="dir">{e.dir === "out" ? "→" : e.dir === "in" ? "←" : "·"}</span>
              <span className="name">
                {e.type} {e.meta && <span className="meta">{e.meta}</span>}
              </span>
              {open === e.seq && <pre>{JSON.stringify(e.raw, null, 2)}</pre>}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function ControlInput({ control, value, disabled, onChange }: { control: Control; value: unknown; disabled: boolean; onChange: (v: unknown) => void }) {
  switch (control.type) {
    case "select":
      return (
        <select className="select" disabled={disabled} value={JSON.stringify(value ?? null)} onChange={(e) => onChange(JSON.parse(e.target.value))} aria-label={control.label}>
          {control.options.map((o) => (
            <option key={JSON.stringify(o.value ?? null)} value={JSON.stringify(o.value ?? null)}>
              {o.label}
            </option>
          ))}
        </select>
      );
    case "text":
      return <textarea className="input" rows={control.multiline ? 3 : 1} disabled={disabled} value={typeof value === "string" ? value : ""} onChange={(e) => onChange(e.target.value.slice(0, 4000))} aria-label={control.label} />;
    case "toggle":
      return (
        <label className="check" style={{ padding: "6px 10px" }}>
          <input type="checkbox" disabled={disabled} checked={value === true} onChange={(e) => onChange(e.target.checked)} />
          <span>{value === true ? "On" : "Off"}</span>
        </label>
      );
    case "number":
    case "integer":
      return (
        <input
          className="pg-range"
          type="range"
          disabled={disabled}
          min={control.min ?? 0}
          max={control.max ?? 1}
          step={control.step ?? (control.type === "integer" ? 1 : 0.05)}
          value={typeof value === "number" ? value : (control.min ?? 0)}
          onChange={(e) => onChange(Number(e.target.value))}
          aria-label={control.label}
        />
      );
  }
}

export function ControlsPanel({ schema, values, onChange, live }: { schema: ControlSchema | null | undefined; values: ControlValues; onChange: (id: string, v: unknown) => void; live: boolean }) {
  const missing = unsupported(schema);
  return (
    <section className="card">
      <header className="card-head">
        <h2 className="card-title">Session settings</h2>
        <span className="card-note">from capabilities</span>
      </header>
      <div className="card-body pg-controls">
        {(schema?.controls ?? []).filter((c) => visible(c, values) && !c.advanced).map((c) => {
          const can = editable(c, live);
          const lock = live && c.editable !== "never";
          const isRange = c.type === "number" || c.type === "integer";
          return (
            <div key={c.id} className={isRange ? "pg-slider" : "field"}>
              <span className="pg-spread">
                <span>{c.label}</span>
                {isRange && typeof values[c.id] === "number" && <span>{String(values[c.id])}</span>}
                {lock && (
                  <span className="pg-lock">
                    <Icon name="lock" size={11} />
                    locked for this session
                  </span>
                )}
              </span>
              <ControlInput control={c} value={values[c.id]} disabled={!can} onChange={(v) => onChange(c.id, v)} />
            </div>
          );
        })}
        {schema?.mode === "duplex" && <p className="pg-mini">This is a full-duplex model: it decides when to speak. Use headphones; it listens while it talks.</p>}
        {(schema?.notes ?? []).map((n) => (
          <p className="pg-mini" key={n}>
            {n}
          </p>
        ))}
        {missing.length > 0 && <p className="pg-mini">Not shown because this model doesn't support them: {missing.join(", ")}.</p>}
        {!schema && <p className="pg-mini">This model publishes no control schema, so it runs with its own defaults.</p>}
      </div>
    </section>
  );
}

export interface LimitRow {
  readonly label: string;
  readonly value: string;
  readonly ratio?: number;
}

export function LimitsCard({ note, rows, footer }: { note: string; rows: readonly LimitRow[]; footer?: ReactNode }) {
  return (
    <section className="card">
      <header className="card-head">
        <h2 className="card-title">Limits</h2>
        <span className="card-note">{note}</span>
      </header>
      <div className="card-body pg-limits" data-testid="limits">
        {rows.map((r) => (
          <div key={r.label}>
            <div className="pg-spread">
              <span>{r.label}</span>
              <b>{r.value}</b>
            </div>
            {r.ratio !== undefined && (
              <div className="meter" data-level={r.ratio > 0.8 ? "high" : ""}>
                <span style={{ width: `${Math.round(Math.min(1, r.ratio) * 100)}%` }} />
              </div>
            )}
          </div>
        ))}
        {footer}
      </div>
    </section>
  );
}
