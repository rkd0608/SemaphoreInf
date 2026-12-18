import { describe, expect, it } from "vitest";
import { clock, connectedSeconds, initialSession, MAX_EVENTS, median, sessionReducer, type SessionAction, type SessionState } from "./session";

const run = (actions: SessionAction[], from: SessionState = initialSession): SessionState => actions.reduce(sessionReducer, from);

const live = run([
  { type: "start", at: 1_000 },
  { type: "granted", at: 1_050, resolvedModel: "qwen/qwen3-omni@2026-12-17", maxSessionSeconds: 300, idleTimeoutSeconds: 60 },
  { type: "connecting", at: 1_100, transport: "webrtc" },
  { type: "server", at: 2_000, event: { type: "session.created", session: { id: "sess_1" } } },
]);

describe("session states", () => {
  it("walks checking → connecting → live, starting the clock at session.created", () => {
    expect(live.phase).toBe("live");
    expect(live.liveAt).toBe(2_000);
    expect(live.maxSessionSeconds).toBe(300);
    expect(connectedSeconds(live, 62_000)).toBe(60);
  });

  it("shows queued and warming while the gateway asks to wait, both free", () => {
    const s = run([{ type: "start", at: 0 }, { type: "waiting", at: 10, phase: "warming", code: "capacity_starting", retryAfterS: 1 }]);
    expect(s.phase).toBe("warming");
    expect(s.retries).toBe(1);
    expect(s.events.at(-1)?.meta).toContain("free");
  });

  it("ignores waiting and connecting after the session ended", () => {
    const ended = run([{ type: "closed", at: 5_000, code: 1000, reason: "closed" }], live);
    expect(run([{ type: "waiting", at: 6_000, phase: "queued", code: "capacity_busy", retryAfterS: null }], ended).phase).toBe("ended");
  });

  it("ends with the typed reason and close code, cutting an open model turn", () => {
    const s = run(
      [
        { type: "server", at: 3_000, event: { type: "response.output_audio_transcript.delta", response_id: "r1", delta: "Hel" } },
        { type: "closed", at: 4_000, code: 1008, reason: "max_duration" },
      ],
      live,
    );
    expect(s.phase).toBe("ended");
    expect(s.ended).toEqual({ reason: "max_duration", code: 1008 });
    expect(s.turns.find((t) => t.id === "m-r1")).toMatchObject({ cut: true, done: true });
    expect(connectedSeconds(s, 99_000)).toBe(2);
  });

  it("names a close with no reason by its code", () => {
    expect(run([{ type: "closed", at: 3_000, code: 1000, reason: "" }], live).ended?.reason).toBe("closed");
    expect(run([{ type: "closed", at: 3_000, code: 1006, reason: "" }], live).ended?.reason).toBe("client_disconnected");
  });

  it("records a refusal with its code and keeps it out of the live states", () => {
    const s = run([{ type: "start", at: 0 }, { type: "refused", at: 5, refusal: { code: "playground_daily_limit", message: "used", status: 429, retryAfterS: 3600 } }]);
    expect(s.phase).toBe("refused");
    expect(s.refusal?.code).toBe("playground_daily_limit");
  });

  it("marks a blocked microphone without opening a session", () => {
    const s = run([{ type: "mic_blocked", at: 0, error: "NotAllowedError" }]);
    expect(s.phase).toBe("mic_blocked");
    expect(s.events[0]?.tone).toBe("bad");
  });
});

describe("transcript and latency", () => {
  it("builds turns from transcription and transcript events, with first audio per turn", () => {
    const s = run(
      [
        { type: "server", at: 3_000, event: { type: "conversation.item.input_audio_transcription.completed", item_id: "i1", transcript: "Hi there" } },
        { type: "server", at: 3_100, event: { type: "response.output_audio_transcript.delta", response_id: "r1", delta: "Hello, " } },
        { type: "server", at: 3_200, event: { type: "response.output_audio_transcript.delta", response_id: "r1", delta: "friend." } },
        { type: "server", at: 3_300, event: { type: "response.done", response: { id: "r1", status: "completed" } } },
        { type: "server", at: 3_301, event: { type: "semafore.latency", response_id: "r1", first_audio_ms: 412, turn_ms: 900 } },
      ],
      live,
    );
    const turns = s.turns.filter((t) => t.role !== "system");
    expect(turns).toEqual([
      { id: "u-i1", role: "user", text: "Hi there", done: true },
      { id: "m-r1", role: "model", text: "Hello, friend.", done: true, cut: false, firstAudioMs: 412 },
    ]);
    expect(s.latencies).toEqual([412]);
  });

  it("marks barge-in: a cancelled response is cut", () => {
    const s = run(
      [
        { type: "server", at: 3_000, event: { type: "response.output_audio_transcript.delta", response_id: "r2", delta: "Bring a rain" } },
        { type: "client", at: 3_050, event: { type: "response.cancel" } },
        { type: "server", at: 3_060, event: { type: "response.done", response: { id: "r2", status: "cancelled" } } },
      ],
      live,
    );
    expect(s.turns.find((t) => t.id === "m-r2")?.cut).toBe(true);
    expect(s.events.some((e) => e.dir === "out" && e.type === "response.cancel")).toBe(true);
  });

  it("shows typed text as a user turn and never logs audio appends", () => {
    const s = run(
      [
        { type: "client", at: 3_000, event: { type: "input_audio_buffer.append", audio: "AAAA" } },
        { type: "client", at: 3_001, event: { type: "conversation.item.create", item: { type: "message", role: "user", content: [{ type: "input_text", text: "typed" }] } } },
      ],
      live,
    );
    expect(s.events.some((e) => e.type === "input_audio_buffer.append")).toBe(false);
    expect(s.turns.at(-1)).toMatchObject({ role: "user", text: "typed" });
  });

  it("keeps going_away and credits_low for the meter and the banner", () => {
    const s = run(
      [
        { type: "server", at: 10_000, event: { type: "semafore.credits.low", time_left_ms: 98_000 } },
        { type: "server", at: 11_000, event: { type: "semafore.session.going_away", reason: "max_duration", time_left_ms: 60_000 } },
      ],
      live,
    );
    expect(s.creditsLow).toEqual({ timeLeftMs: 98_000, at: 10_000 });
    expect(s.goingAway).toEqual({ reason: "max_duration", deadline: 71_000 });
    expect(s.events.filter((e) => e.tone === "warn").length).toBe(2);
  });

  it("logs non-object frames as invalid and errors in red", () => {
    const s = run([{ type: "server", at: 3_000, event: "nope" }, { type: "server", at: 3_001, event: { type: "error", error: { code: "model_error", message: "boom" } } }], live);
    expect(s.events.at(-2)?.type).toBe("invalid frame");
    expect(s.events.at(-1)).toMatchObject({ tone: "bad", meta: "model_error boom" });
  });

  it("caps the log and counts what it dropped", () => {
    const many: SessionAction[] = Array.from({ length: MAX_EVENTS + 25 }, (_, i) => ({ type: "server", at: 3_000 + i, event: { type: "response.output_audio.delta", response_id: "r", delta: "x" } }));
    const s = run(many, live);
    expect(s.events.length).toBe(MAX_EVENTS);
    expect(s.droppedEvents).toBeGreaterThanOrEqual(25);
  });
});

describe("helpers", () => {
  it("computes medians and clocks", () => {
    expect(median([])).toBeNull();
    expect(median([400, 380, 420])).toBe(400);
    expect(median([1, 2, 3, 4])).toBe(2.5);
    expect(clock(0)).toBe("0:00");
    expect(clock(299.9)).toBe("4:59");
  });
});

describe("session caps (R5b)", () => {
  it("reads caps from session.capabilities, as the adapter sends them", () => {
    const s = run([
      { type: "start", at: 1_000 },
      { type: "granted", at: 1_050, resolvedModel: "a/b@2026-12-17", maxSessionSeconds: 300, idleTimeoutSeconds: 60 },
      { type: "connecting", at: 1_100, transport: "webrtc" },
      { type: "server", at: 2_000, event: { type: "session.created", session: { id: "s", capabilities: { max_session_seconds: 600, idle_timeout_seconds: 45 } } } },
    ]);
    expect(s.maxSessionSeconds).toBe(600);
    expect(s.idleTimeoutSeconds).toBe(45);
  });
});
