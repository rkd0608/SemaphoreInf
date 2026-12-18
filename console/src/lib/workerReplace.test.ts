import { describe, expect, it } from "vitest";
import { ApiError } from "../api/client";
import { isReplaceGap, replaceWorkerPath, REPLACE_GAP_CODE } from "./workerReplace";

describe("worker replace gap (hardening 2026-12-17)", () => {
  it("builds the replace path, adding allow_gap only when confirmed", () => {
    expect(replaceWorkerPath("/v1/orgs/o", "w 1", "echo", false)).toBe("/v1/orgs/o/workers/w%201/replace?app=echo");
    expect(replaceWorkerPath("/v1/orgs/o", "w1", "echo", true)).toBe("/v1/orgs/o/workers/w1/replace?app=echo&allow_gap=true");
  });

  it("recognises only the API's 409 replace_gap_unconfirmed", () => {
    expect(isReplaceGap(new ApiError("conflict", 409, "gap", undefined, REPLACE_GAP_CODE))).toBe(true);
    expect(isReplaceGap(new ApiError("conflict", 409, "other", undefined, "state_conflict"))).toBe(false);
    expect(isReplaceGap(new ApiError("server", 503, "x", undefined, REPLACE_GAP_CODE))).toBe(false);
    expect(isReplaceGap(new Error(REPLACE_GAP_CODE))).toBe(false);
    expect(isReplaceGap(undefined)).toBe(false);
  });
});
