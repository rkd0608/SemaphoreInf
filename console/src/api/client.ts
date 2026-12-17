import type { z } from "zod";
import { SseParser, type SseMessage } from "./sse";

export type Transport = (url: string, init?: RequestInit) => Promise<Response>;

export type ErrorKind =
  | "unauthorized"
  | "forbidden"
  | "not_found"
  | "conflict"
  | "payment_required"
  | "invalid"
  | "too_large"
  | "server"
  | "network"
  | "invalid_response";

const KIND_BY_STATUS: Readonly<Record<number, ErrorKind>> = {
  400: "invalid",
  401: "unauthorized",
  402: "payment_required",
  403: "forbidden",
  404: "not_found",
  409: "conflict",
  422: "too_large",
};

const FALLBACK: Readonly<Record<ErrorKind, string>> = {
  unauthorized: "Your session has ended. Sign in again.",
  forbidden: "Your role does not allow this action.",
  not_found: "That resource was not found.",
  conflict: "The request conflicts with the current state.",
  payment_required: "Your credit or monthly limit does not cover this request.",
  invalid: "The request was not valid.",
  too_large: "The request covers too much data.",
  server: "The API could not complete the request.",
  network: "The API could not be reached.",
  invalid_response: "The API returned a response this console does not understand.",
};

export class ApiError extends Error {
  readonly kind: ErrorKind;
  readonly status: number;
  readonly requestId: string | undefined;
  /** The API's machine error code; docs.semafore.app/errors#<code> explains it. */
  readonly code: string | undefined;

  constructor(kind: ErrorKind, status: number, message?: string, requestId?: string, code?: string) {
    super(message && message !== "" ? message : FALLBACK[kind]);
    this.name = "ApiError";
    this.kind = kind;
    this.status = status;
    this.requestId = requestId;
    this.code = code;
  }
}

/** The API's code shape; anything else is dropped so a response cannot inject a link. */
const API_ERROR_CODE = /^[a-z][a-z_]{0,62}[a-z]$/;

export interface SendOptions {
  readonly body?: unknown;
  readonly idempotencyKey?: string;
  readonly signal?: AbortSignal;
}

export interface Client {
  get<S extends z.ZodType>(path: string, schema: S, signal?: AbortSignal): Promise<z.output<S>>;
  send<S extends z.ZodType>(method: "POST" | "PUT" | "PATCH" | "DELETE", path: string, schema: S, options?: SendOptions): Promise<z.output<S>>;
  /**
   * Sends one request authorized by a short-lived organization key held in memory (the test page's
   * try-app key), without the browser's session cookie.
   */
  sendWithKey<S extends z.ZodType>(key: string, method: "POST", path: string, schema: S, options?: SendOptions): Promise<z.output<S>>;
  /** Fetches a non-JSON download such as the usage CSV. */
  download(path: string): Promise<Blob>;
  /**
   * POSTs a JSON body and returns the open response for the caller to read as a stream, such as
   * generated audio. A refusal before the body starts throws ApiError, like any request.
   */
  sendForStream(path: string, body: unknown, signal?: AbortSignal): Promise<Response>;
  /**
   * Reads a server-sent event stream until it closes or the signal aborts. A refusal before the
   * stream opens throws ApiError, like any read.
   */
  stream(path: string, onMessage: (m: SseMessage) => void, options: { signal: AbortSignal; lastEventId?: string }): Promise<void>;
}

interface Envelope {
  ok?: unknown;
  data?: unknown;
  error?: unknown;
  code?: unknown;
}

async function readEnvelope(response: Response): Promise<Envelope | null> {
  try {
    const parsed: unknown = await response.json();
    return typeof parsed === "object" && parsed !== null ? (parsed as Envelope) : null;
  } catch {
    return null;
  }
}

/**
 * The console never attaches a credential itself. Hosted, the browser sends the HttpOnly session
 * cookie; locally, the dev server adds the Authorization header on its side of the proxy.
 */
export function createClient(transport: Transport = (url, init) => fetch(url, init)): Client {
  async function call(path: string, init: RequestInit): Promise<Response> {
    try {
      return await transport(path, { credentials: "same-origin", ...init, cache: "no-store" });
    } catch (cause) {
      if (cause instanceof DOMException && cause.name === "AbortError") throw cause;
      throw new ApiError("network", 0);
    }
  }

  function failure(response: Response, message?: string, code?: unknown): ApiError {
    const kind = KIND_BY_STATUS[response.status] ?? "server";
    const known = typeof code === "string" && API_ERROR_CODE.test(code) ? code : undefined;
    return new ApiError(kind, response.status, message, response.headers.get("X-Request-ID") ?? undefined, known);
  }

  async function request<S extends z.ZodType>(path: string, init: RequestInit, schema: S): Promise<z.output<S>> {
    const response = await call(path, init);
    const envelope = await readEnvelope(response);
    if (!response.ok || envelope === null || envelope.ok !== true) {
      if (response.ok) throw new ApiError("invalid_response", response.status);
      throw failure(response, typeof envelope?.error === "string" ? envelope.error : undefined, envelope?.code);
    }
    const parsed = schema.safeParse(envelope.data);
    if (!parsed.success) {
      console.error(`Unexpected response from ${path}`, parsed.error.issues);
      throw new ApiError("invalid_response", response.status, undefined, response.headers.get("X-Request-ID") ?? undefined);
    }
    return parsed.data;
  }

  return {
    get: (path, schema, signal) => request(path, { method: "GET", signal }, schema),
    send: (method, path, schema, options = {}) => {
      const headers = new Headers();
      if (options.body !== undefined) headers.set("Content-Type", "application/json");
      if (options.idempotencyKey !== undefined) headers.set("Idempotency-Key", options.idempotencyKey);
      const body = options.body === undefined ? undefined : JSON.stringify(options.body);
      return request(path, { method, headers, body, signal: options.signal }, schema);
    },
    sendWithKey: (key, method, path, schema, options = {}) => {
      if (!/^svc_[A-Za-z0-9_-]{16,}$/.test(key)) return Promise.reject(new ApiError("invalid", 0, "Invalid short-lived key."));
      const headers = new Headers({ Authorization: `Bearer ${key}` });
      if (options.body !== undefined) headers.set("Content-Type", "application/json");
      const body = options.body === undefined ? undefined : JSON.stringify(options.body);
      return request(path, { method, headers, body, signal: options.signal, credentials: "omit" }, schema);
    },
    stream: async (path, onMessage, { signal, lastEventId }) => {
      const headers = new Headers({ Accept: "text/event-stream" });
      if (lastEventId) headers.set("Last-Event-ID", lastEventId);
      const response = await call(path, { method: "GET", headers, signal });
      if (!response.ok) {
        const envelope = await readEnvelope(response);
        throw failure(response, typeof envelope?.error === "string" ? envelope.error : undefined, envelope?.code);
      }
      if (!(response.headers.get("Content-Type") ?? "").startsWith("text/event-stream") || response.body === null) {
        throw new ApiError("invalid_response", response.status);
      }
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      const parser = new SseParser();
      try {
        for (;;) {
          const { done, value } = await reader.read();
          if (done) return;
          for (const message of parser.push(decoder.decode(value, { stream: true }))) onMessage(message);
        }
      } finally {
        reader.releaseLock();
      }
    },
    sendForStream: async (path, body, signal) => {
      const headers = new Headers({ "Content-Type": "application/json" });
      const response = await call(path, { method: "POST", headers, body: JSON.stringify(body), signal });
      if (!response.ok) {
        const envelope = await readEnvelope(response);
        throw failure(response, typeof envelope?.error === "string" ? envelope.error : undefined, envelope?.code);
      }
      if (response.body === null) throw new ApiError("invalid_response", response.status);
      return response;
    },
    download: async (path) => {
      const response = await call(path, { method: "GET" });
      if (!response.ok) {
        const envelope = await readEnvelope(response);
        throw failure(response, typeof envelope?.error === "string" ? envelope.error : undefined, envelope?.code);
      }
      return response.blob();
    },
  };
}

/** One path segment. Dot segments are escaped so a value can never climb out of its place in the path. */
export const seg = (value: string): string => (value === "." || value === ".." ? value.replace(/\./g, "%2E") : encodeURIComponent(value));
