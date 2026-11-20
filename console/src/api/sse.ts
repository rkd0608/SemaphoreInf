// Server-sent event parsing (ADR-103). The console reads streams through its own transport, so
// hosted cookies, the local dev proxy and demo fixtures all work as they do for plain reads.

export interface SseMessage {
  readonly event: string;
  readonly data: string;
  /** The cursor after this message, when it carried one. */
  readonly id: string | undefined;
}

/** Splits a text/event-stream body into messages. Comments and unknown fields are ignored. */
export class SseParser {
  private buffer = "";
  private event = "";
  private data: string[] = [];
  private id: string | undefined;

  push(chunk: string): SseMessage[] {
    this.buffer += chunk;
    const out: SseMessage[] = [];
    let newline = this.buffer.search(/\r?\n/);
    while (newline >= 0) {
      const line = this.buffer.slice(0, newline);
      this.buffer = this.buffer.slice(newline + (this.buffer[newline] === "\r" ? 2 : 1));
      if (line === "") {
        if (this.data.length > 0 || this.id !== undefined) {
          out.push({ event: this.event || "message", data: this.data.join("\n"), id: this.id });
        }
        this.event = "";
        this.data = [];
        this.id = undefined;
      } else if (!line.startsWith(":")) {
        const colon = line.indexOf(":");
        const field = colon < 0 ? line : line.slice(0, colon);
        const value = colon < 0 ? "" : line.slice(colon + 1).replace(/^ /, "");
        if (field === "event") this.event = value;
        else if (field === "data") this.data.push(value);
        else if (field === "id" && !value.includes("\0")) this.id = value;
      }
      newline = this.buffer.search(/\r?\n/);
    }
    return out;
  }
}
