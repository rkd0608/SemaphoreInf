import { useEffect, useRef, useState, type FormEvent } from "react";
import { ConsoleLink } from "../../components/marketing/ConsoleLink";
import { BrandMark } from "../../components/Icon";
import { Glyph, type GlyphName } from "../../components/marketing/glyphs";
import { Skyline, type SkylineLayout } from "../../components/marketing/Skyline";
import { DOCS_ORIGIN } from "../../lib/hosts";
import { BRAND, SALES_EMAIL } from "../../lib/marketing";
import { useReducedMotion, useReveal } from "../../lib/motion";
import "../../styles/marketing.css";
import { Journey, PriceEstimator } from "./LandingInteractive";
import { Architecture, Benchmark, Challenge, Platform, SectionHead } from "./LandingPlatform";
import { Check, CountUp, InstallChip, Ticker } from "./LandingVisuals";

const HERO_LAYOUTS: readonly SkylineLayout[] = [
  { blocks: [[2, 3], [4, 3], [5, 4], [6, 3], [2, 5], [5, 5], [0, 5], [9, 4]], tags: [[3, 0], [7, 1], [9, 2], [5, 2], [2, 4]] },
  { blocks: [[1, 3], [3, 4], [5, 3], [7, 3], [3, 5], [7, 5], [0, 4], [9, 5]], tags: [[1, 1], [6, 0], [8, 2], [4, 2], [1, 2]] },
  { blocks: [[3, 3], [4, 4], [6, 4], [8, 3], [1, 5], [6, 5], [0, 3], [9, 3]], tags: [[2, 0], [7, 0], [9, 1], [5, 1], [0, 2]] },
];
const HERO_TAGS = [["INFERENCE", "2.10"], ["CHAT", "1.08"], ["SESSIONS", "0.11"], ["WORLD MODELS", "0.84"], ["VOICE", "0.24"]] as const;
const CTA_LAYOUTS: readonly SkylineLayout[] = [
  { blocks: [[1, 3], [3, 4], [4, 3], [0, 5], [5, 5]], tags: [[0, 1], [3, 2], [1, 0]] },
  { blocks: [[2, 3], [3, 3], [5, 4], [1, 5], [4, 5]], tags: [[1, 1], [3, 1], [0, 0]] },
];
const CTA_TAGS = [["GPU POOL", "1.00"], ["SESSIONS", "0.42"], ["VOICE", "0.91"]] as const;
const ENGINES: readonly [string, GlyphName][] = [["vLLM", "wave"], ["SGLang", "code"], ["TensorRT-LLM", "grid"], ["PyTorch", "clock"], ["Docker", "docker"], ["WebRTC", "video"], ["WebSocket", "socket"], ["Hugging Face", "person"], ["Triton", "shield"]];
const HERO_WORDS = ["The", "Session", "Layer", "Behind", "Realtime", "AI"];

const FAQ = [
  ["What is Semafore?", "A session cloud for stateful realtime AI. You bring a container that serves WebSocket, WebRTC or streaming HTTP sessions, and Semafore runs it as a production endpoint with admission, recycling and per-minute metering."],
  ["Do I need to change my model or engine?", "No. Semafore never asks what engine or architecture is inside. If your server accepts sessions on a port, it can run here. An app.json file says which port, which GPU and how many sessions a worker can hold."],
  ["How is this different from serverless GPU inference?", "Serverless platforms scale per request. Semafore scales per session: a connection holds a slot until it ends, and graceful worker replacement waits for sessions to end. Crashes and network failures can interrupt a session; clients must handle disconnects."],
  ["Which GPUs can I use?", "CPU for testing, and GPU types such as L4, L40S and H100 for production. You choose per app with one flag."],
  ["How am I billed?", "Per session-minute on the hardware your app runs on. The console shows usage and spend by app and by day."],
  ["Can I deploy from CI?", "Yes. Create a scoped service key in the console and set SEMA_API_KEY in your pipeline instead of signing in."],
] as const;
const FOOTER: readonly [string, readonly [string, string][]][] = [
  ["Product", [["Platform", "#platform"], ["Pricing", "#pricing"], ["Security", "#security"]]],
  ["Use cases", [["Voice agents", "#top"], ["World models", "#top"], ["Realtime video", "#top"], ["Robotics", "#top"]]],
  ["Developers", [["Docs", DOCS_ORIGIN], ["Quickstart", `${DOCS_ORIGIN}/quickstart`], ["CLI reference", `${DOCS_ORIGIN}/cli`], ["Sign in", "/login"], ["Console", "/"]]],
  ["Company", [["About", "#faq"], ["Contact", "#faq"]]],
  ["Legal", [["Terms of Service", "#faq"], ["Privacy Policy", "#faq"]]],
];

function Nav() {
  return (
    <header className="mk-nav mk-wrap">
      <div className="mk-nav-in">
        <a className="brand" href="#top" aria-label={`${BRAND} home`}>
          <BrandMark />
          <span className="brand-name">{BRAND}</span>
        </a>
        <nav className="mk-links" aria-label="Main">
          <a href="#platform">Product</a>
          <a href="#pricing">Pricing</a>
          <a href={DOCS_ORIGIN}>Docs</a>
          <a href="#security">Security</a>
          <a href="#faq">FAQ</a>
        </nav>
        <div className="mk-nav-cta">
          <ConsoleLink className="btn btn-sm btn-ghost" to="/login">
            Sign in
          </ConsoleLink>
          <ConsoleLink className="btn btn-sm btn-primary" to="/signup">
            Start building <span className="mk-arrow">→</span>
          </ConsoleLink>
        </div>
      </div>
    </header>
  );
}

function Hero() {
  return (
    <section className="mk-sec" aria-labelledby="mk-hero-title">
      <div className="mk-ticker">
        <span className="mk-num">01</span>
        <Ticker />
      </div>
      <span className="mk-corner" style={{ top: 48 }} />
      <div className="mk-hero">
        <h1 id="mk-hero-title">
          {HERO_WORDS.map((w, i) => (
            <span key={w}>
              <span className={`mk-w${w === "Realtime" ? " mk-w-accent" : ""}`} style={{ animationDelay: `${i * 0.08}s` }}>
                {w}
              </span>{" "}
            </span>
          ))}
        </h1>
        <p className="mk-lede">
          Bring a stateful realtime model: voice, video, a world model. {BRAND} turns it into a production session endpoint and gets the most reliable
          session-minutes out of every GPU.
        </p>
        <div className="mk-ctas">
          <ConsoleLink className="btn btn-primary" to="/signup">
            Start building <span className="mk-arrow">→</span>
          </ConsoleLink>
          <a className="btn" href="#journey">
            See how it works
          </a>
          <InstallChip />
        </div>
        <p className="mk-small">
          Running a large fleet? Email us at <span className="mono">{SALES_EMAIL}</span>
        </p>
      </div>
      <Skyline cols={10} layouts={HERO_LAYOUTS} tags={HERO_TAGS} />
    </section>
  );
}

function WorksWith() {
  const row = ENGINES.map(([name, glyph]) => (
    <span key={name} className="mk-logo">
      <Glyph name={glyph} size={18} /> {name}
    </span>
  ));
  return (
    <section className="mk-sec">
      <SectionHead num="02" label="Works with" />
      <div className="mk-pad mk-split">
        <p className="mk-reveal" style={{ fontSize: 17, maxWidth: "30ch" }}>
          Runs the engines and protocols your realtime model already uses.
        </p>
        <a className="mk-reveal mk-d1" href="#platform">
          Bring any container →
        </a>
      </div>
      <div className="mk-marquee" aria-label="Engines and protocols">
        <div className="mk-marquee-track">
          {row}
          <span aria-hidden="true" style={{ display: "contents" }}>
            {row}
          </span>
        </div>
      </div>
    </section>
  );
}

function Metrics() {
  return (
    <section className="mk-sec">
      <SectionHead num="03" label="Time to live" />
      <div className="mk-metrics">
        <div style={{ display: "grid", gap: 16, alignContent: "start" }}>
          <h2 className="mk-h2 mk-reveal">
            Scale with <em>session-aware draining</em>
          </h2>
          <p className="mk-lede mk-reveal mk-d1">
            Each client gets its own slot on a worker. Graceful worker retirement waits for sessions to finish; faults can still interrupt them, and you pay for the minutes people
            spend talking to your model.
          </p>
        </div>
        <div style={{ display: "grid", alignContent: "end", justifyItems: "end" }}>
          <div className="mk-big mk-scan">
            <CountUp to={10} />
            <small> min</small>
          </div>
          <span className="mk-label" style={{ marginTop: 12 }}>
            From install to a live endpoint · CPU echo template
          </span>
        </div>
      </div>
      <div className="mk-stats">
        <Stat glyph="file" gradient="linear-gradient(135deg,#6ea8f2,#f2b544)" value="1 file" text={<>A container and one <span className="mono">app.json</span> describe the whole app.</>} />
        <Stat glyph="code" gradient="linear-gradient(135deg,#f2b544,#ee8a45)" value="0 lines" text="of engine code changed. We never ask what runs inside." />
        <Stat glyph="clock" gradient="linear-gradient(135deg,#ee8a45,#e5533d)" value="per minute" text="Metered in session-minutes, not idle GPU-hours." />
      </div>
    </section>
  );
}

function Stat({ glyph, gradient, value, text }: { glyph: GlyphName; gradient: string; value: string; text: React.ReactNode }) {
  return (
    <div className="mk-stat mk-reveal">
      <span className="mk-ico" style={{ background: gradient }}>
        <Glyph name={glyph} size={20} stroke={1.8} />
      </span>
      <span className="mk-stat-v">{value}</span>
      <span className="mk-stat-k">{text}</span>
    </div>
  );
}

const FEATURES = [
  ["Session-minute metering", "Every minute is tied to a session you can inspect."],
  ["Spend limits", "Budgets per organization and per app, with alerts before you reach them."],
  ["CPU sandbox", "Build and test the echo template before you pick a GPU."],
  ["Fleet pricing", "Committed capacity for teams serving at scale."],
] as const;

function Pricing() {
  return (
    <section className="mk-sec" id="pricing">
      <SectionHead num="08" label="Pricing" />
      <div className="mk-pad" style={{ paddingBottom: 0 }}>
        <div style={{ display: "grid", gap: 14 }}>
          <h2 className="mk-h2 mk-reveal" style={{ maxWidth: "16ch" }}>
            Pay only for the sessions you serve
          </h2>
          <p className="mk-lede mk-reveal mk-d1">Billed per session-minute on the hardware your app needs. No seat fees, no reserved capacity to start.</p>
        </div>
        <PriceEstimator />
      </div>
      <div className="mk-features">
        {FEATURES.map(([title, body]) => (
          <div key={title} className="mk-feat">
            <span>
              <Check />
            </span>
            <div>
              <strong>{title}</strong>
              <span>{body}</span>
            </div>
          </div>
        ))}
      </div>
    </section>
  );
}

const BADGES: readonly [string, GlyphName, string][] = [
  ["Single sign-on", "person", "Your identity provider for the console and CLI."],
  ["Audit log", "doc", "Every key, deploy and role change, attributed."],
  ["Scoped keys", "key", "Service keys limited to the apps and actions they need."],
  ["Private network", "lock", "Workers are reachable only through the gateway."],
];

function Security() {
  return (
    <section className="mk-sec mk-light" id="security">
      <SectionHead num="09" label="Security" />
      <div className="mk-pad mk-center">
        <h2 className="mk-h2 mk-reveal" style={{ maxWidth: "18ch" }}>
          Built for longer realtime sessions
        </h2>
        <p className="mk-lede mk-reveal mk-d1">Access control and traceability are part of the platform, not an add-on tier.</p>
        <div className="mk-badges mk-reveal mk-d2">
          {BADGES.map(([title, glyph, body]) => (
            <div key={title} className="mk-badge">
              <span className="mk-label">◆ {title}</span>
              <span className="mk-seal">
                <Glyph name={glyph} size={34} stroke={1.3} />
              </span>
              <p>{body}</p>
            </div>
          ))}
        </div>
        <div className="mk-secfoot mk-reveal mk-d3">
          <span>Compliance reports are on the roadmap. Ask us for the current security overview.</span>
          <span className="mono">{SALES_EMAIL}</span>
        </div>
      </div>
    </section>
  );
}

function Faq() {
  return (
    <section className="mk-sec" id="faq">
      <SectionHead num="11" label="FAQ" />
      <div className="mk-pad mk-center">
        <h2 className="mk-h2 mk-reveal">Frequently asked questions</h2>
        <p className="mk-lede mk-reveal mk-d1">What teams ask before they move a realtime model onto {BRAND}.</p>
        <div className="mk-faq mk-reveal mk-d2">
          {FAQ.map(([q, a], i) => (
            <details key={q} open={i === 1}>
              <summary>
                {q} <i>+</i>
              </summary>
              <p>{a}</p>
            </details>
          ))}
        </div>
      </div>
    </section>
  );
}

function Footer() {
  const [joined, setJoined] = useState(false);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    setJoined(true);
  };
  return (
    <footer>
      <section className="mk-sec">
        <SectionHead num="12" label="Get started" />
        <div className="mk-cta">
          <div className="mk-cta-art">
            <Skyline cols={6} layouts={CTA_LAYOUTS} tags={CTA_TAGS} />
          </div>
          <div className="mk-cta-copy">
            <BrandMark />
            <h2 className="mk-h2 mk-scan mk-reveal">Give your model a session layer</h2>
            <p className="mk-lede mk-reveal mk-d1">Bring a container and serve long realtime sessions with explicit capacity and recovery behavior.</p>
            <ConsoleLink className="btn btn-primary mk-reveal mk-d2" to="/signup">
              Start building <span className="mk-arrow">→</span>
            </ConsoleLink>
          </div>
        </div>
      </section>
      <div className="mk-foot-grid">
        {FOOTER.map(([heading, links]) => (
          <div key={heading}>
            <h4>{heading}</h4>
            {links.map(([label, href]) =>
              href.startsWith("/") ? (
                <ConsoleLink key={label} to={href}>
                  {label}
                </ConsoleLink>
              ) : (
                <a key={label} href={href}>
                  {label}
                </a>
              ),
            )}
          </div>
        ))}
      </div>
      <div className="mk-foot-mid">
        <div>
          <span className="brand">
            <BrandMark />
            <span className="brand-name">{BRAND}</span>
          </span>
          <p>The session layer for realtime AI.</p>
        </div>
        {joined ? (
          <p className="mk-small">Thanks. Product updates aren't being sent yet; email {SALES_EMAIL} to hear from us sooner.</p>
        ) : (
          <form className="mk-ctas" onSubmit={submit}>
            <input id="mk-updates" className="input" type="email" placeholder="Your work email" aria-label="Email for product updates" required style={{ width: 240, maxWidth: "52vw" }} />
            <button className="btn btn-sm btn-primary" type="submit">
              Get updates
            </button>
          </form>
        )}
      </div>
      <div className="mk-word" aria-hidden="true">
        {BRAND}
      </div>
      <div className="mk-foot-bot">
        <span className="mk-label">© 2026 {BRAND}</span>
        <span className="mk-label mk-status">semafore.app</span>
      </div>
    </footer>
  );
}

/** The public landing page at semafore.app. */
export function Landing() {
  const root = useRef<HTMLDivElement>(null);
  const reduced = useReducedMotion();
  useReveal(root, !reduced);
  useEffect(() => {
    const previous = document.title;
    document.title = `${BRAND} · The session layer for realtime AI`;
    return () => {
      document.title = previous;
    };
  }, []);
  return (
    <div className="mk" ref={root}>
      <Nav />
      <main className="mk-wrap" id="top">
        <div className="mk-frame">
          <Hero />
          <WorksWith />
          <Metrics />
          <Challenge />
          <Platform />
          <Benchmark />
          <Architecture />
          <Pricing />
          <Security />
          <section className="mk-sec mk-light" id="journey">
            <SectionHead num="10" label="Developer journey" />
            <Journey />
          </section>
          <Faq />
          <Footer />
        </div>
      </main>
    </div>
  );
}
