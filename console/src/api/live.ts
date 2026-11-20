import { useEffect, useRef, useState } from "react";
import type { z } from "zod";
import { ApiError } from "./client";
import { client } from "./runtime";

export type StreamStatus = "connecting" | "live" | "retrying" | "ended";

export interface LiveStream<T> {
  /** Newest last for "append", newest first for "prepend". */
  readonly items: readonly T[];
  readonly status: StreamStatus;
  /** Set when the stream ended for good: access lost, or the API refused it. */
  readonly error: ApiError | undefined;
  /** Rows the stream could not deliver because retention removed them first. */
  readonly gap: boolean;
  /** An informational message from the server, such as output collection being off. */
  readonly notice: string | undefined;
}

export interface LiveOptions {
  readonly kind: string;
  readonly max: number;
  readonly order: "append" | "prepend";
  /** Seconds of history the first connection replays. */
  readonly since?: number;
  readonly paused?: boolean;
}

const RETRY_FIRST_MS = 1_000;
const RETRY_MAX_MS = 30_000;

const sleep = (ms: number, signal: AbortSignal): Promise<void> =>
  new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => { clearTimeout(timer); resolve(); }, { once: true });
  });

/**
 * Follows a commit-ordered stream (ADR-103): reconnects with the last event ID after a drop, so
 * nothing is repeated or missed, backs off while the API is unreachable, and stops when access
 * is lost. Paused, it keeps its position and resumes from it.
 */
export function useLiveStream<S extends z.ZodType>(path: string | null, schema: S, opts: LiveOptions): LiveStream<z.output<S>> {
  const [items, setItems] = useState<readonly z.output<S>[]>([]);
  const [status, setStatus] = useState<StreamStatus>("connecting");
  const [error, setError] = useState<ApiError | undefined>(undefined);
  const [gap, setGap] = useState(false);
  const [notice, setNotice] = useState<string | undefined>(undefined);
  const lastId = useRef<string | undefined>(undefined);
  const { kind, max, order, since, paused = false } = opts;

  useEffect(() => {
    // A new path is a different stream: never show one app's rows under another's name.
    lastId.current = undefined;
    setItems([]);
    setGap(false);
    setNotice(undefined);
    setError(undefined);
  }, [path]);

  useEffect(() => {
    if (path === null || paused) return;
    const controller = new AbortController();
    const { signal } = controller;
    let wait = RETRY_FIRST_MS;
    (async () => {
      while (!signal.aborted) {
        setStatus(lastId.current === undefined ? "connecting" : "retrying");
        let ended = false;
        try {
          const first = lastId.current === undefined && since !== undefined && since > 0;
          const url = first ? `${path}${path.includes("?") ? "&" : "?"}since=${since}` : path;
          await client.stream(
            url,
            (m) => {
              if (m.id !== undefined) lastId.current = m.id;
              if (m.event === kind) {
                const parsed = schema.safeParse(JSON.parse(m.data));
                if (!parsed.success) return;
                setItems((prev) => (order === "append" ? [...prev, parsed.data].slice(-max) : [parsed.data, ...prev].slice(0, max)));
              } else if (m.event === "gap") {
                setGap(true);
              } else if (m.event === "notice") {
                try {
                  const hint = (JSON.parse(m.data) as { hint?: unknown }).hint;
                  setNotice(typeof hint === "string" ? hint : undefined);
                } catch {
                  setNotice(undefined);
                }
              } else if (m.event === "end" && m.data.includes("unauthorized")) {
                ended = true;
                setError(new ApiError("forbidden", 403, "Access to this stream was removed."));
              }
              setStatus("live");
              wait = RETRY_FIRST_MS;
            },
            { signal, lastEventId: lastId.current },
          );
        } catch (cause) {
          if (signal.aborted) return;
          if (cause instanceof ApiError && cause.kind !== "network" && cause.kind !== "server") {
            setError(cause);
            setStatus("ended");
            return;
          }
        }
        if (ended) {
          setStatus("ended");
          return;
        }
        if (signal.aborted) return;
        setStatus("retrying");
        await sleep(wait, signal);
        wait = Math.min(wait * 2, RETRY_MAX_MS);
      }
    })();
    return () => controller.abort();
  }, [path, paused, kind, max, order, since, schema]);

  return { items, status: paused ? "ended" : status, error, gap, notice };
}
