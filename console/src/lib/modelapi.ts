// Pure helpers for the Model APIs pages: prices, credit amounts, streamed PCM audio and the
// checkout redirect. Amounts are integer micro-USD throughout (ADR-108).
import type { ModelEntry } from "../api/schemas";

const MICROS = 1_000_000;
const EMPTY = "—";

/** The public endpoint customers call with an API key. */
export const PUBLIC_API_ORIGIN = "https://api.semafore.app";

/**
 * What a request of `characters` costs at a per-million-characters price, rounded up to whole
 * micro-USD, matching how the gateway charges. Null when the model is not priced per character.
 */
export function estimateMicros(model: Pick<ModelEntry, "price">, characters: number): number | null {
  const price = model.price;
  if (price === null || !isPerMillionCharacters(price.unit) || characters <= 0) return price === null ? null : 0;
  return Math.ceil((characters * price.micros_per_unit) / MICROS);
}

const isPerMillionCharacters = (unit: string): boolean => /^1M char/i.test(unit);

/** Dollars with enough decimals to show a sub-cent request cost: $0.0011, $1.25, $1,204.50. */
export function formatUsd(micros: number | null | undefined): string {
  if (micros === null || micros === undefined || Number.isNaN(micros)) return EMPTY;
  const value = micros / MICROS;
  const abs = Math.abs(value);
  const digits = abs === 0 || abs >= 1 ? 2 : abs >= 0.01 ? 3 : 4;
  const text = abs.toLocaleString("en-US", { minimumFractionDigits: abs >= 1 || abs === 0 ? 2 : 0, maximumFractionDigits: digits });
  const shown = abs > 0 && text === "0" ? "<0.0001" : text;
  return `${value < 0 ? "-" : ""}$${shown}`;
}

/** "$15 / 1M characters", or "Not priced yet". */
export function formatPrice(model: Pick<ModelEntry, "price">): string {
  if (model.price === null) return "Not priced yet";
  return `${formatUsd(model.price.micros_per_unit)} / ${model.price.unit}`;
}

/**
 * Reads a dollar amount typed by a person ("25", "$25.50") as micro-USD, within [min, max].
 * Returns an error message instead when it is not a valid amount.
 */
export function parseUsd(text: string, min: number, max: number): { micros: number } | { error: string } {
  const cleaned = text.trim().replace(/^\$/, "").replace(/,/g, "");
  if (!/^\d{1,7}(\.\d{1,2})?$/.test(cleaned)) return { error: "Enter an amount in dollars, such as 25 or 25.50." };
  const [whole = "0", cents = ""] = cleaned.split(".");
  const micros = Number(whole) * MICROS + Number(cents.padEnd(2, "0")) * 10_000;
  if (micros < min || micros > max) return { error: `Enter an amount from ${formatUsd(min)} to ${formatUsd(max)}.` };
  return { micros };
}

/**
 * Only a Stripe Checkout page or this console may receive the browser after "Continue to
 * payment"; anything else in the API's answer is refused rather than followed.
 */
export function safeCheckoutUrl(url: string, origin: string): string | null {
  let parsed: URL;
  try {
    parsed = new URL(url, origin);
  } catch {
    return null;
  }
  if (parsed.origin === origin) return parsed.href;
  if (parsed.protocol === "https:" && parsed.hostname === "checkout.stripe.com") return parsed.href;
  return null;
}

/**
 * Turns streamed 16-bit little-endian mono PCM into float samples. Chunks may split a sample or
 * the 44-byte WAV header; both are carried over to the next chunk.
 */
export class PcmDecoder {
  private carry: Uint8Array = new Uint8Array(0);
  private headerChecked = false;
  private total = 0;

  push(chunk: Uint8Array): Float32Array {
    let bytes: Uint8Array = concat(this.carry, chunk);
    if (!this.headerChecked) {
      if (bytes.length < 4) {
        this.carry = bytes;
        return new Float32Array(0);
      }
      if (bytes[0] === 0x52 && bytes[1] === 0x49 && bytes[2] === 0x46 && bytes[3] === 0x46) {
        if (bytes.length < 44) {
          this.carry = bytes;
          return new Float32Array(0);
        }
        bytes = bytes.subarray(44);
      }
      this.headerChecked = true;
    }
    const usable = bytes.length - (bytes.length % 2);
    const view = new DataView(bytes.buffer, bytes.byteOffset, usable);
    const out = new Float32Array(usable / 2);
    for (let i = 0; i < out.length; i += 1) out[i] = view.getInt16(i * 2, true) / 32768;
    this.carry = bytes.slice(usable);
    this.total += out.length;
    return out;
  }

  /** Samples decoded so far. */
  get samples(): number {
    return this.total;
  }
}

function concat(a: Uint8Array, b: Uint8Array): Uint8Array {
  if (a.length === 0) return b;
  const out = new Uint8Array(a.length + b.length);
  out.set(a, 0);
  out.set(b, a.length);
  return out;
}

/** Peak level of each of `buckets` equal slices, 0..1, for drawing a waveform. */
export function peaks(samples: Float32Array, buckets: number): number[] {
  if (buckets <= 0) return [];
  if (samples.length === 0) return new Array<number>(buckets).fill(0);
  const size = samples.length / buckets;
  return Array.from({ length: buckets }, (_, b) => {
    let peak = 0;
    const end = Math.min(samples.length, Math.floor((b + 1) * size));
    for (let i = Math.floor(b * size); i < end; i += 1) peak = Math.max(peak, Math.abs(samples[i] ?? 0));
    return Math.min(1, peak);
  });
}

export type SnippetLanguage = "curl" | "python" | "typescript";

/** A minimal, copyable request for the model in each language. The key comes from the environment. */
export function snippet(language: SnippetLanguage, model: Pick<ModelEntry, "id" | "voices">, text = "Hello from Semafore."): string {
  const voice = model.voices[0]?.id ?? "default";
  const url = `${PUBLIC_API_ORIGIN}/v1/audio/speech`;
  const body = JSON.stringify({ model: model.id, input: text, voice });
  switch (language) {
    case "curl":
      return [`curl ${url} \\`, `  -H "Authorization: Bearer $SEMAFORE_API_KEY" \\`, `  -H "Content-Type: application/json" \\`, `  -d '${body.replace(/'/g, "'\\''")}' \\`, `  --output speech.wav`].join("\n");
    case "python":
      return [
        "import os, requests",
        "",
        "response = requests.post(",
        `    "${url}",`,
        '    headers={"Authorization": f"Bearer {os.environ[\'SEMAFORE_API_KEY\']}"},',
        `    json=${body},`,
        "    stream=True,",
        ")",
        "response.raise_for_status()",
        'with open("speech.wav", "wb") as f:',
        "    for chunk in response.iter_content(chunk_size=None):",
        "        f.write(chunk)",
      ].join("\n");
    case "typescript":
      return [
        `const response = await fetch("${url}", {`,
        '  method: "POST",',
        "  headers: {",
        "    Authorization: `Bearer ${process.env.SEMAFORE_API_KEY}`,",
        '    "Content-Type": "application/json",',
        "  },",
        `  body: JSON.stringify(${body}),`,
        "});",
        "if (!response.ok) throw new Error(await response.text());",
        "for await (const chunk of response.body!) {",
        "  // 24 kHz 16-bit mono PCM after a 44-byte WAV header: play or save each chunk as it arrives.",
        "}",
      ].join("\n");
  }
}

export const CATEGORY_LABEL: Readonly<Record<ModelEntry["category"], string>> = {
  speech: "Speech",
  speech_to_speech: "Speech to speech",
  speech_recognition: "Speech recognition",
  world_model: "World models",
};

export const STATUS_LABEL: Readonly<Record<ModelEntry["status"], string>> = {
  live: "Live",
  preview: "Preview",
  coming_soon: "Coming soon",
};
