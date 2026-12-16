/**
 * Semafore runs on three public hosts: the landing page at semafore.app, the console (sign-in,
 * organizations, apps) at console.semafore.app, and the API and CLI at api.semafore.app. The
 * landing page's build is the console's; on the marketing hosts it shows only the landing page
 * and sends everything else to the console host, where the session cookie lives.
 */
export const MARKETING_HOSTS: ReadonlySet<string> = new Set(["semafore.app", "www.semafore.app"]);
export const CONSOLE_ORIGIN = "https://console.semafore.app";

export function isMarketingHost(hostname: string): boolean {
  return MARKETING_HOSTS.has(hostname.toLowerCase());
}

/** A console path as a link from the current host: absolute on a marketing host, else as is. */
export function consoleHref(path: string, hostname: string): string {
  if (!path.startsWith("/") || path.startsWith("//")) throw new Error(`not a console path: ${path}`);
  return isMarketingHost(hostname) ? CONSOLE_ORIGIN + path : path;
}

export const MARKETING_ORIGIN = "https://semafore.app";
/** The docs site, its own host (docs-site/, infra/terraform/dns/docs.tf). */
export const DOCS_ORIGIN = "https://docs.semafore.app";
const LOCAL_HOSTS: ReadonlySet<string> = new Set(["localhost", "127.0.0.1", "[::1]"]);

/** A local dev server previews the landing page at /welcome; a hosted console never shows it. */
export function isLocalHost(hostname: string): boolean {
  return LOCAL_HOSTS.has(hostname.toLowerCase());
}

/** Where a console page links to the landing page. */
export function landingHref(hostname: string): string {
  return isLocalHost(hostname) ? "/welcome" : `${MARKETING_ORIGIN}/`;
}
