/** Rows per page for long console lists: about one screen of table rows. */
export const PAGE_SIZE = 25;

export interface PageSlice<T> {
  readonly rows: readonly T[];
  /** Zero-based page shown, clamped into range. */
  readonly page: number;
  readonly pages: number;
  readonly total: number;
  /** One-based position of the first and last row shown; 0 when the list is empty. */
  readonly from: number;
  readonly to: number;
}

/** One page of a list. A page past the end is clamped, so a shrinking list never shows an empty page. */
export function pageOf<T>(items: readonly T[], page: number, size: number = PAGE_SIZE): PageSlice<T> {
  const pages = Math.max(1, Math.ceil(items.length / size));
  const current = Math.min(Math.max(0, page), pages - 1);
  const start = current * size;
  const rows = items.slice(start, start + size);
  return {
    rows,
    page: current,
    pages,
    total: items.length,
    from: rows.length === 0 ? 0 : start + 1,
    to: start + rows.length,
  };
}
