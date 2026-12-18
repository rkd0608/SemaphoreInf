import { describe, expect, it } from "vitest";
import { controlSchema } from "../../api/realtimeSchemas";
import { buildPreset, editable, initialValues, supportsPushToTalk, supportsText, unsupported, visible } from "./controls";
import { emitFunnel, type FunnelRecord, type FunnelSink } from "./funnel";
import { realtimeConsoleEnabled } from "./flags";
import { meterView, minutesOfTalk } from "./meter";
import { endReason, nextUtcMidnight, refusalCopy, waitingPhase } from "./reasons";
import { simulateValue, TEST_KEY } from "./simulate";
import { realtimeSnippet } from "./snippets";

// The fake-turn model's schema as semafore-realtime controls.py writes it.
const schema = controlSchema.parse({
  schema_version: 1,
  mode: "turn",
  controls: [
    { id: "voice", label: "Voice", path: "session.audio.output.voice", type: "select", options: [{ value: "tone-a", label: "tone-a" }, { value: "tone-b", label: "tone-b" }], default: "tone-a", editable: "any_time" },
    { id: "instructions", label: "Instructions", path: "session.instructions", type: "text", multiline: true, default: "", editable: "any_time" },
    { id: "turn_detection", label: "Turn detection", path: "session.audio.input.turn_detection.type", type: "select", options: [{ value: null, label: "Push to talk" }, { value: "server_vad", label: "Server VAD" }], default: "server_vad", editable: "any_time" },
    { id: "vad_threshold", label: "VAD threshold", path: "session.audio.input.turn_detection.threshold", type: "number", min: 0, max: 1, step: 0.05, default: 0.5, visible_when: { turn_detection: "server_vad" }, editable: "any_time" },
    { id: "input_transcription", label: "Transcribe my audio", path: "session.audio.input.transcription", type: "toggle", on_value: {}, off_value: null, default: false, editable: "any_time" },
    { id: "bad", label: "x", path: "session.__proto__.polluted", type: "text", default: "yes", editable: "any_time" },
    { id: "fixed", label: "Only voice", path: "session.audio.output.speed", type: "number", default: 1, editable: "never" },
  ],
  actions: ["commit_turn", "send_text", "cancel_response"],
  tools: false,
});

describe("controls", () => {
  it("starts from the schema's defaults and writes a nested preset", () => {
    const values = initialValues(schema);
    expect(values.voice).toBe("tone-a");
    expect(buildPreset(schema, { ...values, input_transcription: true })).toEqual({
      audio: { output: { voice: "tone-a" }, input: { turn_detection: { type: "server_vad", threshold: 0.5 }, transcription: {} } },
    });
  });

  it("writes manual turns as turn_detection null and hides VAD settings", () => {
    const values = { ...initialValues(schema), turn_detection: null, instructions: "Be brief." };
    expect(visible(schema.controls[3]!, values)).toBe(false);
    expect(buildPreset(schema, values)).toEqual({ instructions: "Be brief.", audio: { output: { voice: "tone-a" }, input: { turn_detection: null } } });
  });

  it("never writes prototype paths and never sends fixed controls", () => {
    const preset = buildPreset(schema, initialValues(schema));
    expect(Object.prototype.hasOwnProperty.call(preset, "__proto__")).toBe(false);
    expect(({} as Record<string, unknown>).polluted).toBeUndefined();
    expect(JSON.stringify(preset)).not.toContain("speed");
  });

  it("locks controls while live and names unsupported features", () => {
    expect(editable(schema.controls[0]!, true)).toBe(false);
    expect(editable(schema.controls[0]!, false)).toBe(true);
    expect(editable(schema.controls[6]!, false)).toBe(false);
    expect(supportsPushToTalk(schema)).toBe(true);
    expect(supportsText(schema)).toBe(true);
    expect(unsupported(schema)).toEqual(["tools", "audio truncation"]);
    expect(supportsPushToTalk({ ...schema, mode: "duplex" })).toBe(false);
    expect(unsupported(null)).toContain("text input");
  });
});

describe("meter", () => {
  const base = { perMinuteMicros: 60_000, startBalanceMicros: 5_000_000, floorMicros: 0, maxSessionSeconds: 300, charged: true };
  it("drops credit by the per-second cost and stops at the cap first", () => {
    const v = meterView({ ...base, connectedS: 134 });
    expect(v.costMicros).toBe(134_000);
    expect(v.creditLeftMicros).toBe(4_866_000);
    expect(v.secondsLeft).toBe(166);
    expect(v.stopsBy).toBe("time");
  });

  it("stops by credit when credit runs out before the cap", () => {
    const v = meterView({ ...base, maxSessionSeconds: 3600, startBalanceMicros: 310_000, connectedS: 60 });
    expect(v.creditLeftMicros).toBe(250_000);
    expect(v.stopsBy).toBe("credit");
    expect(v.secondsLeft).toBe(250);
  });

  it("prefers the newest server balance and adds only later cost", () => {
    const v = meterView({ ...base, connectedS: 90, latestBalance: { micros: 4_900_000, atConnectedS: 60 } });
    expect(v.creditLeftMicros).toBe(4_870_000);
  });

  it("charges nothing for app and test sessions", () => {
    const v = meterView({ ...base, connectedS: 90, charged: false });
    expect(v.costMicros).toBe(0);
    expect(v.creditLeftMicros).toBe(5_000_000);
    expect(v.stopsBy).toBe("time");
  });

  it("counts a paying org's floor below zero", () => {
    expect(meterView({ ...base, maxSessionSeconds: null, floorMicros: -25_000_000, startBalanceMicros: 0, connectedS: 0 }).secondsLeft).toBe(25_000);
    expect(minutesOfTalk(310_000, 0, 60_000)).toBe(5);
    expect(minutesOfTalk(1, 0, null)).toBeNull();
  });
});

describe("reasons and refusals", () => {
  it("explains end reasons and says what was not charged", () => {
    expect(endReason("max_duration").title).toContain("time limit");
    expect(endReason("unjoined").charged).toBe(false);
    expect(endReason("weird").body).toContain("weird");
  });

  it("knows which refusals to wait out and which to show", () => {
    expect(refusalCopy("capacity_starting").retry).toBe(true);
    expect(waitingPhase("capacity_starting")).toBe("warming");
    expect(waitingPhase("capacity_busy")).toBe("queued");
    expect(refusalCopy("free_playground_closed").kind).toBe("paused");
    expect(refusalCopy("playground_daily_limit").retry).toBe(false);
    expect(refusalCopy("zzz", "server said").body).toBe("server said");
    expect(nextUtcMidnight(new Date("2026-12-17T15:00:00Z")).toISOString()).toBe("2026-12-18T00:00:00.000Z");
  });
});

describe("simulate", () => {
  it("builds x_semafore.simulate only for forced outcomes", () => {
    expect(simulateValue({ outcome: "none", afterS: 5 })).toBeNull();
    expect(simulateValue({ outcome: "insufficient_credit", afterS: 30 })).toEqual({ outcome: "insufficient_credit", after_s: 30 });
    expect(simulateValue({ outcome: "concurrency_limit_reached", afterS: 30 })).toEqual({ outcome: "concurrency_limit_reached" });
    expect(simulateValue({ outcome: "going_away", afterS: -4 })).toEqual({ outcome: "going_away" });
    expect(TEST_KEY.test("svc_test_abcdefghijklmnop")).toBe(true);
    expect(TEST_KEY.test("svc_abcdefghijklmnopqr")).toBe(false);
  });
});

describe("snippets", () => {
  const input = { model: "qwen/qwen3-omni@2026-12-17", alias: "qwen/qwen3-omni", preset: { audio: { output: { voice: "chelsie" } } } };
  it("pins the revision, carries the settings and reads the key from the environment", () => {
    const server = realtimeSnippet("server", input);
    expect(server).toContain('"model": "qwen/qwen3-omni@2026-12-17"');
    expect(server).toContain('"voice": "chelsie"');
    expect(server).toContain("process.env.SEMAFORE_API_KEY");
    expect(server).toContain("follows the alias");
    expect(realtimeSnippet("browser", input)).toContain("/v1/realtime/calls?model=qwen/qwen3-omni@2026-12-17");
    expect(realtimeSnippet("python", input)).toContain("wss://api.semafore.app/v1/realtime?model=qwen/qwen3-omni@2026-12-17");
  });

  it("uses the test key in test mode and explains app names", () => {
    expect(realtimeSnippet("python", { ...input, test: true })).toContain("SEMAFORE_TEST_KEY");
    expect(realtimeSnippet("server", { model: "support-voice", alias: null, preset: {} })).toContain("your own app");
  });
});

describe("funnel", () => {
  const memory = (): FunnelSink & { sent: FunnelRecord[] } => {
    const keys = new Set<string>();
    const sent: FunnelRecord[] = [];
    return { sent, seen: (k) => keys.has(k), mark: (k) => void keys.add(k), send: (r) => void sent.push(r) };
  };

  it("sends first-time events once per org and the rest every time", () => {
    const sink = memory();
    const at = new Date("2026-12-17T00:00:00Z");
    expect(emitFunnel(sink, "first_playground_session", "org_a", "qwen/qwen3-omni", at)).toBe(true);
    expect(emitFunnel(sink, "first_playground_session", "org_a", "qwen/qwen3-omni", at)).toBe(false);
    expect(emitFunnel(sink, "first_playground_session", "org_b", undefined, at)).toBe(true);
    emitFunnel(sink, "model_page_view", null, "qwen/qwen3-omni", at);
    emitFunnel(sink, "model_page_view", null, "qwen/qwen3-omni", at);
    expect(sink.sent.map((r) => r.event)).toEqual(["first_playground_session", "first_playground_session", "model_page_view", "model_page_view"]);
    expect(sink.sent[0]).toEqual({ event: "first_playground_session", org: "org_a", model: "qwen/qwen3-omni", at: "2026-12-17T00:00:00.000Z" });
  });
});

describe("feature flag", () => {
  it("is off unless the build sets it to 1", () => {
    expect(realtimeConsoleEnabled({})).toBe(false);
    expect(realtimeConsoleEnabled({ VITE_SEMA_REALTIME_CONSOLE: "true" })).toBe(false);
    expect(realtimeConsoleEnabled({ VITE_SEMA_REALTIME_CONSOLE: "1" })).toBe(true);
  });
});

describe("funnel beacon path (R5b)", () => {
  it("posts to the org's funnel route and never for anonymous or odd org ids", async () => {
    const { funnelBeaconPath } = await import("./funnel");
    expect(funnelBeaconPath("acme")).toBe("/v1/orgs/acme/funnel");
    expect(funnelBeaconPath(null)).toBeNull();
    expect(funnelBeaconPath("../x")).toBeNull();
  });
});
