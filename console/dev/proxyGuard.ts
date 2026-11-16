// The dev proxy adds the local API credential to /v1 requests. Without this guard, any web page
// open in the same browser could send requests through it (for example a form POST to
// http://127.0.0.1:5173/v1/...). Only the console's own same-origin requests, and non-browser
// tools that send no browser metadata, are forwarded.
type Headers = Readonly<Record<string, string | string[] | undefined>>;

const LOOPBACK = new Set(["127.0.0.1", "localhost", "[::1]"]);
const one = (value: string | string[] | undefined): string | undefined => (Array.isArray(value) ? value[0] : value);

export function allowProxied(headers: Headers): boolean {
  const host = one(headers.host) ?? "";
  const hostname = host.replace(/:\d+$/, "");
  if (!LOOPBACK.has(hostname)) return false;

  const site = one(headers["sec-fetch-site"]);
  if (site !== undefined && site !== "same-origin") return false;

  const origin = one(headers.origin);
  return origin === undefined || origin === `http://${host}`;
}
