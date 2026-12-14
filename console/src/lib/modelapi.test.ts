import { describe, expect, it } from "vitest";
import { estimateMicros, formatPrice, formatUsd, parseUsd, PcmDecoder, peaks, safeCheckoutUrl, snippet } from "./modelapi";

const perChar = { price: { unit: "1M characters", micros_per_unit: 15_000_000 } };

describe("estimateMicros", () => {
  it("charges per character, rounded up to whole micro-USD", () => {
    expect(estimateMicros(perChar, 71)).toBe(1065);
    expect(estimateMicros(perChar, 1)).toBe(15);
    expect(estimateMicros({ price: { unit: "1M characters", micros_per_unit: 1 } }, 1)).toBe(1);
  });
  it("is zero for no text and null for an unpriced model", () => {
    expect(estimateMicros(perChar, 0)).toBe(0);
    expect(estimateMicros({ price: null }, 10)).toBeNull();
  });
  it("does not guess for a price that is not per character", () => {
    expect(estimateMicros({ price: { unit: "session minute", micros_per_unit: 60_000 } }, 100)).toBe(0);
  });
});

describe("formatUsd", () => {
  it.each([
    [0, "$0.00"],
    [1065, "$0.0011"],
    [60_000, "$0.06"],
    [250_000, "$0.25"],
    [15_000_000, "$15.00"],
    [1_204_500_000, "$1,204.50"],
    [-2_000_000, "-$2.00"],
    [10, "$<0.0001"],
  ])("formats %i micro-USD as %s", (micros, text) => {
    expect(formatUsd(micros)).toBe(text);
  });
  it("shows a dash for a missing amount", () => {
    expect(formatUsd(null)).toBe("—");
  });
});

describe("formatPrice", () => {
  it("names the unit", () => {
    expect(formatPrice(perChar)).toBe("$15.00 / 1M characters");
    expect(formatPrice({ price: null })).toBe("Not priced yet");
  });
});

describe("parseUsd", () => {
  const min = 5_000_000;
  const max = 1_000_000_000;
  it("reads dollars and cents", () => {
    expect(parseUsd("25", min, max)).toEqual({ micros: 25_000_000 });
    expect(parseUsd(" $25.5 ", min, max)).toEqual({ micros: 25_500_000 });
    expect(parseUsd("1,000", min, max)).toEqual({ micros: 1_000_000_000 });
  });
  it.each(["", "abc", "25.555", "-5", "1e3"])("refuses %j", (text) => {
    expect(parseUsd(text, min, max)).toHaveProperty("error");
  });
  it("refuses amounts outside the range", () => {
    expect(parseUsd("4.99", min, max)).toEqual({ error: "Enter an amount from $5.00 to $1,000.00." });
    expect(parseUsd("1000.01", min, max)).toHaveProperty("error");
  });
});

describe("safeCheckoutUrl", () => {
  const origin = "https://console.semafore.app";
  it("allows Stripe Checkout and this console", () => {
    expect(safeCheckoutUrl("https://checkout.stripe.com/c/pay/cs_test_1", origin)).toBe("https://checkout.stripe.com/c/pay/cs_test_1");
    expect(safeCheckoutUrl("/acme/billing?topup=ok", origin)).toBe("https://console.semafore.app/acme/billing?topup=ok");
  });
  it.each(["https://evil.example/pay", "http://checkout.stripe.com/x", "javascript:alert(1)", "https://checkout.stripe.com.evil.example/"])("refuses %s", (url) => {
    expect(safeCheckoutUrl(url, origin)).toBeNull();
  });
});

describe("PcmDecoder", () => {
  const pcm = (...values: number[]): Uint8Array => {
    const out = new Uint8Array(values.length * 2);
    const view = new DataView(out.buffer);
    values.forEach((v, i) => view.setInt16(i * 2, v, true));
    return out;
  };

  it("decodes little-endian samples across split chunks", () => {
    const bytes = pcm(16384, -32768, 32767);
    const d = new PcmDecoder();
    const a = d.push(bytes.subarray(0, 5));
    const b = d.push(bytes.subarray(5));
    expect(Array.from(a)).toEqual([0.5, -1]);
    expect(Array.from(b)).toEqual([32767 / 32768]);
    expect(d.samples).toBe(3);
  });

  it("skips a WAV header, even one split across chunks", () => {
    const header = new Uint8Array(44);
    header.set([0x52, 0x49, 0x46, 0x46]);
    const all = new Uint8Array([...header, ...pcm(8192)]);
    const d = new PcmDecoder();
    expect(d.push(all.subarray(0, 2))).toHaveLength(0);
    expect(d.push(all.subarray(2, 30))).toHaveLength(0);
    expect(Array.from(d.push(all.subarray(30)))).toEqual([0.25]);
  });
});

describe("peaks", () => {
  it("takes the loudest sample of each slice", () => {
    expect(peaks(new Float32Array([0.1, -0.8, 0.3, 0.2]), 2)).toEqual([expect.closeTo(0.8, 5), expect.closeTo(0.3, 5)]);
    expect(peaks(new Float32Array(0), 3)).toEqual([0, 0, 0]);
    expect(peaks(new Float32Array([1]), 0)).toEqual([]);
  });
});

describe("snippet", () => {
  const model = { id: "qwen3-tts", voices: [{ id: "aiden", name: "Aiden" }] };
  it("calls the public endpoint with the key from the environment", () => {
    for (const lang of ["curl", "python", "typescript"] as const) {
      const code = snippet(lang, model);
      expect(code).toContain("https://api.semafore.app/v1/audio/speech");
      expect(code).toContain("SEMAFORE_API_KEY");
      expect(code).toContain('"model":"qwen3-tts"');
      expect(code).toContain('"voice":"aiden"');
    }
  });
  it("escapes single quotes in the curl body", () => {
    expect(snippet("curl", model, "it's")).toContain("it'\\''s");
  });
});
