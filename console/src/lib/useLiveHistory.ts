import { useEffect, useState } from "react";

const MAX_SAMPLES = 60;

/** Keeps the values seen while the page is open. Nothing is stored, so it starts empty. */
export function useLiveHistory(value: number | undefined, updatedAt: number): readonly number[] {
  const [samples, setSamples] = useState<readonly number[]>([]);
  useEffect(() => {
    if (value === undefined || updatedAt === 0) return;
    setSamples((prev) => [...prev, value].slice(-MAX_SAMPLES));
  }, [value, updatedAt]);
  return samples;
}
