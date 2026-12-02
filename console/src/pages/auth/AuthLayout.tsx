import { useEffect, useState, type ReactNode } from "react";
import { BrandMark } from "../../components/Icon";
import { Skyline, type SkylineLayout } from "../../components/marketing/Skyline";
import { useInterval, useReducedMotion } from "../../lib/motion";
import { landingHref } from "../../lib/hosts";
import { BRAND } from "../../lib/marketing";
import "../../styles/marketing.css";
import "../../styles/auth.css";

const LAYOUTS: readonly SkylineLayout[] = [
  { blocks: [[1, 3], [3, 3], [3, 4], [6, 3], [0, 5], [7, 4]], tags: [[1, 2], [3, 1], [5, 2], [6, 2], [0, 3]] },
  { blocks: [[2, 3], [4, 3], [4, 4], [5, 3], [1, 5], [7, 3]], tags: [[2, 2], [4, 1], [5, 1], [7, 2], [1, 4]] },
  { blocks: [[0, 4], [2, 3], [5, 4], [5, 3], [3, 5], [6, 5]], tags: [[0, 3], [2, 2], [5, 2], [6, 4], [3, 4]] },
];
const TAGS = [["VOICE", "0.94"], ["SESSIONS", "1.20"], ["WORLD MODELS", "0.31"], ["GPU POOL", "0.78"], ["VIDEO", "0.52"]] as const;

type Tone = "ok" | "hi" | undefined;
interface LogLine {
  readonly id: number;
  readonly at: string;
  readonly event: string;
  readonly tone: Tone;
  readonly detail: string;
  readonly result: string;
  readonly resultTone: Tone;
}

const APPS = ["voice-agent", "world-sim", "omni-duplex", "tutor-rt", "avatar-live"];
const GPUS = ["L40S", "H100", "L4"];
const pick = <T,>(xs: readonly T[]): T => xs[Math.floor(Math.random() * xs.length)] as T;
const between = (a: number, b: number): number => Math.floor(a + Math.random() * (b - a));
const sessionId = (): string => `ses_${Math.random().toString(36).slice(2, 7)}`;

let nextId = 0;
/** One illustrative lifecycle event. The panel is labelled as an example, not live traffic. */
function exampleLine(): LogLine {
  const at = new Date().toISOString().slice(11, 19);
  const id = nextId++;
  switch (between(0, 4)) {
    case 0:
      return { id, at, event: "admit", tone: "hi", detail: `${sessionId()} → ${pick(APPS)} · ${pick(GPUS)} slot ${between(1, 9)}`, result: `${between(80, 240)}ms`, resultTone: undefined };
    case 1:
      return { id, at, event: "first frame", tone: "ok", detail: `${sessionId()} · ${pick(APPS)}`, result: `${between(140, 420)}ms`, resultTone: undefined };
    case 2:
      return { id, at, event: "release", tone: undefined, detail: `${sessionId()} · ${between(2, 38)}m ${between(0, 59)}s metered`, result: "clean", resultTone: "ok" };
    default:
      return { id, at, event: "recycle", tone: undefined, detail: `worker w-${between(100, 999)} drained · ${pick(GPUS)}`, result: "ready", resultTone: "ok" };
  }
}

function ExampleLog() {
  const reduced = useReducedMotion();
  const [lines, setLines] = useState<readonly LogLine[]>(() => Array.from({ length: 7 }, exampleLine));
  useInterval(() => setLines((prev) => [...prev, exampleLine()].slice(-9)), reduced ? null : 1400);
  return (
    <div className="au-log">
      <div className="au-log-head">
        <span>sema-app logs --follow</span>
        <span>example</span>
      </div>
      <ul>
        {lines.map((l) => (
          <li key={l.id}>
            <span>{l.at}</span>
            <span>
              <span data-tone={l.tone}>{l.event}</span> · {l.detail}
            </span>
            <span data-tone={l.resultTone}>{l.result}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}

function Clock() {
  const [now, setNow] = useState(() => new Date());
  useInterval(() => setNow(new Date()), 1000);
  return <span>{now.toISOString().slice(11, 19)} UTC</span>;
}

export interface AuthLayoutProps {
  readonly topLink?: ReactNode;
  readonly children: ReactNode;
}

/** Split sign-in layout: the form on the left, the product's session story on the right. */
export function AuthLayout({ topLink, children }: AuthLayoutProps) {
  useEffect(() => {
    const previous = document.title;
    document.title = `${BRAND} · Sign in`;
    return () => {
      document.title = previous;
    };
  }, []);
  return (
    <div className="au">
      <section className="au-form-col">
        <div className="au-top">
          <a className="brand au-brand" href={landingHref(window.location.hostname)}>
            <BrandMark />
            <span className="brand-name">{BRAND}</span>
          </a>
          {topLink && <span className="au-top-link">{topLink}</span>}
        </div>
        <div className="au-stage">{children}</div>
        <div className="au-foot">
          <a href={landingHref(window.location.hostname)}>semafore.app</a>
          <span>© 2026 {BRAND}</span>
        </div>
      </section>
      <aside className="au-panel" aria-label={`About ${BRAND}`}>
        <div className="au-panel-top">
          <span>Session fabric</span>
          <Clock />
        </div>
        <div className="au-panel-copy">
          <span>Session-minutes, not GPU-hours</span>
          <h2 className="mk-scan">Your realtime model, served as sessions.</h2>
          <p>
            Bring a container that speaks WebSocket, WebRTC or streaming HTTP. {BRAND} admits each client to its own slot, recycles workers between
            sessions, and meters by the minute.
          </p>
        </div>
        <ExampleLog />
        <Skyline cols={8} layouts={LAYOUTS} tags={TAGS} />
      </aside>
    </div>
  );
}

/** Small header for one sign-in step. */
export function AuthHead({ eyebrow, title, sub }: { eyebrow: string; title: ReactNode; sub?: ReactNode }) {
  return (
    <>
      <div className="au-eyebrow">{eyebrow}</div>
      <div className="au-head">
        <h1 className="au-title">{title}</h1>
        {sub && <p className="au-sub">{sub}</p>}
      </div>
    </>
  );
}
