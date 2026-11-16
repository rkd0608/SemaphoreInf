export const HOUR = 3_600_000;
export const DAY = 86_400_000;

export type RangePreset = "24h" | "7d" | "30d";
export const RANGE_PRESETS: readonly { id: RangePreset; label: string }[] = [
  { id: "24h", label: "24 hours" },
  { id: "7d", label: "7 days" },
  { id: "30d", label: "30 days" },
];

export interface UsageWindow {
  readonly from: number;
  readonly to: number;
  /** Chart bucket width in milliseconds. */
  readonly step: number;
}

/**
 * UTC windows aligned to whole hours or days, so repeated renders ask for the same window and
 * buckets line up with the report's own day boundaries. The current hour or day is included.
 */
export function usageWindow(preset: RangePreset, now: number): UsageWindow {
  if (preset === "24h") {
    const to = Math.floor(now / HOUR) * HOUR + HOUR;
    return { from: to - DAY, to, step: HOUR };
  }
  const to = Math.floor(now / DAY) * DAY + DAY;
  return { from: to - (preset === "7d" ? 7 : 30) * DAY, to, step: DAY };
}

/** Changes only when the hour does: windows are hour- or day-aligned, so this is when they can move. */
export const hourOf = (ms: number): number => Math.floor(ms / HOUR);

export const toApiTime = (ms: number): string => new Date(ms).toISOString();
