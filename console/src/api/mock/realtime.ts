// Realtime catalog fixtures (Plan 39 R5), shared by the demo transport and the Playwright E2E
// mocks. The sample data is the mockups': Qwen3-Omni (preview, warm), Qwen2.5-Omni 7B (asleep),
// PersonaPlex 7B (commercial with conditions, playground while the family review runs), Fish
// Realtime (needs an agreement) and the semafore/* test fakes. Every price is a placeholder until
// R7 measures it, so each carries illustrative: true.

const turnCaps = {
  mode: "turn",
  voices: ["Chelsie", "Ethan", "Aiden", "Serena"],
  turn_detection: ["server_vad", null],
  supports_text_input: true,
  supports_response_cancel: true,
  supports_barge_in: true,
  supports_input_transcription: true,
};

const turnControls = {
  schema_version: 1,
  mode: "turn",
  controls: [
    { id: "voice", label: "Voice", path: "session.audio.output.voice", type: "select", options: turnCaps.voices.map((v) => ({ value: v, label: v })), default: "Chelsie", editable: "any_time" },
    { id: "instructions", label: "Instructions", path: "session.instructions", type: "text", multiline: true, default: "You are a friendly travel assistant. Keep answers short.", editable: "any_time" },
    {
      id: "turn_detection",
      label: "Turn detection",
      path: "session.audio.input.turn_detection.type",
      type: "select",
      options: [
        { value: "server_vad", label: "Server VAD" },
        { value: null, label: "Push to talk (manual commit)" },
      ],
      default: "server_vad",
      editable: "any_time",
    },
    { id: "vad_threshold", label: "VAD threshold", path: "session.audio.input.turn_detection.threshold", type: "number", min: 0, max: 1, step: 0.05, default: 0.5, visible_when: { turn_detection: "server_vad" }, editable: "any_time" },
    { id: "vad_silence_ms", label: "Silence before end of turn (ms)", path: "session.audio.input.turn_detection.silence_duration_ms", type: "integer", min: 0, max: 10000, step: 50, default: 500, visible_when: { turn_detection: "server_vad" }, editable: "any_time" },
    { id: "input_transcription", label: "Transcribe my audio", path: "session.audio.input.transcription", type: "toggle", on_value: {}, off_value: null, default: true, editable: "any_time" },
  ],
  actions: ["commit_turn", "send_text", "cancel_response", "interrupt_by_speaking"],
  tools: false,
  limits: { max_session_seconds: 3600, idle_timeout_seconds: 120, first_event_timeout_seconds: 10 },
  notes: [],
};

const duplexControls = {
  schema_version: 1,
  mode: "duplex",
  controls: [
    { id: "voice", label: "Persona", path: "session.audio.output.voice", type: "select", options: [{ value: "NATF2", label: "NATF2 (persona)" }, { value: "NATM1", label: "NATM1 (persona)" }], default: "NATF2", editable: "before_first_audio" },
    { id: "instructions", label: "Instructions", path: "session.instructions", type: "text", multiline: true, default: "", editable: "before_first_audio" },
  ],
  actions: ["interrupt_by_speaking"],
  tools: false,
  notes: ["Voice and instructions apply before the first audio only."],
};

const base = {
  category: "speech_to_speech",
  endpoint: "/v1/realtime",
  languages: ["en", "zh"],
  samples: [] as unknown[],
};

export const RT_MODELS = [
  {
    ...base,
    id: "qwen/qwen3-omni",
    name: "Qwen3-Omni",
    status: "preview",
    tagline: "Speech in, speech out. Listens, reasons and answers in one model, in 10 voices.",
    provider: "Qwen",
    price: { unit: "minute", micros_per_unit: 60_000, illustrative: true },
    engine: "vLLM-Omni 0.34 (stock engine)",
    voices: turnCaps.voices.map((v) => ({ id: v, name: v })),
    serving_tier: "preview",
    license_class: "commercial",
    revision: "2026-12-17",
    capabilities: turnCaps,
    start_on_request: false,
    status_line: "Preview · stock engine · no SLA · revision 2026-12-17 · may be withdrawn with 30 days' notice",
    licence_badge: "Commercial",
    playground_allowed: true,
    test_mode: false,
    replica_state: "warm",
    control_schema: turnControls,
    samples: [
      { url: "/samples/qwen3-omni-travel.wav", label: "Planning a trip to Lisbon", duration_s: 48, median_first_audio_ms: 402 },
      { url: "/samples/qwen3-omni-barge-in.wav", label: "Interrupted mid-answer (barge-in)", duration_s: 31, median_first_audio_ms: 388 },
    ],
    dedicated: { gpu_set: "2×H100", replica_price_micros_per_hour: 12_800_000, sessions_per_replica_at_slo: 24, slo_ms: 800 },
  },
  {
    ...base,
    id: "qwen/qwen2.5-omni-7b",
    name: "Qwen2.5-Omni 7B",
    status: "preview",
    tagline: "A smaller omni model on one GPU. It sleeps when idle and starts on request.",
    provider: "Qwen",
    price: { unit: "minute", micros_per_unit: 30_000, illustrative: true },
    engine: "vLLM-Omni 0.34 (stock engine)",
    voices: [{ id: "Chelsie", name: "Chelsie" }],
    serving_tier: "preview",
    license_class: "commercial",
    revision: "2026-12-10",
    capabilities: turnCaps,
    start_on_request: true,
    status_line: "Preview · stock engine · no SLA · revision 2026-12-10 · Starts on request (~20 min)",
    licence_badge: "Commercial",
    playground_allowed: true,
    test_mode: false,
    replica_state: "cold",
    control_schema: turnControls,
    dedicated: { gpu_set: "1×H100", replica_price_micros_per_hour: 6_400_000, sessions_per_replica_at_slo: 12, slo_ms: 800 },
  },
  {
    ...base,
    id: "nvidia/personaplex-7b",
    name: "PersonaPlex 7B",
    status: "preview",
    tagline: "Full-duplex conversation: listens while it talks and can be interrupted mid-sentence.",
    provider: "NVIDIA",
    price: { unit: "minute", micros_per_unit: 60_000, illustrative: true },
    engine: "Lab reference code",
    voices: [{ id: "NATF2", name: "NATF2" }],
    serving_tier: "preview",
    license_class: "non_commercial",
    revision: "2026-12-17",
    capabilities: { mode: "duplex", voices: ["NATF2", "NATM1"] },
    start_on_request: true,
    status_line: "Preview · stock engine · no SLA · revision 2026-12-17 · Non-commercial: playground and benchmarks only",
    licence_badge: "Non-commercial: playground and benchmarks only",
    playground_allowed: true,
    test_mode: false,
    replica_state: "warm",
    control_schema: duplexControls,
    dedicated: null,
  },
  {
    ...base,
    id: "semafore/fake-turn",
    name: "Fake turn model",
    status: "live",
    tagline: "A CPU fake that speaks the full protocol. For keys, errors, drains and billing cut-offs in tests.",
    provider: "Semafore",
    price: { unit: "minute", micros_per_unit: 0 },
    engine: "Semafore CPU fake",
    voices: [{ id: "tone-a", name: "tone-a" }],
    license_class: "commercial",
    revision: "2026-12-17",
    capabilities: turnCaps,
    start_on_request: false,
    status_line: "Test model · CPU fake · free · revision 2026-12-17",
    playground_allowed: true,
    test_mode: true,
    replica_state: "warm",
    control_schema: turnControls,
  },
];

const conformance = {
  data: {
    rows: [
      { feature: "session.update (voice, instructions)", status: "supported" },
      { feature: "Server VAD turn detection", status: "supported" },
      { feature: "Barge-in (response.cancel)", status: "supported" },
      { feature: "Input transcription", status: "supported" },
      { feature: "Text input", status: "supported" },
      { feature: "Tools / function calls", status: "unsupported", note: "the engine has no tool mode" },
      { feature: "Session resume", status: "verify", note: "R7 settles this row" },
    ],
  },
  report: "https://docs.semafore.app/models/qwen3-omni/conformance",
};

const benchmark = {
  data: {
    slo_ms: 800,
    rows: [
      { engine: "Semafore adapter + vLLM-Omni 0.34", p50_ms: 402, p95_ms: 640, sessions_at_slo: 24, cost_per_min_micros: 41_000, run_id: "run_2026-12-17_a", method_url: "https://docs.semafore.app/benchmarks/method" },
      { engine: "vLLM-Omni 0.34 direct", p50_ms: 388, p95_ms: 611, sessions_at_slo: 24, cost_per_min_micros: 41_000, run_id: "run_2026-12-17_b", method_url: "https://docs.semafore.app/benchmarks/method" },
    ],
    illustrative: true,
  },
  report: "https://docs.semafore.app/benchmarks/qwen3-omni/report.json",
};

/** GET /v1/models/{owner}/{name}: the entry plus revisions, evidence and the licence record. */
export function rtDetail(id: string): Record<string, unknown> | null {
  const m = RT_MODELS.find((x) => x.id === id);
  if (m === undefined) return null;
  const licence =
    m.license_class === "non_commercial"
      ? { id: "nvidia-open-model-license", class: "non_commercial", playground_allowed: true, url: "https://www.nvidia.com/en-us/agreements/enterprise-software/nvidia-open-model-license/", note: "Treated as non-commercial until the licence family review is recorded." }
      : { id: "apache-2.0", class: "commercial", playground_allowed: true, url: "https://www.apache.org/licenses/LICENSE-2.0" };
  return {
    ...m,
    revisions: [{ id: m.revision, state: "serving", serving_tier: "preview", engine: "vllm-omni", engine_version: "0.34.0", published_at: "2026-12-17T00:00:00Z" }],
    conformance,
    benchmark,
    alias_history: [{ to: m.revision, moved_at: "2026-12-17T00:00:00Z", reason: "first revision" }],
    licence,
  };
}

/** A playground secret answer (pkg/appapi/realtime_playground.go). */
export function rtSecret(model: string, test = false): Record<string, unknown> {
  const hex = Array.from(crypto.getRandomValues(new Uint8Array(32)), (b) => b.toString(16).padStart(2, "0")).join("");
  return {
    value: `sg_${hex}`,
    expires_at: Math.floor(Date.now() / 1000) + 60,
    x_semafore: { resolved_model: model.includes("@") || !model.includes("/") ? model : `${model}@2026-12-17`, max_session_seconds: test ? 3600 : 300, idle_timeout_seconds: test ? 120 : 60, locked: ["model", "max_session_seconds", "max_spend_micros"] },
  };
}

/** The fake model's scripted conversation, as server events with their delay in ms. */
export const RT_SCRIPT: readonly (readonly [number, Record<string, unknown>])[] = [
  [400, { type: "session.created", session: { id: "sess_demo", x_semafore: { max_session_seconds: 300, idle_timeout_seconds: 60 } } }],
  [1_400, { type: "input_audio_buffer.speech_started" }],
  [2_600, { type: "conversation.item.input_audio_transcription.completed", item_id: "i1", transcript: "Hi! Can you help me plan three days in Lisbon on a small budget?" }],
  [2_700, { type: "response.created", response: { id: "r1" } }],
  [3_100, { type: "response.output_audio_transcript.delta", response_id: "r1", delta: "Of course. Lisbon is great on a budget: " }],
  [3_600, { type: "response.output_audio_transcript.delta", response_id: "r1", delta: "day one, walk Alfama and catch the free viewpoint at Senhora do Monte." }],
  [4_200, { type: "response.done", response: { id: "r1", status: "completed" } }],
  [4_210, { type: "semafore.latency", response_id: "r1", first_audio_ms: 412, turn_ms: 1510 }],
  [5_400, { type: "conversation.item.input_audio_transcription.completed", item_id: "i2", transcript: "I'm going in February. Is that a bad time?" }],
  [5_500, { type: "response.created", response: { id: "r2" } }],
  [5_900, { type: "response.output_audio_transcript.delta", response_id: "r2", delta: "February is quiet and mild, around fifteen degrees, and flights are cheap. Bring a rain" }],
  [6_300, { type: "input_audio_buffer.speech_started" }],
  [6_320, { type: "response.done", response: { id: "r2", status: "cancelled" } }],
  [6_330, { type: "semafore.latency", response_id: "r2", first_audio_ms: 388, turn_ms: 830 }],
  [7_500, { type: "conversation.item.input_audio_transcription.completed", item_id: "i3", transcript: "Great. What about getting from the airport?" }],
  [7_600, { type: "response.created", response: { id: "r3" } }],
  [8_000, { type: "response.output_audio_transcript.delta", response_id: "r3", delta: "Take the red metro line from the airport; it's about two euros." }],
  [8_400, { type: "response.done", response: { id: "r3", status: "completed" } }],
  [8_410, { type: "semafore.latency", response_id: "r3", first_audio_ms: 396, turn_ms: 810 }],
];
