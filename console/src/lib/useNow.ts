import { useEffect, useState } from "react";

/** The current time, refreshed on an interval, so "last 24 hours" keeps moving in a tab left open. */
export function useNow(intervalMs: number = 60_000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(id);
  }, [intervalMs]);
  return now;
}
