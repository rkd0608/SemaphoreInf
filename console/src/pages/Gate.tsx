import { isDemo } from "../api/runtime";
import { BrandMark } from "../components/Icon";
import { LoadError } from "../components/ui";

/** Shown when the API refuses the request: no session (hosted) or no proxy credential (local). */
export function SignIn() {
  const local = ["localhost", "127.0.0.1", "[::1]"].includes(window.location.hostname);
  return (
    <div className="gate">
      <div className="card gate-card">
        <BrandMark />
        <h1>Sign in to Semaphore</h1>
        {local ? (
          <>
            <p>The local API did not accept this console. Start the dev server with an organization credential in its environment. The browser never sees it.</p>
            <pre>SEMA_CONSOLE_TOKEN=… npm run dev</pre>
            <a className="btn" href="/">
              Try again
            </a>
          </>
        ) : (
          <>
            <p>Use your organization's identity provider. You will return here once you are signed in.</p>
            <a className="btn btn-primary" href={`/v1/auth/login?return=${encodeURIComponent(window.location.pathname + window.location.search)}`}>
              Continue with single sign-on
            </a>
          </>
        )}
      </div>
    </div>
  );
}

export function Blocked({ title, error, retry, children }: { title: string; error?: unknown; retry?: () => void; children?: React.ReactNode }) {
  return (
    <div className="gate">
      <div className="card gate-card">
        <BrandMark />
        <h1>{title}</h1>
        {children && <p>{children}</p>}
        {error !== undefined && <LoadError error={error} retry={retry} />}
        {isDemo && <p className="faint">Demo mode is on.</p>}
      </div>
    </div>
  );
}
