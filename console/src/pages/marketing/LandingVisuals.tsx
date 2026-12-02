import { useEffect, useRef, useState } from "react";
import { Glyph } from "../../components/marketing/glyphs";
import { INSTALL_COMMAND } from "../../lib/marketing";
import { useInterval, useInView, useReducedMotion } from "../../lib/motion";

/** Ticker that scrambles from one line to the next. */
const TICKER: readonly (readonly [string, string, string])[] = [
  ["Serving stateful sessions for ", "voice", ", video and world models"],
  ["Workers recycle ", "between", " sessions, never during one"],
  ["Metered per ", "session-minute", ", not per idle GPU-hour"],
  ["Bring any container. ", "No", " engine lock-in"],
];
const GLITCH = "ABCDEFGHJKLMNPQRSTUVWXYZ0123456789#/_";

export function Ticker() {
  const reduced = useReducedMotion();
  const [index, setIndex] = useState(0);
  const [scramble, setScramble] = useState<string | null>(null);
  useInterval(() => setIndex((i) => (i + 1) % TICKER.length), reduced ? null : 4200);
  useEffect(() => {
    if (reduced || index === 0) return;
    const target = TICKER[index]?.join("") ?? "";
    let frame = 0;
    const id = window.setInterval(() => {
      frame += 1;
      const keep = Math.floor((target.length * frame) / 18);
      setScramble(frame >= 18 ? null : target.slice(0, keep) + target.slice(keep).replace(/[^ ]/g, () => GLITCH[Math.floor(Math.random() * GLITCH.length)] ?? "#"));
      if (frame >= 18) window.clearInterval(id);
    }, 40);
    return () => window.clearInterval(id);
  }, [index, reduced]);
  const [a, b, c] = TICKER[index] ?? TICKER[0]!;
  return <span className="mk-ticker-text">{scramble ?? <>{a}<b>{b}</b>{c}</>}</span>;
}

export function InstallChip() {
  const [label, setLabel] = useState("Copy");
  const code = useRef<HTMLElement>(null);
  const copy = () => {
    const done = (text: string) => {
      setLabel(text);
      window.setTimeout(() => setLabel("Copy"), 1600);
    };
    navigator.clipboard.writeText(INSTALL_COMMAND).then(
      () => done("Copied"),
      () => {
        const el = code.current;
        const selection = window.getSelection();
        if (el && selection) {
          const range = document.createRange();
          range.selectNodeContents(el);
          selection.removeAllRanges();
          selection.addRange(range);
        }
        done("Selected");
      },
    );
  };
  return (
    <span className="mk-install">
      <code ref={code}>$ {INSTALL_COMMAND}</code>
      <button className="mk-install-copy" type="button" onClick={copy}>
        {label}
      </button>
    </span>
  );
}

/** Counts up to `to` once visible. */
export function CountUp({ to }: { to: number }) {
  const ref = useRef<HTMLSpanElement>(null);
  const seen = useInView(ref, 0.4);
  const reduced = useReducedMotion();
  const [value, setValue] = useState(0);
  useEffect(() => {
    if (!seen) return;
    if (reduced) {
      setValue(to);
      return;
    }
    let raf = 0;
    const start = performance.now();
    const tick = (t: number) => {
      const k = Math.min(1, (t - start) / 1400);
      setValue(Math.round(to * (1 - Math.pow(1 - k, 3))));
      if (k < 1) raf = requestAnimationFrame(tick);
    };
    raf = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(raf);
  }, [seen, reduced, to]);
  return <span ref={ref}>{seen ? value : to}</span>;
}

const ADMIT = ["Admit", "Queue", "Place", "Drain", "Refuse"] as const;
const ADMIT_ORDER = [0, 2, 0, 1, 2, 3, 0, 4];

export function AdmissionViz() {
  const reduced = useReducedMotion();
  const [tick, setTick] = useState(2);
  useInterval(() => setTick((t) => t + 1), reduced ? null : 1300);
  const on = ADMIT_ORDER[tick % ADMIT_ORDER.length];
  return (
    <div className="mk-viz">
      <svg viewBox="0 0 440 230" aria-hidden="true">
        <defs>
          <linearGradient id="mk-adm" x1="0" y1="0" x2="1" y2="1">
            <stop offset="0" stopColor="#f2b544" />
            <stop offset="1" stopColor="#e5533d" />
          </linearGradient>
        </defs>
        <g fill="none" stroke="var(--border-strong)">
          <circle cx="120" cy="115" r="96" />
          <circle cx="120" cy="115" r="66" />
          <circle cx="120" cy="115" r="36" />
          <path d="M240 37V193M240 37H270M240 76H270M240 115H270M240 154H270M240 193H270" />
        </g>
        <rect x="110" y="105" width="20" height="20" fill="url(#mk-adm)" />
        <g fill="#f2b544" className="mk-blink">
          <rect x="60" y="40" width="6" height="6" />
          <rect x="186" y="60" width="6" height="6" />
          <rect x="30" y="118" width="6" height="6" />
          <rect x="170" y="160" width="6" height="6" />
          <rect x="74" y="190" width="6" height="6" />
        </g>
        <path d="M130 115H240" stroke="#ee8a45" />
      </svg>
      <div className="mk-chips">
        {ADMIT.map((label, i) => (
          <div key={label} className="mk-chip" data-on={i === on}>
            {label}
          </div>
        ))}
      </div>
    </div>
  );
}

export function RecycleViz() {
  return (
    <div className="mk-viz">
      <svg viewBox="0 0 280 230" aria-hidden="true" style={{ maxWidth: 300 }}>
        <defs>
          <linearGradient id="mk-sweep" x1="0" y1="0" x2="1" y2="0">
            <stop offset="0" stopColor="#f2b544" stopOpacity="0" />
            <stop offset="1" stopColor="#ee8a45" stopOpacity="0.55" />
          </linearGradient>
        </defs>
        <g fill="none" stroke="var(--border-strong)">
          <circle cx="140" cy="115" r="100" />
          <circle cx="140" cy="115" r="68" />
          <circle cx="140" cy="115" r="36" />
          <path d="M40 115H240M140 15V215" />
        </g>
        <path className="mk-sweep" d="M140 115L140 15A100 100 0 0 1 210.7 44.3Z" fill="url(#mk-sweep)" />
        <g fill="#f2b544">
          <rect x="160" y="60" width="7" height="7" className="mk-blink" />
          <rect x="77" y="78" width="7" height="7" />
          <rect x="200" y="98" width="7" height="7" className="mk-blink" />
          <rect x="137" y="146" width="7" height="7" />
          <rect x="92" y="166" width="7" height="7" className="mk-blink" />
          <rect x="190" y="160" width="7" height="7" />
        </g>
        <circle cx="140" cy="115" r="4" fill="#e5533d" />
      </svg>
    </div>
  );
}

export function TraceViz() {
  const colors = ["#6ea8f2", "#f2b544", "#ee8a45", "#e5533d"];
  const stages = ["Client connect", "Admitted", "First frame", "Released"];
  return (
    <div className="mk-viz">
      <div className="mk-trace">
        {stages.map((stage, i) => (
          <div key={stage} className="mk-chip" style={{ gridColumn: 1, gridRow: i + 1 }}>
            {stage}
          </div>
        ))}
        <div className="mk-trace-panel">
          {colors.map((c) => (
            <div key={c} className="mk-trace-row">
              <i style={{ background: c }} />
              <span>
                <b />
                <b />
              </span>
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}

const ISO_LAYERS = [
  { y: 0, top: "#e5533d", left: "#9c3426", right: "#7a281d" },
  { y: -22, top: "#6ea8f2", left: "#3f6fa8", right: "#33598a" },
  { y: -48, top: "#f2b544", left: "#a87a24", right: "#8a631c" },
];

export function PrivateViz() {
  return (
    <div className="mk-viz">
      <svg viewBox="0 0 300 230" aria-hidden="true" style={{ maxWidth: 320 }}>
        <path d="M10 150L150 80L290 150L150 220Z" fill="none" stroke="var(--border)" />
        <g className="mk-iso">
          {ISO_LAYERS.map((l) => (
            <g key={l.top} transform={`translate(0 ${l.y})`}>
              <path d="M70 160L150 120L230 160L150 200Z" fill={l.top} />
              <path d="M70 160L150 200L150 208L70 168Z" fill={l.left} />
              <path d="M230 160L150 200L150 208L230 168Z" fill={l.right} />
            </g>
          ))}
          <path d="M150 112V40" stroke="var(--text-3)" strokeDasharray="2 3" />
          <path d="M118 36L150 20L182 36L150 52Z" fill="var(--surface-3)" stroke="var(--border-strong)" />
          <path d="M144 30h12v6a6 6 0 0 1-12 0z" fill="none" stroke="#f2b544" strokeWidth="1.4" />
        </g>
      </svg>
    </div>
  );
}

/** Worker slots that fill and empty, standing in for sessions coming and going. */
export function Slots() {
  const reduced = useReducedMotion();
  const [busy, setBusy] = useState<readonly boolean[]>([true, true, false, true]);
  useInterval(() => setBusy([0, 1, 2, 3].map(() => Math.random() < 0.6)), reduced ? null : 1700);
  return (
    <div className="mk-slots">
      {busy.map((b, i) => (
        <i key={i} data-busy={b} />
      ))}
    </div>
  );
}

export function Check() {
  return <Glyph name="check" size={14} stroke={2} />;
}
