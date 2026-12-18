// Demo-mode stand-ins for the Model APIs routes. The catalog's first model is the one we run;
// the others show how preview and coming-soon models appear. Nothing here is real customer data.
import type { BillingAccount, BillingCharge, ModelEntry } from "../schemas";

const MIN = 60_000;
const SAMPLE_RATE = 24_000;
const MICROS = 1_000_000;

export const DEMO_MODELS: readonly ModelEntry[] = [
  {
    id: "qwen3-tts",
    name: "Qwen3 TTS",
    category: "speech",
    status: "live",
    tagline: "Streaming text to speech with natural prosody. First audio in tens of milliseconds.",
    provider: "Qwen",
    price: { unit: "1M characters", micros_per_unit: 15 * MICROS },
    first_audio_p95_ms: 44,
    latency_note: "Measured on one H100 at 20 requests/s",
    endpoint: "/v1/audio/speech",
    engine: "Semafore speech engine",
    sample_rate_hz: SAMPLE_RATE,
    max_input_characters: 4096,
    voices: [
      { id: "aiden", name: "Aiden" },
      { id: "serena", name: "Serena" },
      { id: "vivian", name: "Vivian" },
      { id: "ryan", name: "Ryan" },
    ],
    languages: ["English", "Chinese", "Japanese", "Korean", "German", "French", "Spanish"],
  },
  {
    id: "qwen3-omni-voice",
    name: "Qwen3 Omni Voice",
    category: "speech_to_speech",
    status: "preview",
    tagline: "Full-duplex voice conversation: listens, thinks and talks back in one model.",
    provider: "Qwen",
    price: { unit: "session minute", micros_per_unit: 60_000 },
    first_audio_p95_ms: null,
    voices: [],
    languages: ["English", "Chinese"],
  },
  {
    id: "streaming-asr",
    name: "Streaming ASR",
    category: "speech_recognition",
    status: "coming_soon",
    tagline: "Live transcription with partial results as people speak.",
    provider: "Semafore",
    price: null,
    voices: [],
    languages: [],
  },
  {
    id: "interactive-world",
    name: "Interactive world",
    category: "world_model",
    status: "coming_soon",
    tagline: "A playable generated world that answers keyboard and controller input in real time.",
    provider: "Semafore",
    price: null,
    voices: [],
    languages: [],
  },
];

export interface ModelDemo {
  account(): BillingAccount;
  charges(): BillingCharge[];
  /** Adds credit as a completed top-up would. */
  grant(micros: number): void;
  setLimit(micros: number | null): BillingAccount;
  /** Charges for a playground request, or explains why it is refused. */
  admit(model: ModelEntry, characters: number): { ok: true; cost: number } | { ok: false; reason: "insufficient_credit" | "spend_limit_reached" };
  record(model: ModelEntry, characters: number, cost: number, seconds: number, delivered: boolean): void;
}

export function createModelDemo(now: number = Date.now()): ModelDemo {
  let balance = 18_420_000;
  let spent = 6_580_000;
  let requests = 1_284;
  let characters = 438_667;
  let limit: number | null = 50 * MICROS;
  let next = 0;
  const id = (): string => `chg_${(next += 1).toString().padStart(4, "0")}`;
  const keys = ["production", "staging", "Console playground"];
  let charges: BillingCharge[] = Array.from({ length: 14 }, (_, i): BillingCharge => {
    const at = new Date(now - (i * 37 + 4) * MIN).toISOString();
    if (i === 6) return { id: id(), at, kind: "credit", amount_micros: 25 * MICROS, status: "credit_added" };
    const chars = 40 + ((i * 97) % 380);
    const failed = i === 3;
    return {
      id: id(),
      at,
      kind: "charge",
      model: "qwen3-tts",
      key_name: keys[i % 2],
      characters: chars,
      audio_seconds: failed ? 0.6 : Math.round(chars * 0.062 * 10) / 10,
      amount_micros: failed ? 0 : Math.ceil(chars * 15),
      status: failed ? "not_charged" : "charged",
    };
  });

  const account = (): BillingAccount => ({
    balance_micros: balance,
    held_micros: 0,
    month_spent_micros: spent,
    month_requests: requests,
    month_characters: characters,
    monthly_limit_micros: limit,
    checkout_enabled: true,
    min_topup_micros: 5 * MICROS,
    max_topup_micros: 1_000 * MICROS,
    // R4's realtime fields: a paying org may go to -$25 before sessions stop.
    regime: "paying",
    floor_micros: -25 * MICROS,
  }) as BillingAccount;

  return {
    account,
    charges: () => charges,
    grant(micros) {
      balance += micros;
      charges = [{ id: id(), at: new Date().toISOString(), kind: "credit", amount_micros: micros, status: "credit_added" }, ...charges];
    },
    setLimit(micros) {
      limit = micros;
      return account();
    },
    admit(model, chars) {
      const cost = model.price === null ? 0 : Math.ceil((chars * model.price.micros_per_unit) / MICROS);
      if (cost > balance) return { ok: false, reason: "insufficient_credit" };
      if (limit !== null && spent + cost > limit) return { ok: false, reason: "spend_limit_reached" };
      return { ok: true, cost };
    },
    record(model, chars, cost, seconds, delivered) {
      if (delivered) {
        balance -= cost;
        spent += cost;
        requests += 1;
        characters += chars;
      }
      const row: BillingCharge = {
        id: id(),
        at: new Date().toISOString(),
        kind: "charge",
        model: model.id,
        key_name: "Console playground",
        characters: chars,
        audio_seconds: Math.round(seconds * 10) / 10,
        amount_micros: delivered ? cost : 0,
        status: delivered ? "charged" : "not_charged",
      };
      charges = [row, ...charges].slice(0, 50);
    },
  };
}

/**
 * A speech-like tone for `text`: a WAV header, then 16-bit PCM in 80 ms chunks, the first after
 * about 40 ms. Calls `done` with whether every chunk was delivered.
 */
export function demoSpeechStream(text: string, signal: AbortSignal | undefined, done: (delivered: boolean, seconds: number) => void): ReadableStream<Uint8Array> {
  const seconds = Math.min(30, Math.max(1, text.length * 0.062));
  const total = Math.round(seconds * SAMPLE_RATE);
  const chunk = Math.round(0.08 * SAMPLE_RATE);
  let sent = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let finished = false;
  const finish = (delivered: boolean): void => {
    if (finished) return;
    finished = true;
    if (timer !== undefined) clearTimeout(timer);
    done(delivered, sent / SAMPLE_RATE);
  };
  return new ReadableStream<Uint8Array>({
    start(controller) {
      signal?.addEventListener("abort", () => finish(false));
      controller.enqueue(wavHeader(total));
      const push = (): void => {
        if (finished) return;
        const n = Math.min(chunk, total - sent);
        controller.enqueue(tone(sent, n));
        sent += n;
        if (sent >= total) {
          controller.close();
          finish(true);
          return;
        }
        timer = setTimeout(push, 30);
      };
      timer = setTimeout(push, 40);
    },
    cancel() {
      finish(false);
    },
  });
}

function wavHeader(samples: number): Uint8Array {
  const out = new Uint8Array(44);
  const v = new DataView(out.buffer);
  const ascii = (at: number, s: string): void => Array.from(s).forEach((c, i) => v.setUint8(at + i, c.charCodeAt(0)));
  ascii(0, "RIFF");
  v.setUint32(4, 36 + samples * 2, true);
  ascii(8, "WAVE");
  ascii(12, "fmt ");
  v.setUint32(16, 16, true);
  v.setUint16(20, 1, true);
  v.setUint16(22, 1, true);
  v.setUint32(24, SAMPLE_RATE, true);
  v.setUint32(28, SAMPLE_RATE * 2, true);
  v.setUint16(32, 2, true);
  v.setUint16(34, 16, true);
  ascii(36, "data");
  v.setUint32(40, samples * 2, true);
  return out;
}

/** Syllable-shaped bursts of a gliding tone, quiet enough to be pleasant. */
function tone(offset: number, count: number): Uint8Array {
  const out = new Uint8Array(count * 2);
  const v = new DataView(out.buffer);
  for (let i = 0; i < count; i += 1) {
    const t = (offset + i) / SAMPLE_RATE;
    const syllable = Math.max(0, Math.sin(Math.PI * ((t * 4.3) % 1))) ** 1.5;
    const pitch = 150 + 40 * Math.sin(t * 2.1);
    const sample = 0.22 * syllable * (Math.sin(2 * Math.PI * pitch * t) + 0.35 * Math.sin(4 * Math.PI * pitch * t));
    v.setInt16(i * 2, Math.round(Math.max(-1, Math.min(1, sample)) * 32767), true);
  }
  return out;
}
