import { useState, type FormEvent } from "react";
import { REALTIME_CONSOLE } from "../../lib/realtime/flags";
import { Link, Navigate, useLocation, useSearchParams } from "react-router";
import { useLoginProviders } from "../../api/hooks";
import { isDemo } from "../../api/runtime";
import { Glyph } from "../../components/marketing/glyphs";
import { Skeleton } from "../../components/ui";
import { BRAND, PROVIDER_LABELS, buttonProviders, loginHref, safeReturn } from "../../lib/marketing";
import { AuthHead, AuthLayout } from "./AuthLayout";
import { EmailCode } from "./EmailCode";

const LOCAL_HOSTS = ["localhost", "127.0.0.1", "[::1]"];
/** A local API with a dev-server credential. Demo mode shows the hosted pages instead. */
export const isLocalConsole = (): boolean => !isDemo && LOCAL_HOSTS.includes(window.location.hostname);
const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

/** Local consoles use a credential held by the dev server; hosted ones use the identity provider. */
function LocalCredential() {
  return (
    <>
      <p className="au-sub">The local API did not accept this console. Start the dev server with an organization credential in its environment. The browser never sees it.</p>
      <pre className="au-pre">SEMA_CONSOLE_TOKEN=… npm run dev</pre>
      <a className="btn" href="/">
        Try again
      </a>
    </>
  );
}

function GoogleMark() {
  return (
    <svg width="17" height="17" viewBox="0 0 24 24" aria-hidden="true">
      <path fill="#4285F4" d="M23.5 12.27c0-.85-.08-1.67-.22-2.45H12v4.64h6.45a5.5 5.5 0 0 1-2.39 3.62v3h3.87c2.26-2.09 3.57-5.17 3.57-8.81Z" />
      <path fill="#34A853" d="M12 24c3.24 0 5.95-1.07 7.93-2.92l-3.87-3c-1.07.72-2.45 1.15-4.06 1.15-3.12 0-5.77-2.11-6.71-4.95H1.29v3.1A12 12 0 0 0 12 24Z" />
      <path fill="#FBBC05" d="M5.29 14.28a7.2 7.2 0 0 1 0-4.56v-3.1H1.29a12 12 0 0 0 0 10.76l4-3.1Z" />
      <path fill="#EA4335" d="M12 4.77c1.76 0 3.34.61 4.59 1.8l3.43-3.43A11.5 11.5 0 0 0 12 0 12 12 0 0 0 1.29 6.62l4 3.1C6.23 6.88 8.88 4.77 12 4.77Z" />
    </svg>
  );
}

function ProviderMark({ provider }: { provider: string }) {
  if (provider === "google") return <GoogleMark />;
  if (provider === "github") return <Glyph name="github" size={17} />;
  return <Glyph name="lock" size={17} />;
}

function EmailForm({ returnPath, signup }: { returnPath: string; signup: boolean }) {
  const [email, setEmail] = useState("");
  const [problem, setProblem] = useState<string | null>(null);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!EMAIL.test(email.trim())) {
      setProblem("Enter an email address like you@company.com.");
      return;
    }
    window.location.assign(loginHref(returnPath, { provider: "email", email, signup }));
  };
  return (
    <form className="au-form" onSubmit={submit} noValidate>
      <div className="au-field">
        <label htmlFor="au-email">Work email</label>
        <input
          id="au-email"
          className="input"
          type="email"
          autoComplete="email"
          placeholder="you@company.com"
          value={email}
          aria-invalid={problem !== null}
          aria-describedby={problem ? "au-email-problem" : undefined}
          onChange={(e) => {
            setEmail(e.target.value);
            setProblem(null);
          }}
        />
        {problem && (
          <p id="au-email-problem" className="form-error">
            {problem}
          </p>
        )}
      </div>
      <button className="btn btn-primary" type="submit">
        Email me a sign-in code <span className="mk-arrow">→</span>
      </button>
    </form>
  );
}

interface ChoicesProps {
  readonly returnPath: string;
  readonly signup: boolean;
  readonly onStep: (step: "email" | "code") => void;
  readonly codeStep: boolean;
}

/**
 * One button per sign-in provider the API offers, then email. Provider buttons go straight to
 * Google or GitHub; email codes are entered here when the API offers them.
 */
function SignInChoices({ returnPath, signup, onStep, codeStep }: ChoicesProps) {
  const offered = useLoginProviders();
  if (offered.isPending) {
    return (
      <div className="au-actions" aria-busy="true">
        <Skeleton height={40} />
        <Skeleton height={40} />
      </div>
    );
  }
  const listed = offered.data?.providers ?? [];
  const buttons = buttonProviders(listed);
  const email = listed.includes("email");
  const ownCode = email && offered.data?.emailCode === true;
  const verb = signup ? "Sign up" : "Continue";
  if (buttons.length === 0 && !email) {
    return (
      <div className="au-actions">
        <a className="btn btn-primary" href={loginHref(returnPath, { signup })}>
          {signup ? "Create your account" : "Continue to sign in"} <span className="mk-arrow">→</span>
        </a>
        <p className="au-hint">You'll continue to our identity provider and come straight back here.</p>
      </div>
    );
  }
  return (
    <>
      {buttons.length > 0 && !codeStep && (
        <div className="au-actions">
          {buttons.map((p) => (
            <a key={p} className="btn" href={loginHref(returnPath, { provider: p, signup })}>
              <ProviderMark provider={p} /> {verb} with {PROVIDER_LABELS[p] ?? p}
            </a>
          ))}
        </div>
      )}
      {buttons.length > 0 && email && !codeStep && <div className="au-divider">or with email</div>}
      {ownCode && <EmailCode returnPath={returnPath} signup={signup} onStep={onStep} />}
      {email && !ownCode && <EmailForm returnPath={returnPath} signup={signup} />}
    </>
  );
}

/** /login: sign in to an existing account, then return to the page that asked. */
export function Login() {
  const [params] = useSearchParams();
  const back = safeReturn(params.get("return"));
  const local = isLocalConsole();
  const [codeStep, setCodeStep] = useState(false);
  const onStep = (step: "email" | "code") => setCodeStep(step === "code");
  return (
    <AuthLayout topLink={!local && <>No account? <Link to="/signup">Sign up</Link></>}>
      <div className="au-view">
        {!codeStep && <AuthHead eyebrow="Welcome back" title={<>Sign in to <em>{BRAND}</em></>} sub={!local && "Pick up your apps, sessions and keys where you left them."} />}
        {local ? <LocalCredential /> : <SignInChoices returnPath={back} signup={false} onStep={onStep} codeStep={codeStep} />}
        {!local && !codeStep && (
          <p className="au-switch">
            New to {BRAND}? <Link to="/signup">Create an account</Link>
          </p>
        )}
      </div>
    </AuthLayout>
  );
}

/** /signup: Auth0 creates the account; the console then asks for an organization. */
export function Signup() {
  const [params] = useSearchParams();
  // The realtime catalog sends visitors here with ?return=/go/models/…; elsewhere sign-up lands on "/".
  const back = REALTIME_CONSOLE ? safeReturn(params.get("return")) : "/";
  const fromModel = back.startsWith("/go/models/");
  const [codeStep, setCodeStep] = useState(false);
  if (isLocalConsole()) return <Navigate to="/login" replace />;
  const onStep = (step: "email" | "code") => setCodeStep(step === "code");
  return (
    <AuthLayout topLink={<>Have an account? <Link to="/login">Sign in</Link></>}>
      <div className="au-view">
        {!codeStep && (
          <AuthHead
            eyebrow="Step 1 of 2 · Account"
            title={fromModel ? <>Talk to it <em>live</em></> : <>Ship your first <em>live</em> session today</>}
            sub={fromModel ? "Sign up and get $5 of free credit for the playground. No card. Name your organization and you land in the playground." : "About ten minutes from install to a live endpoint with the CPU echo template. After you sign up, name your organization and you're in."}
          />
        )}
        <SignInChoices returnPath={back} signup onStep={onStep} codeStep={codeStep} />
        {!codeStep && (
          <>
            <p className="au-hint" style={{ textAlign: "center" }}>
              By continuing you agree to the {BRAND} Terms and Privacy Policy.
            </p>
            <p className="au-switch">
              Already have an account? <Link to="/login">Sign in</Link>
            </p>
          </>
        )}
      </div>
    </AuthLayout>
  );
}

/** Sends a signed-out visitor to /login, remembering where they were going. */
export function RequireSignIn() {
  const location = useLocation();
  const back = safeReturn(location.pathname + location.search);
  return <Navigate to={back === "/" ? "/login" : `/login?return=${encodeURIComponent(back)}`} replace />;
}
