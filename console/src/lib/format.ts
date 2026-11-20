const EMPTY = "—";
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"] as const;
const pad = (n: number): string => String(n).padStart(2, "0");

export function formatCount(n: number): string {
  if (Math.abs(n) >= 1_000_000) return `${(n / 1_000_000).toFixed(2).replace(/\.?0+$/, "")}M`;
  return Math.round(n).toLocaleString("en-US");
}

export function formatMinutes(minutes: number | null | undefined): string {
  if (minutes === null || minutes === undefined || Number.isNaN(minutes)) return EMPTY;
  const seconds = Math.round(minutes * 60);
  if (seconds < 60) return `${seconds}s`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
  return `${Math.floor(seconds / 3600)}h ${Math.floor((seconds % 3600) / 60)}m`;
}

/** Minutes as a plain number for totals that must match the usage export. */
export function formatMinuteTotal(minutes: number): string {
  return minutes.toLocaleString("en-US", { maximumFractionDigits: minutes < 100 ? 1 : 0 });
}

/** Cost in integer micro-units of the operator's currency (ADR-108). */
export function formatCost(micros: number | null | undefined): string {
  if (micros === null || micros === undefined || Number.isNaN(micros)) return EMPTY;
  const value = micros / 1_000_000;
  if (value !== 0 && Math.abs(value) < 0.01) return "<$0.01";
  return `$${value.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
}

/** A rate in micro-units per session-minute. */
export function formatCostRate(micros: number | null | undefined): string {
  if (micros === null || micros === undefined || Number.isNaN(micros)) return EMPTY;
  if (micros > 0 && micros < 10_000) return "<$0.01/min";
  return `${formatCost(micros)}/min`;
}

/** A gateway measurement (ADR-107): milliseconds under a second, then seconds. */
export function formatLatency(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || Number.isNaN(ms)) return EMPTY;
  if (Math.round(ms) < 1000) return `${Math.round(ms)} ms`;
  const sec = ms / 1000;
  return sec < 10 ? `${sec.toFixed(1)} s` : `${Math.round(sec)} s`;
}

export function formatPercent(ratio: number | null | undefined): string {
  if (ratio === null || ratio === undefined || Number.isNaN(ratio)) return EMPTY;
  const pct = ratio * 100;
  return pct > 0 && pct < 1 ? `${pct.toFixed(1)}%` : `${Math.round(pct)}%`;
}

export function formatUtc(iso: string | null | undefined): string {
  const t = iso ? Date.parse(iso) : NaN;
  if (Number.isNaN(t)) return EMPTY;
  const d = new Date(t);
  return `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]} ${d.getUTCFullYear()}, ${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}:${pad(d.getUTCSeconds())} UTC`;
}

export function formatDay(ms: number, withHour = false): string {
  const d = new Date(ms);
  const day = `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]}`;
  return withHour ? `${day}, ${pad(d.getUTCHours())}:00` : day;
}

export function relativeTime(iso: string | null | undefined, now: number = Date.now()): string {
  const t = iso ? Date.parse(iso) : NaN;
  if (Number.isNaN(t)) return EMPTY;
  const seconds = Math.round(Math.abs(now - t) / 1000);
  if (seconds < 45) return "just now";
  const [value, unit] =
    seconds < 3600 ? [Math.round(seconds / 60), "m"] : seconds < 86400 ? [Math.floor(seconds / 3600), "h"] : [Math.floor(seconds / 86400), "d"];
  return t > now ? `in ${value}${unit}` : `${value}${unit} ago`;
}

/** Opaque IDs such as rev_… are long; keep the prefix and eight characters. */
export function shortId(id: string | null | undefined): string {
  if (!id) return EMPTY;
  const cut = id.indexOf("_");
  const keep = (cut >= 0 ? cut + 1 : 0) + 8;
  return id.length > keep + 2 ? id.slice(0, keep) : id;
}

export function titleCase(code: string): string {
  const words = code.replace(/[_-]+/g, " ").trim();
  return words === "" ? EMPTY : words.charAt(0).toUpperCase() + words.slice(1);
}
