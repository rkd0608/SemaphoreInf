import { ApiError, seg } from "../api/client";

/** The API's refusal when a replace would drain the worker before a new one is ready. */
export const REPLACE_GAP_CODE = "replace_gap_unconfirmed";

/** The replace request path; allowGap accepts a gap in service (sema-app app replace --allow-gap). */
export function replaceWorkerPath(base: string, worker: string, app: string, allowGap: boolean): string {
  const path = `${base}/workers/${seg(worker)}/replace?app=${seg(app)}`;
  return allowGap ? `${path}&allow_gap=true` : path;
}

/** Whether an error is the API asking to confirm a gap in service before replacing. */
export function isReplaceGap(error: unknown): boolean {
  return error instanceof ApiError && error.status === 409 && error.code === REPLACE_GAP_CODE;
}

/** What the gap means, for the confirmation. */
export const REPLACE_GAP_EXPLANATION =
  "This app is at its maximum number of workers, so no new worker can start beside this one. " +
  "Replacing it now drains this worker first: its sessions finish, new sessions wait or are refused " +
  "until the new worker is ready (usually a few minutes for a GPU worker). Raise scaling.max_replicas " +
  "to replace without a gap.";
