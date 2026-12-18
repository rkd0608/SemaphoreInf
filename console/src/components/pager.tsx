import { useEffect, useState } from "react";
import { PAGE_SIZE, pageOf, type PageSlice } from "../lib/paging";
import { Icon } from "./Icon";

export interface Paged<T> extends PageSlice<T> {
  readonly setPage: (page: number) => void;
}

/**
 * Pages through a list held in memory. The page returns to the first whenever `resetKey` changes
 * (a filter or range), so a reader is never left on page 7 of a different list.
 */
export function usePaged<T>(items: readonly T[], resetKey: unknown = null, size: number = PAGE_SIZE): Paged<T> {
  const [page, setPage] = useState(0);
  useEffect(() => setPage(0), [resetKey]);
  return { ...pageOf(items, page, size), setPage };
}

interface PagerProps<T> {
  readonly paged: Paged<T>;
  /** What the rows are, plural: "sessions", "events". */
  readonly noun: string;
  /** The server has older rows than those loaded (an infinite query). */
  readonly hasMore?: boolean;
  readonly loadingMore?: boolean;
  /** Loads the next server page; the pager moves on once it resolves. */
  readonly onLoadMore?: () => Promise<unknown>;
}

/**
 * Footer for a paged table: where the reader is, and previous / next. Long lists stay one screen
 * tall instead of growing the page. Renders nothing when everything fits on one page.
 */
export function Pager<T>({ paged, noun, hasMore = false, loadingMore = false, onLoadMore }: PagerProps<T>) {
  if (paged.pages <= 1 && !hasMore) return null;
  const onLast = paged.page >= paged.pages - 1;
  const next = () => {
    if (!onLast) {
      paged.setPage(paged.page + 1);
      return;
    }
    if (hasMore && onLoadMore) void onLoadMore().then(() => paged.setPage(paged.page + 1));
  };
  const total = `${paged.total.toLocaleString("en-US")}${hasMore ? "+" : ""}`;
  return (
    <nav className="pager" aria-label={`Pages of ${noun}`}>
      <span className="pager-count num">
        {paged.from.toLocaleString("en-US")}–{paged.to.toLocaleString("en-US")} of {total} {noun}
      </span>
      <span className="pager-controls">
        <button className="btn btn-sm btn-icon" type="button" aria-label="Previous page" disabled={paged.page === 0} onClick={() => paged.setPage(paged.page - 1)}>
          <Icon name="left" size={15} />
        </button>
        <span className="pager-page num" aria-live="polite">
          {loadingMore ? "Loading…" : `Page ${paged.page + 1} of ${paged.pages}${hasMore ? "+" : ""}`}
        </span>
        <button className="btn btn-sm btn-icon" type="button" aria-label="Next page" disabled={loadingMore || (onLast && !hasMore)} onClick={next}>
          <Icon name="right" size={15} />
        </button>
      </span>
    </nav>
  );
}
