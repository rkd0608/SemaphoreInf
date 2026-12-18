// One playground for three hosts (Plan 39 §9a): a catalog model, a customer's own app
// (model=<app-name>) and test mode. States, meter, talk control, transcript beside the raw event
// log, controls from the control schema, limits stated honestly, browser-only recording.
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link } from "react-router";
import type { ControlSchema, RealtimeBilling } from "../../api/realtimeSchemas";
import { buildPreset, initialValues, supportsPushToTalk, supportsText, type ControlValues } from "../../lib/realtime/controls";
import { meterView } from "../../lib/realtime/meter";
import { endReason, refusalCopy } from "../../lib/realtime/reasons";
import { clock, connectedSeconds, median } from "../../lib/realtime/session";
import { formatUsd } from "../../lib/modelapi";
import { Icon } from "../Icon";
import { Notice, Segmented } from "../ui";
import { ControlsPanel, EventLog, LimitsCard, MeterBar, Steps, Transcript, type Host, type LimitRow } from "./SessionPanels";
import { usePlayground, type PlaygroundTarget } from "./usePlayground";

export interface PlaygroundSessionProps {
  readonly host: Host;
  readonly who: string;
  readonly target: PlaygroundTarget;
  readonly controlSchema: ControlSchema | null | undefined;
  readonly perMinuteMicros: number | null;
  readonly illustrative?: boolean;
  readonly billing: RealtimeBilling | undefined;
  readonly topUpHref: string;
  readonly replica?: { readonly label: string; readonly microsPerHour: number | null };
  readonly appLimits?: { readonly maxSessionSeconds: number | null; readonly idleTimeoutSeconds: number | null };
  readonly welcome?: boolean;
  /** Get code for the settings in use; the host renders the drawer. */
  readonly onGetCode?: (preset: Record<string, unknown>) => void;
  /** Extra settings cards, such as the simulate picker in test mode. */
  readonly extra?: ReactNode;
  readonly onLiveChange?: (live: boolean) => void;
}

type InputMode = "hands_free" | "push_to_talk";

function download(blob: Blob, name: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 5_000);
}

export function PlaygroundSession(p: PlaygroundSessionProps) {
  const pg = usePlayground(p.target);
  const { state } = pg;
  const [values, setValues] = useState<ControlValues>(() => initialValues(p.controlSchema));
  const [mode, setMode] = useState<InputMode>("hands_free");
  const [text, setText] = useState("");
  const [startBalance, setStartBalance] = useState<number | null>(null);
  const ptt = supportsPushToTalk(p.controlSchema);
  const canType = supportsText(p.controlSchema);
  const live = state.phase === "live";
  const busy = ["checking", "queued", "warming", "connecting"].includes(state.phase);
  const charged = p.host === "catalog";

  const onLiveChange = p.onLiveChange;
  useEffect(() => onLiveChange?.(live), [live, onLiveChange]);
  // The balance when this session began: taken once per session, the first time billing is known,
  // so later refetches (which already include accrued charges) are not subtracted from twice.
  const balance = p.billing?.balance_micros ?? null;
  useEffect(() => {
    if (state.phase === "checking") setStartBalance(balance);
    else if (busy || live) setStartBalance((b) => b ?? balance);
  }, [state.phase, balance, busy, live]);

  // Space is push-to-talk while a session is live in that mode.
  useEffect(() => {
    if (!live || mode !== "push_to_talk") return;
    const down = (e: KeyboardEvent) => e.code === "Space" && !e.repeat && !(e.target instanceof HTMLTextAreaElement || e.target instanceof HTMLInputElement) && (e.preventDefault(), pg.pushToTalk(true));
    // The hook ignores a release that did not follow a press, so a space typed in a text box is safe.
    const up = (e: KeyboardEvent) => e.code === "Space" && pg.pushToTalk(false);
    window.addEventListener("keydown", down);
    window.addEventListener("keyup", up);
    return () => {
      window.removeEventListener("keydown", down);
      window.removeEventListener("keyup", up);
    };
  }, [live, mode, pg]);

  const preset = useMemo(() => {
    const base = buildPreset(p.controlSchema, values);
    return mode === "push_to_talk" ? { ...base, audio: { ...((base.audio as Record<string, unknown>) ?? {}), input: { ...(((base.audio as Record<string, unknown>)?.input as Record<string, unknown>) ?? {}), turn_detection: null } } } : base;
  }, [p.controlSchema, values, mode]);

  const connected = connectedSeconds(state, pg.now);
  const floor = p.billing?.floor_micros ?? 0;
  const maxS = state.maxSessionSeconds ?? p.appLimits?.maxSessionSeconds ?? null;
  const view = meterView({
    connectedS: connected,
    perMinuteMicros: p.perMinuteMicros,
    startBalanceMicros: p.host === "app" ? null : (startBalance ?? (busy || live ? null : balance)),
    floorMicros: floor,
    maxSessionSeconds: maxS,
    charged,
  });
  const lastLatency = state.latencies.at(-1) ?? null;
  const goingLeft = state.goingAway ? Math.max(0, Math.round((state.goingAway.deadline - pg.now) / 1000)) : null;

  const start = (textOnly = false) => pg.start({ preset, pushToTalk: mode === "push_to_talk", textOnly });

  const limits: LimitRow[] =
    p.host === "app"
      ? [
          { label: "Session limit (app spec)", value: p.appLimits?.maxSessionSeconds ? clock(p.appLimits.maxSessionSeconds) : "app default" },
          { label: "Idle limit (app spec)", value: p.appLimits?.idleTimeoutSeconds ? `${p.appLimits.idleTimeoutSeconds} s` : "app default" },
        ]
      : p.host === "test"
        ? [
            { label: "Test sessions", value: "free" },
            { label: "Rate limit", value: "about 10 sessions / min" },
          ]
        : p.billing?.regime === "paying"
          ? [
              { label: "This session", value: `${clock(connected)} of ${clock(maxS ?? 300)}`, ratio: connected / (maxS ?? 300) },
              { label: "Your playground sessions", value: "1 at a time" },
              { label: "Your org's live sessions", value: "up to 20" },
            ]
          : [
              { label: "This session", value: `${clock(connected)} of 5:00`, ratio: connected / 300 },
              {
                label: "Today",
                value: p.billing?.playground_seconds_left_today !== undefined ? `${clock(1800 - p.billing.playground_seconds_left_today)} of 30:00` : "30 minutes a day",
                ratio: p.billing?.playground_seconds_left_today !== undefined ? (1800 - p.billing.playground_seconds_left_today) / 1800 : undefined,
              },
              { label: "Live sessions", value: "1 at a time" },
              { label: "Silence ends it after", value: `${state.idleTimeoutSeconds ?? 60} s` },
            ];

  const refusal = state.refusal ? refusalCopy(state.refusal.code, state.refusal.message) : null;
  const ended = state.ended ? endReason(state.ended.reason) : null;

  return (
    <div className="pg-session" data-host={p.host}>
      <MeterBar
        host={p.host}
        state={state}
        connectedS={connected}
        view={view}
        perMinuteMicros={p.perMinuteMicros}
        illustrative={p.illustrative}
        regime={p.billing?.regime}
        floorMicros={floor}
        rttMs={pg.rttMs}
        lastLatency={lastLatency}
        medianLatency={median(state.latencies)}
        replica={p.replica}
        onEnd={pg.end}
      />
      <div className="pg-hide-m">
        <Steps phase={state.phase} />
      </div>
      {p.welcome && state.phase === "ready" && (
        <div className="notice" style={{ borderColor: "color-mix(in srgb, var(--good) 35%, transparent)", background: "var(--good-bg)" }}>
          <Icon name="gift" />
          <div>
            <strong>Email verified. $5.00 of free credit added.</strong> Press the button and say hello; the first 5 minutes cost about {p.perMinuteMicros ? formatUsd(p.perMinuteMicros * 5) : "a few cents"}.
          </div>
        </div>
      )}
      {(state.creditsLow || (live && charged && view.stopsBy === "credit" && (view.secondsLeft ?? 999) <= 300)) && (
        <Notice tone="warn" icon="alert">
          <strong>Credit is running low: about {clock(view.secondsLeft ?? (state.creditsLow?.timeLeftMs ?? 0) / 1000)} of talk left.</strong> {p.billing?.regime === "strict" ? "Free-credit sessions stop at $0.00 and are never overdrawn." : "The session stops at your floor."}{" "}
          <Link className="pg-link" to={p.topUpHref}>
            Add credit
          </Link>{" "}
          to keep going.
        </Notice>
      )}
      {state.goingAway && live && (
        <Notice tone="warn" icon="clock">
          <strong>This session ends in {clock(goingLeft ?? 0)}</strong> ({state.goingAway.reason.replace(/_/g, " ")}). You can start another right after.
        </Notice>
      )}
      <div className="pg-grid">
        <div className="pg-col">
          <section className="card">
            {state.phase === "ended" && ended ? (
              <div className="pg-ended" data-testid="ended">
                <div className="pg-reason">
                  <span className="pg-reason-icon">
                    <Icon name="clock" size={18} />
                  </span>
                  <div>
                    <h3>{ended.title}</h3>
                    <p>
                      {ended.body} <span className="mono faint">end_reason: {state.ended?.reason}{state.ended?.code ? ` · close ${state.ended.code}` : ""}</span>
                    </p>
                  </div>
                </div>
                <div className="pg-summary">
                  <div>
                    <b>{clock(connected)}</b>connected
                  </div>
                  {charged && (
                    <div>
                      <b>{formatUsd(ended.charged ? view.costMicros : 0)}</b>charged (estimate)
                    </div>
                  )}
                  <div>
                    <b>{state.turns.filter((t) => t.role === "model").length}</b>turns
                  </div>
                  <div>
                    <b>{median(state.latencies) === null ? "—" : `${Math.round(median(state.latencies) ?? 0)} ms`}</b>median first audio
                  </div>
                </div>
                <div className="pg-row">
                  <button className="btn btn-primary" type="button" onClick={() => start()}>
                    <Icon name="mic" size={14} />
                    New session
                  </button>
                  {p.onGetCode && (
                    <button className="btn" type="button" onClick={() => p.onGetCode?.(preset)}>
                      <Icon name="code" size={14} />
                      Get code for this session
                    </button>
                  )}
                  {pg.recording && (
                    <button className="btn" type="button" onClick={() => pg.recording && download(pg.recording, "semafore-session.webm")}>
                      <Icon name="download" size={14} />
                      Recording (WebM)
                    </button>
                  )}
                  <button className="btn" type="button" onClick={() => download(new Blob([JSON.stringify({ turns: state.turns, events: state.events }, null, 2)], { type: "application/json" }), "semafore-session.json")}>
                    <Icon name="download" size={14} />
                    Transcript + events (JSON)
                  </button>
                </div>
              </div>
            ) : state.phase === "refused" && refusal ? (
              <div className="pg-ended" data-testid="refused">
                <div className="pg-reason">
                  <span className="pg-reason-icon">
                    <Icon name={refusal.kind === "paused" ? "clock" : "alert"} size={18} />
                  </span>
                  <div>
                    <h3>{refusal.title}</h3>
                    <p>
                      {refusal.body} Nothing was charged. <span className="mono faint">{state.refusal?.code}</span>
                    </p>
                  </div>
                </div>
                <div className="pg-row">
                  {(refusal.kind === "credit" || refusal.kind === "limit") && p.host === "catalog" && (
                    <Link className="btn btn-primary" to={p.topUpHref}>
                      Add credit
                    </Link>
                  )}
                  <button className="btn" type="button" onClick={pg.reset}>
                    Back
                  </button>
                </div>
              </div>
            ) : busy ? (
              <div className="pg-wait-main" style={{ padding: 22 }} data-testid="waiting">
                <h3 style={{ fontFamily: "var(--font-display)", fontWeight: 400, fontSize: 28, lineHeight: 1.1 }}>
                  {state.phase === "queued" ? "Waiting for a free slot" : state.phase === "warming" ? "Getting a replica ready" : state.phase === "connecting" ? "Connecting your microphone" : "Checking your credit"}
                </h3>
                <p className="muted">
                  {state.phase === "queued"
                    ? "All warm replicas are busy. Paying customers are admitted first, so free sessions may wait longer. Waiting costs nothing."
                    : state.phase === "warming"
                      ? "The model is starting. Nothing is charged until the model sends its first event."
                      : state.phase === "connecting"
                        ? `Setting up ${state.transport === "websocket" ? "a WebSocket" : "a WebRTC call"} with echo cancellation, noise suppression and auto gain.`
                        : "Minting a one-use session secret for this browser."}
                </p>
                {state.retries > 0 && <p className="pg-mini">Tried {state.retries} time{state.retries > 1 ? "s" : ""} · retrying by itself</p>}
                <div className="pg-row">
                  <button className="btn" type="button" onClick={pg.end}>
                    Cancel
                  </button>
                  <span className="pg-mini">Cancelling now costs $0.00.</span>
                </div>
              </div>
            ) : (
              <div className="pg-talk">
                <button
                  className="pg-talk-btn"
                  type="button"
                  data-on={live ? (pg.talking || mode === "hands_free" ? "true" : undefined) : undefined}
                  disabled={state.phase === "mic_blocked"}
                  aria-label={live ? (mode === "push_to_talk" ? "Hold to talk" : pg.muted ? "Unmute" : "Mute") : "Start session"}
                  onClick={() => (live ? mode === "hands_free" && pg.setMuted(!pg.muted) : start())}
                  onPointerDown={() => live && mode === "push_to_talk" && pg.pushToTalk(true)}
                  onPointerUp={() => live && mode === "push_to_talk" && pg.pushToTalk(false)}
                  data-testid="talk"
                >
                  <Icon name={state.phase === "mic_blocked" || pg.muted ? "micoff" : live ? "headphones" : "mic"} size={38} />
                </button>
                <div className="pg-talk-label">
                  {state.phase === "mic_blocked"
                    ? "The browser blocked the microphone"
                    : live
                      ? mode === "push_to_talk"
                        ? pg.talking
                          ? "Listening… release to send"
                          : "Hold the button or Space to talk"
                        : pg.muted
                          ? "Muted"
                          : "Listening · talk to interrupt"
                      : "Start talking"}
                </div>
                {state.phase === "mic_blocked" ? (
                  <Notice tone="warn" icon="alert">
                    <strong>Nothing was charged; no session was opened.</strong> Click the lock icon in the address bar, set Microphone to Allow, then try again.
                    {canType && " Or type to the model instead: replies still come back as speech."}
                  </Notice>
                ) : (
                  <p className="pg-talk-hint">
                    {live
                      ? `Silence for ${state.idleTimeoutSeconds ?? 60} s ends the session.`
                      : p.controlSchema?.mode === "duplex"
                        ? "Use headphones: this model listens while it talks. Queueing and warm-up are free; the clock starts when the model answers."
                        : "Your browser will ask for the microphone. Queueing and warm-up are free; the clock starts when the model answers."}
                  </p>
                )}
                {!live && (
                  <Segmented
                    value={mode}
                    options={[
                      { id: "hands_free", label: "Hands-free" },
                      ...(ptt ? [{ id: "push_to_talk" as const, label: "Push to talk" }] : []),
                    ]}
                    onChange={setMode}
                    label="Input mode"
                  />
                )}
                {state.phase === "mic_blocked" && (
                  <div className="pg-row">
                    <button className="btn btn-primary" type="button" onClick={() => start()}>
                      <Icon name="refresh" size={14} />
                      Try again
                    </button>
                    {canType && (
                      <button className="btn" type="button" onClick={() => start(true)}>
                        Type instead
                      </button>
                    )}
                  </div>
                )}
                {state.phase === "ready" && canType && (
                  <button className="pg-mini pg-link btn-ghost" type="button" style={{ border: 0, background: "none" }} onClick={() => start(true)}>
                    Type instead
                  </button>
                )}
                {live && canType && (
                  <form
                    className="pg-row"
                    style={{ width: "100%" }}
                    onSubmit={(e) => {
                      e.preventDefault();
                      pg.sendText(text);
                      setText("");
                    }}
                  >
                    <input className="input" style={{ flex: 1 }} placeholder="Type a message" value={text} maxLength={2000} onChange={(e) => setText(e.target.value)} aria-label="Message to the model" />
                    <button className="btn btn-sm" type="submit" disabled={text.trim() === ""}>
                      Send
                    </button>
                  </form>
                )}
              </div>
            )}
          </section>
          <Transcript state={state} who={p.who} />
        </div>
        <div className="pg-col">
          <EventLog state={state} />
        </div>
        <div className="pg-col">
          <ControlsPanel schema={p.controlSchema} values={values} onChange={(id, v) => setValues((cur) => ({ ...cur, [id]: v }))} live={live || busy} />
          {p.extra}
          <LimitsCard
            note={p.host === "app" ? "your app" : p.host === "test" ? "test mode" : p.billing?.regime === "paying" ? "paying org" : "free credit"}
            rows={limits}
            footer={
              p.host === "catalog" && p.billing?.regime !== "paying" ? (
                <Link className="pg-mini pg-link" to={p.topUpHref}>
                  Add credit to lift these limits
                </Link>
              ) : undefined
            }
          />
          <section className="card">
            <header className="card-head">
              <h2 className="card-title">Recording</h2>
              <span className="card-note">this browser only</span>
            </header>
            <div className="card-body stack" style={{ gap: 10 }}>
              <p className="pg-mini">Both audio tracks are recorded here, in your browser. Nothing is stored on our servers.</p>
              <div className="pg-row">
                <button className="btn btn-sm" type="button" disabled={!pg.recording} onClick={() => pg.recording && download(pg.recording, "semafore-session.webm")}>
                  <Icon name="download" size={13} />
                  Audio (WebM)
                </button>
                {p.onGetCode && (
                  <button className="btn btn-sm" type="button" onClick={() => p.onGetCode?.(preset)} data-testid="get-code">
                    <Icon name="code" size={13} />
                    Get code
                  </button>
                )}
              </div>
            </div>
          </section>
        </div>
      </div>
    </div>
  );
}
