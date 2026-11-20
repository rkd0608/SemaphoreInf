import { describe, expect, it } from "vitest";
import { SseParser } from "./sse";

describe("SseParser", () => {
  it("splits messages across chunks and keeps the cursor", () => {
    const p = new SseParser();
    expect(p.push("retry: 2000\n\nid: 5.1\nevent: log\nda")).toEqual([]);
    expect(p.push('ta: {"a":1}\n\n: heartbeat\nid: 9.0\n\n')).toEqual([
      { event: "log", data: '{"a":1}', id: "5.1" },
      { event: "message", data: "", id: "9.0" },
    ]);
  });
  it("handles CRLF, multi-line data and fields without a value", () => {
    const p = new SseParser();
    expect(p.push("event: notice\r\ndata: one\r\ndata: two\r\n\r\n")).toEqual([{ event: "notice", data: "one\ntwo", id: undefined }]);
    expect(p.push("data\n\n")).toEqual([{ event: "message", data: "", id: undefined }]);
  });
});
