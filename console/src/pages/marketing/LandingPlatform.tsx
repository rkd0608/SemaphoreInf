import { useRef } from "react";
import { Glyph, type GlyphName } from "../../components/marketing/glyphs";
import { BRAND } from "../../lib/marketing";
import { useInView } from "../../lib/motion";
import { AdmissionViz, Check, PrivateViz, RecycleViz, Slots, TraceViz } from "./LandingVisuals";

export function SectionHead({ num, label }: { num: string; label: string }) {
  return (
    <>
      <div className="mk-sec-head">
        <span className="mk-num">{num}</span>
        <span className="mk-label">{label}</span>
      </div>
      <span className="mk-corner" />
    </>
  );
}

const OLD = ["Autoscales per request", "Restarts drop live users", "Billed for idle GPU-hours", "Tied to one engine", "Failures without a trail"];
const NEW = ["Admission per session slot", "Recycle between sessions", "Metered per session-minute", "Any container, any engine", "Timing receipt per session"];

export function Challenge() {
  return (
    <section className="mk-sec mk-light">
      <SectionHead num="04" label="The challenge" />
      <div className="mk-pad mk-center">
        <h2 className="mk-h2 mk-reveal" style={{ maxWidth: "20ch" }}>
          Your model can stream. Serving sessions is a different job.
        </h2>
        <p className="mk-lede mk-reveal mk-d1">
          Request-response infrastructure scales by request. A realtime session holds state on one GPU for minutes at a time, and it has to stay there
          until the user hangs up.
        </p>
        <div className="mk-compare mk-reveal mk-d2">
          <div className="mk-compare-col mk-old">
            <h3>Request-based serving</h3>
            {OLD.map((row) => (
              <div key={row} className="mk-compare-row">
                {row}
              </div>
            ))}
          </div>
          <div className="mk-compare-col">
            <h3>With {BRAND}</h3>
            {NEW.map((row) => (
              <div key={row} className="mk-compare-row">
                <Check /> {row}
              </div>
            ))}
          </div>
          <div className="mk-scanner" aria-hidden="true">
            <svg viewBox="0 0 32 32">
              <rect width="32" height="32" rx="8" fill="#f2b544" />
              <path d="M0 32 32 0v24a8 8 0 0 1-8 8Z" fill="#e5533d" />
            </svg>
          </div>
        </div>
      </div>
    </section>
  );
}

const STACK: readonly { name: GlyphName; title: string }[] = [
  { name: "docker", title: "Docker" },
  { name: "github", title: "GitHub" },
  { name: "python", title: "Python SDK" },
  { name: "wave", title: "WebSocket and WebRTC" },
];

export function Platform() {
  return (
    <section className="mk-sec" id="platform">
      <SectionHead num="05" label="Platform capabilities" />
      <div className="mk-pad mk-center" style={{ paddingBottom: 48 }}>
        <h2 className="mk-h2 mk-reveal" style={{ maxWidth: "18ch" }}>
          Everything a realtime session needs, built into <em>{BRAND}</em>
        </h2>
      </div>
      <div className="mk-bento">
        <div className="mk-tile mk-reveal">
          <h3>Session admission</h3>
          <p>Every connection is placed on a slot that can hold it, queued briefly, or refused with a reason. No silent overload.</p>
          <AdmissionViz />
        </div>
        <div className="mk-tile mk-reveal mk-d1">
          <h3>Clean worker recycle</h3>
          <p>Workers restart between sessions, never during one. A stuck worker is fenced and replaced while the fleet keeps serving.</p>
          <RecycleViz />
        </div>
        <div className="mk-tile mk-reveal">
          <h3>Session observability</h3>
          <p>Follow each session from connect to release, with timing for admission, first frame and every recycle.</p>
          <TraceViz />
        </div>
        <div className="mk-tile mk-reveal mk-d1">
          <h3>Private by default</h3>
          <p>Workers sit on private networking behind the gateway. Scoped keys, single sign-on and an audit log come standard.</p>
          <PrivateViz />
        </div>
        <div className="mk-tile mk-stack mk-reveal">
          <div style={{ display: "grid", gap: 10 }}>
            <h3>Works with your stack</h3>
            <p>Containers, your git host, the Python SDK, and whatever transport your clients speak.</p>
          </div>
          <div className="mk-icons">
            {STACK.map((item) => (
              <span key={item.title} style={{ display: "contents" }}>
                <span className="mk-ic" title={item.title}>
                  <Glyph name={item.name} size={22} stroke={1.5} />
                </span>
                <span className="mk-ln" />
              </span>
            ))}
            <span className="mk-ic mk-ic-plus" title="And more">
              +
            </span>
          </div>
        </div>
      </div>
    </section>
  );
}

const BARS = [
  { label: BRAND, value: 55.8, us: true },
  { label: "Request autoscaler", value: 36.6, us: false },
  { label: "Pinned VM", value: 22.8, us: false },
];
const AXIS_MAX = 60;

export function Benchmark() {
  const chart = useRef<HTMLDivElement>(null);
  const seen = useInView(chart, 0.3);
  return (
    <section className="mk-sec">
      <SectionHead num="06" label="Benchmarks" />
      <div className="mk-bench">
        <div style={{ display: "grid", gap: 16, alignContent: "center" }}>
          <h2 className="mk-h2 mk-reveal">
            More reliable session-minutes <em>per GPU</em>
          </h2>
          <p className="mk-lede mk-reveal mk-d1">
            Admission that knows each slot's state, and recycling that waits for the session to end, keep GPUs serving instead of restarting.
          </p>
        </div>
        <div>
          <div className="mk-label" style={{ textAlign: "center", marginBottom: 30, color: "var(--text)" }}>
            Session-minutes served per GPU-hour
          </div>
          <div className="mk-chart" ref={chart}>
            <div className="mk-axis">
              {[60, 48, 36, 24, 12, 0].map((v) => (
                <span key={v} style={{ bottom: `${(v / AXIS_MAX) * 100}%` }}>
                  {v}
                </span>
              ))}
            </div>
            <div className="mk-plot">
              {BARS.map((b) => (
                <div key={b.label} className="mk-barw">
                  <div className={`mk-bar ${b.us ? "mk-bar-us" : "mk-bar-them"}`} style={{ height: seen ? `${(b.value / AXIS_MAX) * 100}%` : "0%" }}>
                    <span className="mk-bar-val">{b.value}</span>
                  </div>
                </div>
              ))}
            </div>
          </div>
          <div className="mk-xl">
            <span />
            <div>
              {BARS.map((b) => (
                <span key={b.label}>{b.label}</span>
              ))}
            </div>
          </div>
          <p className="mk-note">Illustrative figures. Replace with published benchmark results before launch.</p>
        </div>
      </div>
    </section>
  );
}

const CONNECT: readonly [GlyphName, string][] = [["socket", "WebSocket"], ["video", "WebRTC"], ["wave", "Streaming HTTP"], ["code", "Python SDK"], ["terminal", "sema-app CLI"]];
const CONTROL: readonly [GlyphName, string, boolean][] = [["gateway", "Gateway", true], ["list", "Session directory", false], ["shield", "Admission", true], ["grid", "Placement", false], ["clock", "Metering", false]];
const SECURITY: readonly [GlyphName, string][] = [["person", "SSO"], ["key", "Scoped keys"], ["doc", "Audit log"], ["lock", "Private network"], ["people", "Roles"]];

function Node({ glyph, label, hl = false }: { glyph: GlyphName; label: string; hl?: boolean }) {
  return (
    <div className="mk-node" data-hl={hl}>
      <Glyph name={glyph} size={15} /> {label}
    </div>
  );
}

export function Architecture() {
  return (
    <section className="mk-sec">
      <SectionHead num="07" label="Core architecture" />
      <div className="mk-pad mk-center">
        <h2 className="mk-h2 mk-reveal" style={{ maxWidth: "18ch" }}>
          Purpose-built for stateful realtime
        </h2>
        <p className="mk-lede mk-reveal mk-d1">A control plane that tracks every session, and an execution fabric that keeps each one on the GPU that holds its state.</p>
        <div className="mk-arch mk-reveal mk-d2">
          <div className="mk-arch-col">
            <span className="mk-label">Connect</span>
            {CONNECT.map(([g, l]) => (
              <Node key={l} glyph={g} label={l} />
            ))}
          </div>
          <div className="mk-arch-col">
            <span className="mk-label">Control plane</span>
            {CONTROL.map(([g, l, hl]) => (
              <Node key={l} glyph={g} label={l} hl={hl} />
            ))}
          </div>
          <div className="mk-arch-col">
            <span className="mk-label">Execution fabric</span>
            <div className="mk-engine">
              <span className="mk-label" style={{ color: "var(--text)" }}>
                Worker · L40S
              </span>
              <Slots />
              <span>Your container · any engine</span>
            </div>
            <div className="mk-engine">
              <span className="mk-label" style={{ color: "var(--text)" }}>
                Worker · H100
              </span>
              <Slots />
              <span>Runner · checkpoint hooks · self-fencing</span>
            </div>
          </div>
          <div className="mk-secbar">
            <span className="mk-label">Security layer</span>
            <div className="mk-secbar-row">
              {SECURITY.map(([g, l]) => (
                <Node key={l} glyph={g} label={l} />
              ))}
            </div>
          </div>
        </div>
      </div>
    </section>
  );
}
