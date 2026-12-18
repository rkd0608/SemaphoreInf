import { describe, expect, it } from "vitest";
import { catalogListing, realtimeDetail } from "../../api/realtimeSchemas";
import { availability, breakEven, costMicros, licenceView, microsPerMinute, parseModelRef, perMinuteLabel, pinnedRef, suggestAppName, validAppName } from "./catalog";

const entry = {
  id: "qwen/qwen3-omni",
  name: "Qwen3-Omni",
  category: "speech_to_speech",
  status: "preview",
  tagline: "Speech in, speech out.",
  provider: "Qwen",
  price: { unit: "minute", micros_per_unit: 60_000 },
  endpoint: "/v1/realtime",
  voices: [{ id: "chelsie", name: "Chelsie" }],
  languages: ["en"],
  license_class: "commercial",
  revision: "2026-12-17",
  start_on_request: false,
  status_line: "Preview · stock engine · no SLA · revision 2026-12-17",
  playground_allowed: true,
  test_mode: false,
  replica_state: "warm",
  samples: [],
};

describe("catalog listing", () => {
  it("keeps only realtime entries and tolerates legacy speech entries", () => {
    const legacy = { id: "semafore-tts", name: "TTS", category: "speech", status: "live", tagline: "", provider: "", price: null, voices: [], languages: [] };
    const out = catalogListing.parse([legacy, entry, { junk: true }]);
    expect(out.map((m) => m.id)).toEqual(["qwen/qwen3-omni"]);
  });

  it("parses the detail with licence conditions and absent optional fields", () => {
    const d = realtimeDetail.parse({ ...entry, revisions: null, alias_history: null, licence: { id: "cc-by-4.0", class: "commercial_conditions", playground_allowed: true, attribution: "Model by Lab", restrictions: ["no surveillance"] } });
    expect(d.licence?.restrictions).toEqual(["no surveillance"]);
    expect(d.revisions).toEqual([]);
  });
});

describe("model refs", () => {
  it.each([
    ["qwen/qwen3-omni", { owner: "qwen", name: "qwen3-omni", revision: null }],
    ["qwen/qwen3-omni@2026-12-17", { owner: "qwen", name: "qwen3-omni", revision: "2026-12-17" }],
    ["Qwen/x", null],
    ["a/b/c", null],
    ["a/b@yesterday", null],
    ["a/b@2026-12-17@x", null],
  ])("parses %s", (raw, want) => expect(parseModelRef(raw)).toEqual(want));

  it("pins the revision when known", () => {
    expect(pinnedRef(entry)).toBe("qwen/qwen3-omni@2026-12-17");
    expect(pinnedRef({ id: "a/b", revision: undefined })).toBe("a/b");
  });
});

describe("licence classes", () => {
  it("opens the API and dedicated deploys only for the two commercial classes", () => {
    for (const cls of ["commercial", "commercial_conditions"]) expect(licenceView(cls, true)).toMatchObject({ api: true, dedicated: true, playground: true });
    for (const cls of ["needs_agreement", "non_commercial", "needs_review"]) {
      const v = licenceView(cls, true);
      expect(v).toMatchObject({ api: false, dedicated: false, playground: true, refusalCode: "model_not_licensed_for_api" });
      expect(v.reason).not.toBeNull();
    }
  });

  it("keeps a playground-only model closed when the playground is not allowed", () => {
    expect(licenceView("non_commercial", false).playground).toBe(false);
  });

  it("treats a missing or unknown class as the strict intake state", () => {
    expect(licenceView(undefined, false).cls).toBe("needs_review");
    expect(licenceView("public_domain", true).api).toBe(false);
  });
});

describe("availability", () => {
  it("reads warm, asleep, starting and coming soon", () => {
    expect(availability(entry).temp).toBe("warm");
    expect(availability({ ...entry, replica_state: "cold", start_on_request: true }).label).toBe("Asleep · starts on request, ~20 min");
    expect(availability({ ...entry, availability: { state: "starting", eta_seconds: 300 } }).label).toBe("Starting · ~5 min");
    expect(availability({ ...entry, revision: undefined }).temp).toBe("soon");
    expect(availability({ ...entry, test_mode: true, replica_state: "cold" }).temp).toBe("warm");
  });
});

describe("prices", () => {
  it("reads per-minute and per-second units", () => {
    expect(microsPerMinute(entry)).toBe(60_000);
    expect(microsPerMinute({ price: { unit: "second", micros_per_unit: 1_000 } })).toBe(60_000);
    expect(microsPerMinute({ price: { unit: "1M characters", micros_per_unit: 1 } })).toBeNull();
    expect(microsPerMinute({ price: null })).toBeNull();
  });

  it("charges whole seconds, rounded up to whole micro-USD", () => {
    expect(costMicros(0, 60_000)).toBe(0);
    expect(costMicros(1.9, 60_000)).toBe(1_000);
    expect(costMicros(300, 60_000)).toBe(300_000);
    expect(costMicros(7, 70_001)).toBe(8_167);
  });

  it("labels the per-minute price", () => {
    expect(perMinuteLabel(60_000)).toBe("$0.060/min");
    expect(perMinuteLabel(150_000)).toBe("$0.15/min");
    expect(perMinuteLabel(null)).toBe("Not priced yet");
  });
});

describe("break-even", () => {
  const base = { perMinuteMicros: 60_000, replicaMicrosPerHour: 6_000_000, sessionsPerReplica: 8 };
  it("finds the minutes at which one replica costs the same", () => {
    const r = breakEven({ ...base, minutesPerMonth: 10_000, peakConcurrent: 4 });
    expect(r.breakEvenMinutes).toBe(73_000);
    expect(r.replicas).toBe(1);
    expect(r.cheaper).toBe("shared");
  });

  it("adds replicas for peak concurrency and prefers dedicated at volume", () => {
    const r = breakEven({ ...base, minutesPerMonth: 200_000, peakConcurrent: 12 });
    expect(r.replicas).toBe(2);
    expect(r.dedicatedMicros).toBe(2 * 6_000_000 * 730);
    expect(r.cheaper).toBe("dedicated");
  });
});

describe("app names", () => {
  it("validates and suggests names", () => {
    expect(validAppName("support-voice")).toBe(true);
    expect(validAppName("catalog-x")).toBe(false);
    expect(validAppName("Bad")).toBe(false);
    expect(validAppName("a--b")).toBe(false);
    expect(suggestAppName(entry)).toBe("qwen3-omni-dedicated");
  });
});
