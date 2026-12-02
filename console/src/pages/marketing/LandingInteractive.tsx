import { useEffect, useRef, useState } from "react";
import { ConsoleLink } from "../../components/marketing/ConsoleLink";
import { EXAMPLE_RATES, INSTALL_COMMAND, estimateMonthlyCost } from "../../lib/marketing";
import { useInView, useReducedMotion } from "../../lib/motion";

const MIN_MINUTES = 1_000;
const MAX_MINUTES = 200_000;
const TICKS = 60;

/** Pricing estimate from the example rates. */
export function PriceEstimator() {
  const [minutes, setMinutes] = useState(40_000);
  const [gpu, setGpu] = useState<(typeof EXAMPLE_RATES)[number]["id"]>("l40s");
  const rate = EXAMPLE_RATES.find((r) => r.id === gpu)?.rate ?? 0;
  const { dollars, cents } = estimateMonthlyCost(minutes, rate);
  const share = (minutes - MIN_MINUTES) / (MAX_MINUTES - MIN_MINUTES);
  return (
    <div className="mk-price mk-reveal mk-d2">
      <span className="mk-label" style={{ color: "var(--text)" }}>
        Estimated monthly cost
      </span>
      <div className="mk-gpu" role="group" aria-label="Hardware">
        {EXAMPLE_RATES.map((r) => (
          <button key={r.id} type="button" aria-pressed={r.id === gpu} onClick={() => setGpu(r.id)}>
            {r.label}
          </button>
        ))}
      </div>
      <div className="mk-amount" aria-live="polite">
        <span>${dollars}</span>
        <span>.{cents}</span>
        <small>/mo</small>
      </div>
      <div className="mk-range">
        <div className="mk-ticks" aria-hidden="true">
          {Array.from({ length: TICKS }, (_, i) => {
            const on = i / (TICKS - 1) <= share;
            const height = on ? 10 + 14 * Math.exp(-Math.pow((i / (TICKS - 1) - share) * 14, 2)) : 8;
            return <i key={i} data-on={on} style={{ height }} />;
          })}
        </div>
        <input
          id="mk-minutes"
          type="range"
          min={MIN_MINUTES}
          max={MAX_MINUTES}
          step={1_000}
          value={minutes}
          aria-label="Session-minutes per month"
          onChange={(e) => setMinutes(Number(e.target.value))}
        />
        <div className="mk-range-l">
          <span>1K min</span>
          <span>{(minutes / 1000).toLocaleString("en-US")}K session-minutes</span>
          <span>200K min</span>
        </div>
      </div>
      <p className="mk-note" style={{ margin: 0 }}>
        Example per-minute rates. Published pricing will replace them.
      </p>
      <ConsoleLink className="btn btn-primary" to="/signup">
        Start free <span className="mk-arrow">→</span>
      </ConsoleLink>
    </div>
  );
}

type Seg = readonly [cls: "p" | "c" | "ok" | "hi" | "", text: string];
const SCRIPTS: readonly (readonly Seg[])[] = [
  [["p", "$ "], ["c", INSTALL_COMMAND], ["", "\n→ downloading sema-app (darwin-arm64)\n→ checksum "], ["ok", "verified"], ["", "\n→ installed to ~/.local/bin/sema-app\n"], ["p", "$ "], ["c", "sema-app doctor"], ["", "\n  docker      "], ["ok", "ok"], ["", "\n  network     "], ["ok", "ok"], ["", "\n  signed in   "], ["hi", "not yet"]],
  [["p", "$ "], ["c", "sema-app auth login"], ["", "\n→ opening semafore.app in your browser\n\n  Confirm this code:  "], ["hi", "KQ7F-M2XD"], ["", "\n\n… waiting for approval\n"], ["ok", "✓ signed in"], ["", " · org northwind-voice"]],
  [["p", "$ "], ["c", "sema-app init my-app && cd my-app"], ["", "\n  created server.py\n  created Dockerfile\n  created app.json\n  created client.sh\n"], ["p", "$ "], ["c", "sema-app run"], ["", "\n→ building Dockerfile\n→ local gateway "], ["ok", "ready"], ["", "\n  try it: ./client.sh"]],
  [["p", "$ "], ["c", "sema-app deploy"], ["", "\n→ building image            "], ["ok", "done"], ["", "\n→ pushing                   "], ["ok", "done"], ["", "\n→ starting 1 worker (cpu)   "], ["ok", "ready"], ["", "\n\n"], ["ok", "✓ live"], ["", "  your session endpoint and console link are printed here"]],
];
const STEPS = [
  { key: "A", title: "Install", body: "One script, checked against published checksums." },
  { key: "B", title: "Sign in", body: "Your browser opens Semafore; confirm the code." },
  { key: "C", title: "Create", body: "A WebSocket echo app with a Dockerfile and app.json." },
  { key: "D", title: "Deploy", body: "Build, push and get a session endpoint." },
];

/** Count of characters of a script that are on screen, typed out over time. */
function useTyped(script: readonly Seg[], active: boolean, reduced: boolean): number {
  const total = script.reduce((n, [, t]) => n + t.length, 0);
  const [shown, setShown] = useState(reduced ? total : 0);
  useEffect(() => {
    if (!active || reduced) {
      setShown(total);
      return;
    }
    setShown(0);
    const id = window.setInterval(() => setShown((n) => (n >= total ? n : n + 3)), 28);
    return () => window.clearInterval(id);
  }, [script, total, active, reduced]);
  return shown;
}

export function Journey() {
  const reduced = useReducedMotion();
  const term = useRef<HTMLDivElement>(null);
  const seen = useInView(term, 0.3);
  const [step, setStep] = useState(0);
  const [auto, setAuto] = useState(true);
  useEffect(() => {
    if (!seen || !auto || reduced) return;
    const id = window.setInterval(() => setStep((s) => (s + 1) % SCRIPTS.length), 7000);
    return () => window.clearInterval(id);
  }, [seen, auto, reduced]);
  const script = SCRIPTS[step] ?? SCRIPTS[0]!;
  const shown = useTyped(script, seen, reduced);
  let left = shown;
  return (
    <div className="mk-pad mk-journey">
      <div>
        <h2 className="mk-h2 mk-reveal">
          From a container to a <em>live endpoint</em>
        </h2>
        <div className="mk-steps">
          {STEPS.map((s, i) => (
            <button
              key={s.key}
              className="mk-jstep"
              type="button"
              aria-pressed={i === step}
              onClick={() => {
                setAuto(false);
                setStep(i);
              }}
            >
              <b>{s.key}</b>
              <div>
                <strong>{s.title}</strong>
                <span>{s.body}</span>
              </div>
            </button>
          ))}
        </div>
      </div>
      <div className="mk-term mk-reveal mk-d1" ref={term}>
        <div className="mk-term-head">
          <i />
          <i />
          <i />
          <span>~/my-app — zsh</span>
        </div>
        <pre aria-label="Example terminal session">
          {script.map(([cls, text], i) => {
            const part = text.slice(0, Math.max(0, left));
            left -= text.length;
            return part === "" ? null : (
              <span key={i} className={cls ? `mk-t-${cls}` : undefined}>
                {part}
              </span>
            );
          })}
          <span className="mk-caret" />
        </pre>
      </div>
    </div>
  );
}
