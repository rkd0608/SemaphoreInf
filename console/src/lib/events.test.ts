import { describe, expect, it } from "vitest";
import type { ConsoleEvent } from "../api/schemas";
import { describeEvent, endReason, phaseLabel, phaseTone, sessionState, workerId, workerRegion } from "./events";

const ev = (kind: string, fields: Record<string, unknown> = {}): ConsoleEvent => ({ id: 1, at: "2026-11-20T10:00:00Z", kind, app: "echo", subject: "s", fields });

describe("events in plain language", () => {
  it("describes sessions, replicas and workers", () => {
    expect(describeEvent(ev("session.moved")).text).toBe("Session moved to another worker");
    expect(describeEvent(ev("session.ended", { reason: "replica_lost" }))).toEqual({ text: "Session ended", sub: "its worker was lost", dot: "other" });
    expect(describeEvent(ev("session.ended", { reason: "closed" })).dot).toBe("phase");
    expect(describeEvent(ev("replica.suspect")).text).toBe("Worker stopped answering");
    expect(describeEvent(ev("worker.terminated", { release_reason: "idle_surplus" })).sub).toBe("idle surplus");
    expect(describeEvent(ev("something.new")).text).toBe("something.new");
  });
  it("names end reasons and keeps unknown codes readable", () => {
    expect(endReason("max_duration")).toBe("reached its time limit");
    expect(endReason("brand_new_code")).toBe("brand new code");
    expect(endReason(undefined)).toBe("");
  });
  it("shows a region, never the cloud", () => {
    expect(workerRegion("012345678901/us-east-1/subnet-1")).toBe("US East");
    expect(workerRegion("project-e00x/eu-north1/vpcsubnet-1")).toBe("Europe North");
    expect(workerRegion("p/ap-south-9/s")).toBe("ap-south-9");
    expect(workerRegion(undefined)).toBe("—");
  });
  it("tells workers apart by their random tail", () => {
    expect(workerId("prod-aws-l4-0a1b2c3d4e5f6789")).toBe("w-0a1b2c");
    expect(workerId("prod-aws-l4-ffee00112233")).toBe("w-ffee00");
    expect(workerId(undefined)).toBe("—");
  });
  it("labels phases and session states", () => {
    expect(phaseTone("ready")).toBe("good");
    expect(phaseTone("lost")).toBe("bad");
    expect(phaseLabel("idle")).toBe("Ready, idle");
    expect(sessionState({ state: "admitted", moved: false }).label).toBe("Waiting");
    expect(sessionState({ state: "connected", moved: true }).label).toBe("Connected · moved");
    expect(sessionState({ state: "ended", end_reason: "handshake_failed", moved: false }).tone).toBe("bad");
  });
});
