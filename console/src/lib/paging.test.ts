import { describe, expect, it } from "vitest";
import { pageOf } from "./paging";

const items = Array.from({ length: 62 }, (_, i) => i);

describe("pageOf", () => {
  it("returns the first page and its range", () => {
    const p = pageOf(items, 0, 25);
    expect(p.rows).toEqual(items.slice(0, 25));
    expect(p).toMatchObject({ page: 0, pages: 3, total: 62, from: 1, to: 25 });
  });

  it("returns a short last page", () => {
    const p = pageOf(items, 2, 25);
    expect(p.rows).toEqual(items.slice(50));
    expect(p).toMatchObject({ page: 2, from: 51, to: 62 });
  });

  it("clamps a page past the end to the last page, e.g. after a filter shrinks the list", () => {
    expect(pageOf(items.slice(0, 10), 4, 25)).toMatchObject({ page: 0, pages: 1, from: 1, to: 10 });
  });

  it("clamps a negative page to the first", () => {
    expect(pageOf(items, -3, 25).page).toBe(0);
  });

  it("describes an empty list as one empty page", () => {
    expect(pageOf([], 0, 25)).toMatchObject({ rows: [], page: 0, pages: 1, total: 0, from: 0, to: 0 });
  });

  it("does not change the input", () => {
    const input = [3, 1, 2];
    pageOf(input, 0, 2);
    expect(input).toEqual([3, 1, 2]);
  });
});
