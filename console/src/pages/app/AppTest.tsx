import { useEffect, useRef, useState } from "react";
import { REALTIME_CONSOLE } from "../../lib/realtime/flags";
import { AppPlayground } from "../realtime/AppPlayground";
import { client, isDemo } from "../../api/runtime";
import { mintTryGrant } from "../../api/tryKeys";
import { Card, errorText, Kpi, Notice, Segmented } from "../../components/ui";
import { can } from "../../lib/permissions";
import {
  gatewayOrigin,
  RUN_TIMEOUT_MS,
  runHttpStream,
  runWebSocket,
  sessionSocketURL,
  startWebRTC,
  streamURL,
  type TryResult,
  type TryTransport,
} from "../../lib/tryApp";
import { useAppContext } from "./AppLayout";

// The console test page (Plan 26 J5): try a deployed app the way a client would. Design
// approved by the user 2026-11-29. In demo mode the run is simulated.

const TRANSPORTS: readonly { id: TryTransport; label: string }[] = [
  { id: "websocket", label: "WebSocket" },
  { id: "http_stream", label: "HTTP streaming" },
  { id: "webrtc", label: "WebRTC" },
];

const PLACEHOLDER: Record<TryTransport, string> = {
  websocket: "hello",
  http_stream: '{"prompt": "Say hello in five words."}',
  webrtc: "",
};

const STEPS = ["Minting a 5-minute session key", "Admitting the session", "Waiting for first output"] as const;

interface Shown extends TryResult {
  readonly media?: MediaStream;
}

function simulated(transport: TryTransport, message: string): Shown {
  return {
    grantMs: 41,
    firstOutputMs: transport === "http_stream" ? 108 : 23,
    totalMs: transport === "http_stream" ? 1240 : 31,
    output: transport === "http_stream" ? "Hello there, how are you?" : `echo: ${message}`,
    truncated: false,
  };
}

const ms = (value: number | null): string => (value === null ? "–" : Math.round(value).toLocaleString());

/** The raw console: send a message or open a call to any app. */
function RawConsole() {
  const { org, app } = useAppContext();
  const [transport, setTransport] = useState<TryTransport>("websocket");
  const [message, setMessage] = useState(PLACEHOLDER.websocket);
  const [path, setPath] = useState("/");
  const [step, setStep] = useState<number | null>(null);
  const [run, setRun] = useState<Shown | null>(null);
  const [failure, setFailure] = useState<string | null>(null);
  const call = useRef<(() => void) | null>(null);
  const abort = useRef<AbortController | null>(null);
  const video = useRef<HTMLVideoElement | null>(null);
  const mayTest = can(org.role, "deploy");
  const live = app.ready_replicas > 0;

  useEffect(
    () => () => {
      abort.current?.abort();
      call.current?.();
    },
    [],
  );
  useEffect(() => {
    if (video.current !== null && run?.media !== undefined) video.current.srcObject = run.media;
  }, [run]);

  const endCall = () => {
    call.current?.();
    call.current = null;
    setRun((r) => (r === null ? r : { ...r, media: undefined }));
  };

  const start = async () => {
    endCall();
    setRun(null);
    setFailure(null);
    setStep(0);
    if (isDemo) {
      window.setTimeout(() => setStep(1), 350);
      window.setTimeout(() => setStep(2), 700);
      window.setTimeout(() => {
        setStep(null);
        setRun(simulated(transport, message));
      }, 1150);
      return;
    }
    const controller = new AbortController();
    abort.current = controller;
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(RUN_TIMEOUT_MS)]);
    let revoke: (() => Promise<void>) | null = null;
    try {
      const gateway = gatewayOrigin(import.meta.env.VITE_SEMA_GATEWAY_URL, window.location.origin);
      const minting = performance.now();
      const minted = await mintTryGrant(client, org.id, app.app, signal);
      revoke = minted.revoke;
      const grantMs = performance.now() - minting;
      setStep(1);
      if (transport === "webrtc") {
        let local: MediaStream | null = null;
        try {
          local = await navigator.mediaDevices.getUserMedia({ audio: true, video: true });
        } catch {
          local = null; // receive only
        }
        setStep(2);
        const started = await startWebRTC(gateway, app.app, minted.grant, local, signal);
        call.current = () => {
          started.end();
          local?.getTracks().forEach((t) => t.stop());
        };
        setRun({ grantMs, ...started.timings, output: "", truncated: false, media: started.remote });
      } else if (transport === "websocket") {
        setStep(2);
        const result = await runWebSocket((u, p) => new WebSocket(u, p), sessionSocketURL(gateway, app.app), minted.grant, message, signal);
        setRun({ grantMs, ...result });
      } else {
        setStep(2);
        const result = await runHttpStream(fetch.bind(window), streamURL(gateway, app.app, path), minted.grant, message, signal);
        setRun({ grantMs, ...result });
      }
    } catch (error) {
      setFailure(signal.aborted && !controller.signal.aborted ? "The run timed out after 30 seconds." : errorText(error));
    } finally {
      setStep(null);
      abort.current = null;
      if (revoke !== null) {
        revoke().catch(() => setFailure((f) => f ?? "The short-lived key could not be revoked; it expires in 5 minutes."));
      }
    }
  };

  const inCall = run?.media !== undefined;

  return (
    <div className="stack">
      <Notice>
        Try {app.app} the way a client would. Each run mints a session key that lasts 5 minutes and is revoked when the run ends, and it counts as a session in usage.
      </Notice>
      <div className="grid cols-even">
        <Card title="Request">
          <form
            className="stack"
            onSubmit={(e) => {
              e.preventDefault();
              void start();
            }}
          >
            <div className="field">
              <span>Transport</span>
              <Segmented
                label="Transport"
                value={transport}
                options={TRANSPORTS}
                onChange={(t) => {
                  setTransport(t);
                  setMessage(PLACEHOLDER[t]);
                }}
              />
              <small>Use the transport your app's spec declares.</small>
            </div>
            {transport === "webrtc" ? (
              <div className="field">
                <span>Media</span>
                <p className="muted">
                  The browser asks for your microphone and camera, sends them to the app and plays back what it returns. Nothing is recorded by the console. This works with apps that answer one SDP offer, as Semafore's reference WebRTC apps do.
                </p>
              </div>
            ) : (
              <>
                {transport === "http_stream" && (
                  <label className="field">
                    <span>Path</span>
                    <input className="input mono" value={path} onChange={(e) => setPath(e.target.value)} />
                    <small>Your app's own route, for example /v1/completions.</small>
                  </label>
                )}
                <label className="field">
                  <span>{transport === "websocket" ? "Message" : "Request body"}</span>
                  <textarea className="input mono" rows={4} value={message} onChange={(e) => setMessage(e.target.value)} />
                  <small>{transport === "websocket" ? "Sent as one text message after the session opens." : "Sent as one POST; the streamed response is shown as it arrives."}</small>
                </label>
              </>
            )}
            {mayTest ? (
              <div style={{ display: "flex", gap: 9, alignItems: "center", flexWrap: "wrap" }}>
                <button className="btn btn-primary" type="submit" disabled={!live || step !== null || inCall}>
                  {step !== null ? "Running…" : transport === "webrtc" ? "Start call" : "Send"}
                </button>
                {inCall && (
                  <button className="btn" type="button" onClick={endCall}>
                    End call
                  </button>
                )}
                {!live && <span className="faint">No ready replicas. The test starts when the app is live.</span>}
              </div>
            ) : (
              <p className="faint">Your role ({org.role}) cannot open test sessions.</p>
            )}
          </form>
        </Card>
        <Card title="Result" note={run ? "Latest run" : undefined}>
          {step !== null ? (
            <ul className="timeline">
              {STEPS.map((label, i) => (
                <li key={label}>
                  <span className="dot" data-kind={i < step ? "session" : i === step ? "phase" : undefined} />
                  <span className={i > step ? "faint" : undefined}>{label}</span>
                </li>
              ))}
            </ul>
          ) : failure !== null ? (
            <Notice tone="bad">{failure}</Notice>
          ) : run ? (
            <div className="stack">
              <div className="grid" style={{ gridTemplateColumns: "repeat(3, minmax(0, 1fr))" }}>
                <Kpi label="Grant" value={ms(run.grantMs)} unit="ms" />
                <Kpi label="First output" value={ms(run.firstOutputMs)} unit="ms" />
                <Kpi label={inCall ? "Connected" : "Total"} value={ms(run.totalMs)} unit="ms" />
              </div>
              {inCall ? (
                <video ref={video} autoPlay playsInline style={{ width: "100%", borderRadius: 8, background: "#000" }} />
              ) : (
                <>
                  <span className="faint" style={{ fontSize: 12 }}>
                    Output from your app, shown as plain text{run.truncated ? " (first 16 KB)" : ""}
                  </span>
                  <pre className="log inset">{run.output === "" ? "(no output)" : run.output}</pre>
                </>
              )}
            </div>
          ) : (
            <p className="muted">Send a request to see your app's reply, the time to its first output and the total time.</p>
          )}
        </Card>
      </div>
    </div>
  );
}

/**
 * The Test tab. Apps that declare session.realtime_adapter get the realtime playground on
 * model=<app-name> (Plan 39 R5, behind VITE_SEMA_REALTIME_CONSOLE); every other app keeps the raw
 * console.
 */
export function AppTest() {
  const { app } = useAppContext();
  const [mode, setMode] = useState<"playground" | "raw">("playground");
  if (!REALTIME_CONSOLE || !app.spec_summary?.realtime_adapter) return <RawConsole />;
  return (
    <div className="stack">
      <Segmented
        value={mode}
        label="Test with"
        onChange={setMode}
        options={[
          { id: "playground", label: "Realtime playground" },
          { id: "raw", label: "Raw console" },
        ]}
      />
      {mode === "raw" ? <RawConsole /> : <AppPlayground />}
    </div>
  );
}
