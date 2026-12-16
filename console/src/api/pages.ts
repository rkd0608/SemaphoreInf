import type { z } from "zod";
import type { Client } from "./client";

/** Complete bounded iteration. A failure never returns a partial statement. */
export async function collectPages<S extends z.ZodType, T>(
  client: Client,
  path: string,
  schema: S,
  rows: (page: z.output<S>) => T[],
  next: (page: z.output<S>) => string | undefined,
  signal?: AbortSignal,
): Promise<T[]> {
  const result: T[] = [];
  const seen = new Set<string>();
  let cursor = "";
  for (let i = 0; i < 10000; i++) {
    const query = new URLSearchParams({ page: "1" });
    if (cursor) query.set("cursor", cursor);
    const page = await client.get(`${path}?${query}`, schema, signal);
    result.push(...rows(page));
    if (result.length > 100000) throw new Error("This complete list exceeds the console limit. Use cursor pages through the API.");
    cursor = next(page) ?? "";
    if (!cursor) return result;
    if (seen.has(cursor)) throw new Error("The API repeated a page cursor.");
    seen.add(cursor);
  }
  throw new Error("This list exceeds the page limit. Use cursor pages through the API.");
}
