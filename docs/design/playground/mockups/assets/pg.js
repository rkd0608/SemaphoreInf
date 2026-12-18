// Renders the shared Plan 39 pieces into static mockup pages:
//   <div data-model-head="qwen3-omni" data-tab="playground" data-viewer="strict|paying|anon"></div>
//   <div data-session="live" data-target="catalog|app|test|duplex" data-regime="strict|paying"></div>
// The session state can be overridden with ?s=<state> in the URL, so one page shows every state.
// Icons are written as <i data-icon>, expanded afterwards by shell.js.

const MODELS = {
  "qwen3-omni": {
    name: "Qwen3-Omni",
    id: "qwen/qwen3-omni",
    rev: "2026-12-17",
    tagline: "Speech in, speech out. Listens, reasons and answers in one model, in 10 voices.",
    licence: ["good", "Commercial · Apache-2.0"],
    temp: ["warm", "Warm · instant"],
    engine: "vLLM-Omni 0.34 (stock engine)",
    price: "$0.06",
    mode: "turn",
    voices: ["Chelsie", "Ethan", "Aiden", "Serena"],
  },
  personaplex: {
    name: "PersonaPlex 7B",
    id: "nvidia/personaplex-7b",
    rev: "2026-12-17",
    tagline: "Full-duplex conversation: listens while it talks and can be interrupted mid-sentence.",
    licence: ["warn", "Licence under review · playground and benchmarks only"],
    temp: ["cold", "Starts on request · ~20 min"],
    engine: "Lab reference code",
    price: "$0.06",
    mode: "duplex",
    voices: ["NATF2 (persona)", "NATM1 (persona)"],
  },
  "qwen25-omni": {
    name: "Qwen2.5-Omni 7B",
    id: "qwen/qwen2.5-omni-7b",
    rev: "2026-12-10",
    tagline: "A smaller omni model on one GPU. Sample entry for the scale-to-zero preview tier.",
    licence: ["good", "Commercial · Apache-2.0"],
    temp: ["cold", "Asleep · starts in ~20 min"],
    engine: "vLLM-Omni 0.34 (stock engine)",
    price: "$0.03",
    mode: "turn",
    voices: ["Chelsie", "Ethan"],
  },
  "fake-turn": {
    name: "Fake turn model",
    id: "semafore/fake-turn",
    rev: "2026-12-17",
    tagline: "A CPU fake that speaks the full protocol. For keys, errors, drains and billing cut-offs in tests.",
    licence: ["outline", "Test mode only"],
    temp: ["warm", "CPU · always on"],
    engine: "Semafore CPU fake",
    price: "$0.00",
    mode: "turn",
    voices: ["tone-a", "tone-b"],
  },
};

function statusLine(m) {
  if (m.id.startsWith("semafore/")) return `<div class="pg-status-line"><span><b>Test fake</b></span><span>CPU, no GPU</span><span>free, rate-limited</span><span>revision ${m.rev}</span><span>deterministic outcomes with <span class="mono">simulate</span></span></div>`;
  return `<div class="pg-status-line"><span><b>Preview</b></span><span>${m.engine}</span><span>no SLA</span><span>revision <span class="mono">${m.rev}</span></span><span>may be withdrawn with 30 days' notice</span></div>`;
}

function modelHead(el) {
  const m = MODELS[el.dataset.modelHead];
  const tab = el.dataset.tab ?? "playground";
  const viewer = el.dataset.viewer ?? "strict";
  const nc = m.licence[0] === "warn";
  const test = m.id.startsWith("semafore/");
  const temp = el.dataset.temp ? el.dataset.temp.split("|") : m.temp;
  const actions =
    viewer === "anon"
      ? `<a class="btn btn-primary" href="#"><i data-icon="mic" data-size="15"></i>Sign up to talk · $5 free</a>`
      : nc
        ? `<button class="btn" type="button" disabled title="Not licensed for API use"><i data-icon="code" data-size="15"></i>Get code</button><button class="btn btn-primary" type="button" disabled><i data-icon="lock" data-size="15"></i>API not available</button>`
        : `<a class="btn" href="07c-get-code.html"><i data-icon="code" data-size="15"></i>Get code</a><a class="btn btn-primary" href="07d-api-key.html"><i data-icon="plus" data-size="15"></i>Create ${test ? "test " : ""}API key</a>`;
  const tabs = [
    ["overview", "Overview"],
    ["playground", "Playground"],
    ["api", "API"],
    ["benchmarks", "Benchmarks"],
  ]
    .map(([id, label]) => `<a href="#" class="tab${id === tab ? " active" : ""}">${label}${id === "api" && nc ? ` <i data-icon="lock" data-size="12"></i>` : ""}</a>`)
    .join("");
  el.outerHTML = `<header class="page-head">
      <div>
        <div class="eyebrow"><a href="01-catalog.html">Models</a> <i data-icon="right" data-size="12"></i> <span class="mono">${m.id}</span></div>
        <h1 class="page-title" style="display:flex;align-items:center;gap:14px;flex-wrap:wrap">${m.name}
          <span class="badge" data-tone="${test ? "warn" : "info"}">${test ? "Test" : "Preview"}</span>
          <span class="badge" data-tone="${m.licence[0]}" data-plain>${m.licence[1]}</span>
          <span class="pg-temp" data-temp="${temp[0]}"><i></i>${temp[1]}</span>
        </h1>
        <p class="page-sub">${m.tagline}</p>
        ${statusLine(m)}
      </div>
      <div class="head-actions">${actions}</div>
    </header>
    <nav class="tabs" aria-label="Model sections">${tabs}</nav>`;
}

// ── Session ─────────────────────────────────────────────

const STEPS = ["Credit check", "Queue", "Start model", "Connect", "Live", "Ended"];
const STEP_OF = { ready: -1, mic: -1, queued: 1, warming: 2, connecting: 3, live: 4, low: 4, ended: 5, paused: -1, refused: 0 };

function steps(state) {
  const at = STEP_OF[state] ?? -1;
  return `<ol class="pg-steps" aria-label="Session progress">${STEPS.map((s, i) => {
    const st = i < at || (state === "ended" && i === at) ? "done" : i === at ? "now" : "";
    const free = i >= 1 && i <= 3 ? ` <span class="free">free</span>` : "";
    return `<li data-s="${st}"><i></i>${s}${free}</li>`;
  }).join("")}</ol>`;
}

const STATE_COPY = {
  ready: ["Ready", "Billing starts when the model answers"],
  mic: ["Microphone blocked", "Allow it to talk, or type instead"],
  queued: ["Queued", "Position 2 · about 40 s · free"],
  warming: ["Attaching a replica", "About 15 s · free"],
  connecting: ["Connecting", "WebRTC · TURN relay · free"],
  live: ["Live", "Hands-free · server VAD"],
  low: ["Live · ending soon", "Session limit in 0:48"],
  ended: ["Ended", "max_duration · 5:00"],
  paused: ["Paused", "Free playground closed for today"],
};

function meter(state, target, regime) {
  const live = state === "live" || state === "low" || state === "ended";
  const [name, sub] = STATE_COPY[state] ?? ["", ""];
  const dot = state === "low" ? "live" : state === "ended" ? "ended" : state === "mic" || state === "paused" ? "error" : state;
  const t = state === "low" ? "4:12" : state === "ended" ? "5:00" : live ? "2:14" : "0:00";
  const cost = state === "low" ? "0.252" : state === "ended" ? "0.300" : live ? "0.134" : "0.000";
  const credit = regime === "paying" ? (document.body.dataset.credit ?? "18.40") : state === "low" ? "0.31" : state === "ended" ? "4.70" : live ? "4.87" : "5.00";
  const cap = regime === "paying" ? "60:00" : "5:00";
  const end = live && state !== "ended" ? `<div class="pg-end"><button class="btn btn-danger" type="button"><i data-icon="x" data-size="14"></i>End</button></div>` : `<div class="pg-end"><span class="pg-mini">${state === "ended" ? "Ended" : "Not started"}</span></div>`;
  const billing =
    target === "app"
      ? `<div><span class="lbl">Replica</span><span class="val">$12.80<small>/h</small></span><span class="sub">2× H100 · running · billed to your app</span></div>`
      : target === "test"
        ? `<div><span class="lbl">Cost (test ledger)</span><span class="val">$${cost}</span><span class="sub">fake ledger · nothing billed</span></div>`
        : `<div><span class="lbl">Cost so far</span><span class="val ph">$${cost}</span><span class="sub">at <span class="ph">$0.06</span>/min · per second</span></div>`;
  const creditCell =
    target === "app"
      ? `<div><span class="lbl">This session</span><span class="val">$0<small>per minute</small></span><span class="sub">sessions on your own app aren't charged</span></div>`
      : `<div><span class="lbl">Credit left</span><span class="val" ${state === "low" ? 'style="color:var(--warn)"' : ""}>$${credit}</span>
          <div class="meter" data-level="${state === "low" ? "high" : ""}"><span style="width:${Math.min(100, Math.round((Number(credit) / (regime === "paying" ? 25 : 5)) * 100))}%"></span>${regime === "strict" ? `<span class="cut" style="left:0" title="Cut-off"></span>` : ""}</div>
          <span class="sub">${regime === "strict" ? "session stops at $0.00" : "may go to −$25, then stops"}</span></div>`;
  return `<div class="pg-meterbar" role="status" aria-live="polite">
    <div class="pg-state" data-state="${dot}"><span class="pg-state-dot"></span><span><span class="pg-state-name">${name}</span><br/><span class="pg-state-sub">${sub}</span></span></div>
    <div><span class="lbl">Connected</span><span class="val">${t}<small>/ ${cap}</small></span><span class="sub">${regime === "paying" ? "API session cap" : "playground session cap"}</span></div>
    ${billing}
    ${creditCell}
    <div><span class="lbl">First audio</span><span class="val">${live ? "388" : "—"}<small>ms</small></span><span class="sub">${live ? "last turn · median 402 ms" : "per turn, from semafore.latency"}</span></div>
    <div><span class="lbl">Network RTT</span><span class="val">${live ? "38" : "—"}<small>ms</small></span><span class="sub">your browser ↔ Semafore</span></div>
    ${end}
  </div>`;
}

function talkCard(state, target, m) {
  const duplex = m.mode === "duplex";
  if (state === "ready")
    return `<section class="card" data-mtab="talk"><div class="pg-talk">
      <button class="pg-talk-btn" type="button" aria-label="Start session"><i data-icon="mic" data-size="38"></i></button>
      <div class="pg-talk-label">Start talking</div>
      <p class="pg-talk-hint">Your browser will ask for the microphone. ${duplex ? "Use headphones: this model listens while it talks." : "Headphones help, but echo cancellation is on."}<br/>Queueing and warm-up are free; the clock starts when the model answers.</p>
      <div class="segmented" role="group" aria-label="Input mode"><button type="button" aria-pressed="true">Hands-free</button><button type="button" ${duplex ? "disabled" : ""}>Push to talk <span class="pg-kbd">Space</span></button></div>
      <a class="pg-mini pg-link" href="#">Type instead</a>
    </div></section>`;
  if (state === "mic")
    return `<section class="card" data-mtab="talk"><div class="pg-talk">
      <button class="pg-talk-btn" type="button" disabled aria-label="Microphone blocked"><i data-icon="micoff" data-size="38"></i></button>
      <div class="pg-talk-label">The browser blocked the microphone</div>
      <div class="notice" data-tone="warn" style="width:100%"><i data-icon="alert"></i><div><strong>Nothing was charged; no session was opened.</strong> Click the lock icon in the address bar, set <b>Microphone</b> to <b>Allow</b>, then try again. On iPhone: Settings → Safari → Microphone.</div></div>
      <div class="pg-row"><button class="btn btn-primary" type="button"><i data-icon="refresh" data-size="14"></i>Try again</button><button class="btn" type="button">Type to the model instead</button></div>
      <p class="pg-talk-hint">Typing works because this model accepts text input (<span class="mono">supports_text_input</span>). Replies still come back as speech.</p>
    </div></section>`;
  if (state === "queued" || state === "warming" || state === "connecting") {
    const phases = {
      queued: [["Credit check", "done", "$5.00 free"], ["Waiting for a free slot", "now", "position 2"], ["Attach replica", "", ""], ["Connect (WebRTC)", "", ""]],
      warming: [["Credit check", "done", "$5.00 free"], ["Slot found", "done", "0:21"], ["Attach replica", "now", "~15 s"], ["Connect (WebRTC)", "", ""]],
      connecting: [["Credit check", "done", "$5.00 free"], ["Slot found", "done", "0:21"], ["Replica attached", "done", "0:09"], ["Connect: ICE via TURN", "now", "1.2 s"]],
    }[state];
    const title = { queued: "You're in the queue", warming: "Getting a replica ready", connecting: "Connecting your microphone" }[state];
    const body = {
      queued: "All warm replicas are busy. Paying customers are admitted first, so your place can move back. Waiting costs nothing.",
      warming: "A warm replica was free; it is being attached to your session. Nothing is charged until the model sends its first event.",
      connecting: "Setting up a WebRTC call with the browser's echo cancellation, noise suppression and auto gain. If your network blocks UDP we relay through TURN.",
    }[state];
    return `<section class="card" data-mtab="talk"><div class="pg-wait-main" style="padding:22px">
      <h3 style="font-family:var(--font-display);font-weight:400;font-size:28px;line-height:1.1">${title}</h3>
      <p class="muted">${body}</p>
      ${state === "queued" ? `<div class="pg-big-num">2<small>in line · about 40 s</small></div>` : `<div class="pg-progress"><span style="width:${state === "warming" ? 55 : 85}%"></span></div>`}
      <ul class="pg-phases">${phases.map(([n, s, t]) => `<li data-s="${s}"><i></i><span>${n}</span><span class="t">${t}</span></li>`).join("")}</ul>
      <div class="pg-row"><button class="btn" type="button">Cancel</button><span class="pg-mini">Cancelling now costs $0.00.</span></div>
    </div></section>`;
  }
  if (state === "ended") return ended(target);
  if (state === "paused") return "";
  const speaking = state === "live";
  return `<section class="card" data-mtab="talk"><div class="pg-talk">
    <button class="pg-talk-btn" type="button" data-on="${speaking ? "speaking" : "true"}" aria-label="Mute"><i data-icon="${speaking ? "headphones" : "mic"}" data-size="38"></i></button>
    <div class="pg-talk-label">${speaking ? "Model is speaking — talk to interrupt" : "Listening…"}</div>
    <div class="pg-wave" style="width:100%" data-bars="72" data-seed="live" data-pattern="uuuuuuuu...mmmmmmmmmmmmmm"></div>
    <div class="pg-level"><i data-icon="mic" data-size="13"></i><div class="meter"><span style="width:${speaking ? 8 : 62}%"></span></div><span>${speaking ? "you: quiet" : "you"}</span></div>
    <div class="pg-row"><button class="btn btn-sm" type="button"><i data-icon="micoff" data-size="13"></i>Mute</button><div class="segmented" role="group" aria-label="Input mode"><button type="button" aria-pressed="true">Hands-free</button><button type="button">Push to talk</button></div></div>
    ${state === "low" ? `<div class="notice" data-tone="warn" style="width:100%"><i data-icon="clock"></i><div><strong>This session ends in 0:48</strong> (5-minute playground limit). You can start another right after; today you have 17:46 of 30 minutes left.</div></div>` : `<p class="pg-talk-hint">Idle for 60 s with no sound from you ends the session.</p>`}
  </div></section>`;
}

function ended(target) {
  return `<section class="card" data-mtab="talk"><div class="pg-ended">
    <div class="pg-reason"><span class="pg-reason-icon"><i data-icon="clock" data-size="18"></i></span>
      <div><h3>Session ended: 5-minute limit</h3><p>Free-credit sessions last up to 5 minutes. Start another whenever you like; you have 12:46 of today's 30 minutes left. <span class="mono faint">end_reason: max_duration · close 1008</span></p></div></div>
    <div class="pg-summary">
      <div><b>5:00</b>connected</div><div><b class="ph">$0.300</b>charged</div><div><b>9</b>turns</div><div><b>402 ms</b>median first audio</div><div><b>38 ms</b>median RTT</div>
    </div>
    <div class="pg-row">
      <button class="btn btn-primary" type="button"><i data-icon="mic" data-size="14"></i>New session</button>
      <a class="btn" href="07c-get-code.html"><i data-icon="code" data-size="14"></i>Get code for this session</a>
      <button class="btn" type="button"><i data-icon="download" data-size="14"></i>Recording (WAV)</button>
      <button class="btn" type="button"><i data-icon="download" data-size="14"></i>Transcript + events (JSON)</button>
      <button class="btn btn-ghost" type="button"><i data-icon="copy" data-size="14"></i>Copy as test case</button>
    </div>
  </div></section>`;
}

const TURNS = [
  ["user", "Hi! Can you help me plan a three-day trip to Lisbon on a small budget?", ""],
  ["model", "Of course. Lisbon is great on a budget: day one, walk Alfama and catch the free viewpoint at Senhora do Monte…", "412"],
  ["user", "Wait — actually, I'm going in February. Is that a bad time?", ""],
  ["model", "February is quiet and mild, around fifteen degrees, and flights are cheap. Bring a rain jacket", "388", true],
  ["user", "Great. What about getting from the airport?", ""],
  ["model", "Take the red metro line from the airport; it's about two euros and runs until one in the morning.", "396"],
];

function transcript(state, target) {
  const ref = { app: "support-voice (your app)", test: "semafore/fake-turn@2026-12-17" }[target] ?? "qwen/qwen3-omni@2026-12-17";
  const who = { app: "support-voice", test: "fake-turn" }[target] ?? "Qwen3-Omni";
  if (["ready", "mic", "queued", "warming", "connecting", "paused"].includes(state))
    return `<section class="card" data-mtab="talk transcript"><header class="card-head"><h2 class="card-title">Transcript</h2><span class="card-note">from the model's transcript events</span></header>
      <div class="empty" style="padding:30px 18px"><p>What you and the model say appears here, turn by turn, with each turn's first-audio latency.</p></div></section>`;
  const rows = TURNS.map(([role, text, lat, cut], i) => {
    const last = i === TURNS.length - 1 && state !== "ended";
    return `<div class="pg-turn" data-role="${role}" ${cut ? 'data-cut="true"' : ""} ${last ? 'data-live="true"' : ""}>
      <span class="who">${role === "user" ? "You" : who} ${lat ? `<span class="lat">first audio <b>${lat} ms</b></span>` : ""}</span>
      <div class="bubble">${text}</div></div>`;
  }).join("");
  const tail =
    state === "low"
      ? `<div class="pg-sysline" data-tone="warn">semafore.session.going_away · max_duration · 60 s left</div>`
      : state === "ended"
        ? `<div class="pg-sysline">Session ended · 5:00 · max_duration</div>`
        : "";
  return `<section class="card" data-mtab="talk transcript"><header class="card-head"><h2 class="card-title">Transcript</h2><span class="card-note">input transcription: on</span></header>
    <div class="pg-transcript"><div class="pg-sysline">Connected · ${ref} · voice Chelsie</div>${rows}${tail}</div></section>`;
}

function events(state, target) {
  const model = target === "app" ? "support-voice" : target === "test" ? "semafore/fake-turn@2026-12-17" : "qwen/qwen3-omni@2026-12-17";
  const pre = [
    ["00:00.000", "out", "POST /console/v1/playground/grants", "201 · sg_…9f2c"],
    ["00:00.081", "out", `POST /v1/realtime/calls?model=${model}`, "SDP offer"],
  ];
  if (state === "queued") pre.push(["00:00.140", "in", "queue: position 2", "Retry-After 20", "warn"]);
  if (state === "warming" || state === "connecting") pre.push(["00:21.302", "in", "admitted · replica attaching", ""]);
  if (state === "connecting") pre.push(["00:30.114", "in", "201 SDP answer · ice: turn.semafore.app", ""]);
  const live = [
    ...pre,
    ["00:30.880", "in", "session.created", "mode=turn · clock starts"],
    ["00:30.902", "out", "session.update", "voice, instructions, turn_detection"],
    ["00:30.941", "in", "session.updated", "effective values"],
    ["00:33.210", "in", "input_audio_buffer.speech_started", ""],
    ["00:36.004", "in", "input_audio_buffer.speech_stopped", ""],
    ["00:36.010", "in", "input_audio_buffer.committed", ""],
    ["00:36.031", "in", "response.created", ""],
    ["00:36.422", "in", "response.output_audio.delta", "×41"],
    ["00:36.430", "in", "response.output_audio_transcript.delta", "×17"],
    ["00:41.950", "in", "response.done", "audio 5.4 s"],
    ["00:41.952", "in", "semafore.latency", "first_audio 412 ms", "sem", true],
    ["01:58.320", "in", "input_audio_buffer.speech_started", "barge-in"],
    ["01:58.331", "out", "response.cancel", ""],
    ["01:58.360", "in", "response.done", "status=cancelled"],
    ["02:14.004", "in", "semafore.latency", "first_audio 388 ms", "sem"],
  ];
  let list = ["queued", "warming", "connecting"].includes(state) ? pre : ["ready", "mic", "paused"].includes(state) ? [] : live;
  if (state === "low")
    list = [...live, ["03:41.010", "in", "semafore.credits.low", "time_left 1:38", "sem"], ["04:00.000", "in", "semafore.session.going_away", "max_duration · 60 s", "semwarn"]];
  if (state === "ended")
    list = [...live, ["04:00.000", "in", "semafore.session.going_away", "max_duration · 60 s", "semwarn"], ["05:00.000", "in", "close 1008", "max_duration", "bad"]];
  if (state === "mic") list = [["00:00.000", "out", "getUserMedia({audio})", "NotAllowedError", "bad"]];
  const rows = list
    .map(([t, dir, name, meta, tone, open]) => {
      const sem = tone && tone.startsWith("sem");
      const json = open
        ? `<pre>{ "type": "semafore.latency",\n  "event_id": "ev_7c1…",\n  "response_id": "resp_02",\n  "first_audio_ms": 412,\n  "turn_ms": 5920 }</pre>`
        : "";
      return `<li data-dir="${dir}" ${sem ? 'data-sem="true"' : ""} ${tone === "warn" || tone === "semwarn" ? 'data-tone="warn"' : ""} ${tone === "bad" ? 'data-tone="bad"' : ""} ${open ? 'class="open"' : ""}>
        <span class="t">${t}</span><span class="dir">${dir === "out" ? "→" : "←"}</span><span class="name">${name}${open ? "" : ` <span class="meta">${meta}</span>`}</span>${json}</li>`;
    })
    .join("");
  return `<section class="card" data-mtab="events"><header class="card-head"><h2 class="card-title">Events</h2><span class="card-note">${list.length} · raw JSON on click</span></header>
    <div class="pg-filter"><button aria-pressed="true">All</button><button>Client →</button><button>Server ←</button><button>semafore.*</button><button>Errors</button><button>Hide audio deltas</button></div>
    ${rows ? `<ul class="pg-events">${rows}</ul>` : `<div class="empty" style="padding:28px 18px"><p>Every client and server event appears here as raw JSON. Platform events (<span class="mono">semafore.*</span>) are highlighted.</p></div>`}</section>`;
}

function controls(state, target, regime, m) {
  const locked = ["live", "low", "queued", "warming", "connecting"].includes(state);
  const lock = locked ? `<span class="pg-lock"><i data-icon="lock" data-size="11"></i>locked for this session</span>` : "";
  const duplex = m.mode === "duplex";
  const turn = duplex
    ? `<div class="field"><span>Turn taking</span><p class="pg-mini">This is a full-duplex model: it decides when to speak (<span class="mono">semafore_model</span>). There are no turn controls to set.</p></div>`
    : `<div class="field"><span class="pg-spread">Turn detection ${lock}</span>
        <div class="segmented" role="group"><button aria-pressed="true">Server</button><button>Semantic</button><button>Manual</button></div></div>
       <div class="pg-slider"><div class="pg-spread"><span>Threshold</span><span>0.50</span></div><input class="pg-range" type="range" value="50" ${locked ? "disabled" : ""}/></div>
       <div class="pg-slider"><div class="pg-spread"><span>Silence before reply</span><span>500 ms</span></div><input class="pg-range" type="range" value="35" ${locked ? "disabled" : ""}/></div>
       <div class="pg-slider"><div class="pg-spread"><span>Prefix padding</span><span>300 ms</span></div><input class="pg-range" type="range" value="30" ${locked ? "disabled" : ""}/></div>`;
  const limits =
    target === "app"
      ? `<div><div class="pg-spread"><span>Session limit (app spec)</span><b>30:00</b></div></div><div><div class="pg-spread"><span>Idle limit (app spec)</span><b>120 s</b></div></div><div><div class="pg-spread"><span>Replicas ready</span><b>1 of 2</b></div><div class="meter"><span style="width:50%"></span></div></div>`
      : target === "test"
        ? `<div><div class="pg-spread"><span>Test sessions</span><b>free</b></div></div><div><div class="pg-spread"><span>Rate limit</span><b>10 sessions / min</b></div></div>`
        : regime === "paying"
          ? `<div><div class="pg-spread"><span>This session</span><b>${{ live: "2:14", low: "4:12", ended: "5:00" }[state] ?? "0:00"} of 60:00</b></div><div class="meter"><span style="width:${{ live: 4, low: 7, ended: 8 }[state] ?? 0}%"></span></div></div><div><div class="pg-spread"><span>Your org's live sessions</span><b>3 of 20</b></div></div><div><div class="pg-spread"><span>Your playground sessions</span><b>1 of 1</b></div></div>`
          : `<div><div class="pg-spread"><span>This session</span><b>${{ ended: "5:00", low: "4:12", live: "2:14" }[state] ?? "0:00"} of 5:00</b></div><div class="meter" data-level="${state === "low" ? "high" : ""}"><span style="width:${{ ended: 100, low: 84, live: 45 }[state] ?? 0}%"></span></div></div>
             <div><div class="pg-spread"><span>Today</span><b>${new URLSearchParams(location.search).get("welcome") ? "0:00" : state === "ended" ? "17:14" : "12:28"} of 30:00</b></div><div class="meter"><span style="width:${new URLSearchParams(location.search).get("welcome") ? 0 : state === "ended" ? 57 : 42}%"></span></div></div>
             <div><div class="pg-spread"><span>Live sessions</span><b>1 of 1</b></div></div>
             <div><div class="pg-spread"><span>Silence ends it after</span><b>60 s</b></div></div>
             <a class="pg-mini pg-link" href="07e-top-up.html">Add credit to lift these limits</a>`;
  return `<section class="card" data-mtab="settings"><header class="card-head"><h2 class="card-title">Session settings</h2><span class="card-note">from capabilities</span></header>
    <div class="card-body pg-controls">
      <label class="field"><span class="pg-spread">${duplex ? "Persona" : "Voice"} ${lock}</span><select class="select" ${locked ? "disabled" : ""}>${m.voices.map((v) => `<option>${v}</option>`).join("")}</select></label>
      <label class="field"><span class="pg-spread">Instructions ${lock}</span><textarea class="input" rows="3" ${locked ? "disabled" : ""}>You are a friendly travel assistant. Keep answers short.</textarea></label>
      ${turn}
      <p class="pg-mini">Not shown because this model doesn't support them: ${duplex ? "turn detection, response.cancel, tools" : "tools, temperature, audio truncation"}.</p>
    </div></section>
    <section class="card" data-mtab="settings"><header class="card-head"><h2 class="card-title">Limits</h2><span class="card-note">${target === "app" ? "your app" : target === "test" ? "test mode" : regime === "paying" ? "paying org" : "free credit"}</span></header>
      <div class="card-body pg-limits">${limits}</div></section>
    <section class="card" data-mtab="settings"><header class="card-head"><h2 class="card-title">Recording</h2><span class="card-note">this browser only</span></header>
      <div class="card-body stack" style="gap:10px"><p class="pg-mini">Both audio tracks are recorded here, in your browser. Nothing is stored on our servers.</p>
      <div class="pg-row"><button class="btn btn-sm" type="button" ${state === "ended" || state === "live" || state === "low" ? "" : "disabled"}><i data-icon="download" data-size="13"></i>WAV</button><button class="btn btn-sm" type="button" ${state === "ended" || state === "live" || state === "low" ? "" : "disabled"}><i data-icon="download" data-size="13"></i>Transcript + events</button></div></div></section>`;
}

function session(el) {
  const params = new URLSearchParams(location.search);
  const state = params.get("s") ?? el.dataset.session;
  const target = el.dataset.target ?? "catalog";
  const regime = el.dataset.regime ?? "strict";
  const m = MODELS[el.dataset.model ?? "qwen3-omni"];
  if (target === "catalog" && regime === "strict" && document.body.dataset.credit !== undefined)
    document.body.dataset.credit = { low: "0.31", ended: "4.70", live: "4.87" }[state] ?? "5.00";
  const mtabs = `<nav class="tabs pg-mtabs" aria-label="Session sections"><a href="#" class="tab active">Talk</a><a href="#" class="tab">Events</a><a href="#" class="tab">Settings</a><a href="#" class="tab">Code</a></nav>`;
  const banner = params.get("welcome")
    ? `<div class="notice" style="border-color:color-mix(in srgb,var(--good) 35%,transparent);background:var(--good-bg)"><i data-icon="gift"></i><div><strong>Email verified. $5.00 of free credit added.</strong> You're in Qwen3-Omni's playground, where you started. Press the button and say hello; the first 5 minutes cost about $0.30.</div></div>`
    : state === "low"
      ? `<div class="notice" data-tone="warn"><i data-icon="alert"></i><div><strong>Credit is running low: about 1:38 of talk left at this model's price.</strong> Free-credit sessions stop at $0.00 and are never overdrawn. <a class="pg-link" href="07e-top-up.html">Add credit</a> to keep going; the first paid top-up also lifts the 5-minute and 30-minute limits.</div></div>`
      : "";
  el.outerHTML = `<div class="pg-session">
    ${mtabs}
    ${meter(state, target, regime)}
    <div class="pg-hide-m">${steps(state)}</div>
    ${banner}
    <div class="pg-grid">
      <div class="pg-col">${talkCard(state, target, m)}${transcript(state, target)}</div>
      <div class="pg-col">${events(state, target)}</div>
      <div class="pg-col">${controls(state, target, regime, m)}</div>
    </div>
  </div>`;
}

document.querySelectorAll("[data-model-head]").forEach(modelHead);
document.querySelectorAll("[data-session]").forEach(session);
