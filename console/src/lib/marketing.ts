/** Shared facts and helpers for the public landing page and the sign-in pages. */

export const BRAND = "Semafore";
export const SITE_ORIGIN = "https://semafore.app";
/** The release download host; the console origin cannot serve /install because it routes every path to the app. */
export const INSTALL_COMMAND = "curl -fsSL https://get.semafore.app/install | bash";
export const SALES_EMAIL = "sales@semafore.app";

/** Pages that are not a useful place to come back to after signing in. */
const NO_RETURN = ["/login", "/signup", "/welcome", "/v1"];

/** A same-origin console path to return to after sign-in, or "/" for anything else. */
export function safeReturn(path: string | null | undefined): string {
  if (!path || !path.startsWith("/") || path.startsWith("//") || path.includes("\\")) return "/";
  const probe = "https://console.invalid";
  let url: URL;
  try {
    url = new URL(path, probe);
  } catch {
    return "/";
  }
  if (url.origin !== probe) return "/";
  if (NO_RETURN.some((p) => url.pathname === p || url.pathname.startsWith(`${p}/`))) return "/";
  return url.pathname + url.search;
}

export interface LoginChoice {
  /** A provider the API lists at /v1/auth/providers, such as google, github or email. */
  readonly provider?: string;
  /** Opens the identity provider's sign-up screen instead of sign-in. */
  readonly signup?: boolean;
  /** For the email provider: the address the code is sent to. */
  readonly email?: string;
}

/** The hosted sign-in route (OIDC via Auth0). The API checks every parameter again. */
export function loginHref(returnPath: string | null | undefined, choice: LoginChoice = {}): string {
  const params = new URLSearchParams({ return: safeReturn(returnPath) });
  if (choice.provider) params.set("provider", choice.provider);
  if (choice.signup) params.set("intent", "signup");
  if (choice.email && choice.provider === "email") params.set("login_hint", choice.email.trim());
  return `/v1/auth/login?${params.toString()}`;
}

/** Display order and labels for the sign-in buttons. Unknown providers keep the API's order after these. */
export const PROVIDER_LABELS: Readonly<Record<string, string>> = { google: "Google", github: "GitHub", sso: "single sign-on" };

/** The buttons to draw: every listed provider except email, which has its own form. */
export function buttonProviders(listed: readonly string[]): string[] {
  const known = Object.keys(PROVIDER_LABELS);
  const rank = (p: string) => (known.includes(p) ? known.indexOf(p) : known.length);
  return listed.filter((p) => p !== "email").sort((a, b) => rank(a) - rank(b));
}

export interface MoneyParts {
  readonly dollars: string;
  readonly cents: string;
}

/** Monthly estimate for the pricing slider. Inputs that are not positive and finite cost nothing. */
export function estimateMonthlyCost(minutes: number, ratePerMinute: number): MoneyParts {
  const total = minutes * ratePerMinute;
  const cents = Number.isFinite(total) && total > 0 ? Math.round(total * 100) : 0;
  return { dollars: Math.floor(cents / 100).toLocaleString("en-US"), cents: String(cents % 100).padStart(2, "0") };
}

/** Example per-minute rates shown on the landing page until published pricing exists. */
export const EXAMPLE_RATES = [
  { id: "cpu", label: "CPU", rate: 0.002 },
  { id: "l40s", label: "L40S", rate: 0.028 },
  { id: "h100", label: "H100", rate: 0.062 },
] as const;

export const MAX_ORG_NAME = 80;

/** The API's rule for organization names: 1–80 characters, no control characters. Null means it is fine. */
export function orgNameProblem(name: string): string | null {
  const trimmed = name.trim();
  if (trimmed === "") return "Enter a name for your organization.";
  if (trimmed.length > MAX_ORG_NAME) return `Use ${MAX_ORG_NAME} characters or fewer.`;
  if ([...trimmed].some((c) => c.charCodeAt(0) < 32 || c.charCodeAt(0) === 127)) return "Remove the control characters from the name.";
  return null;
}
