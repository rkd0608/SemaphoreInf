import { useMutation } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { z } from "zod";
import { client } from "../../api/runtime";
import { errorText } from "../../components/ui";
import { safeReturn } from "../../lib/marketing";
import { AuthHead } from "./AuthLayout";

const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const CODE_LENGTH = 6;
const started = z.object({ email: z.string() });
const verified = z.object({ return: z.string() });

interface EmailCodeProps {
  readonly returnPath: string;
  readonly signup: boolean;
  /** Called when the code screen opens or closes, so the page can hide its other choices. */
  readonly onStep?: (step: "email" | "code") => void;
}

/**
 * Email sign-in on the console's own pages: the API asks the identity provider to email a code
 * and checks it, then sets the session cookie. The browser never visits the provider.
 */
export function EmailCode({ returnPath, signup, onStep }: EmailCodeProps) {
  const [email, setEmail] = useState("");
  const [sentTo, setSentTo] = useState<string | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const send = useMutation({
    mutationFn: (address: string) => client.send("POST", "/v1/auth/email/start", started, { body: { email: address } }),
    onSuccess: (sent) => {
      setSentTo(sent.email);
      onStep?.("code");
    },
  });
  const submit = (event: FormEvent) => {
    event.preventDefault();
    const address = email.trim();
    if (!EMAIL.test(address)) {
      setProblem("Enter an email address like you@company.com.");
      return;
    }
    send.mutate(address);
  };
  if (sentTo !== null) {
    return (
      <CodeStep
        email={sentTo}
        returnPath={returnPath}
        resend={() => send.mutate(sentTo)}
        resending={send.isPending}
        resendError={send.isError ? errorText(send.error) : null}
        back={() => {
          setSentTo(null);
          send.reset();
          onStep?.("email");
        }}
      />
    );
  }
  const shown = problem ?? (send.isError ? errorText(send.error) : null);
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
          aria-invalid={shown !== null}
          aria-describedby={shown ? "au-email-problem" : undefined}
          onChange={(e) => {
            setEmail(e.target.value);
            setProblem(null);
          }}
        />
        {shown && (
          <p id="au-email-problem" className="form-error" role="alert">
            {shown}
          </p>
        )}
      </div>
      <button className="btn btn-primary" type="submit" disabled={send.isPending}>
        {send.isPending ? "Sending…" : signup ? "Create account" : "Email me a sign-in code"} <span className="mk-arrow">→</span>
      </button>
    </form>
  );
}

interface CodeStepProps {
  readonly email: string;
  readonly returnPath: string;
  readonly resend: () => void;
  readonly resending: boolean;
  readonly resendError: string | null;
  readonly back: () => void;
}

function CodeStep({ email, returnPath, resend, resending, resendError, back }: CodeStepProps) {
  const [code, setCode] = useState("");
  const [resent, setResent] = useState(false);
  const verify = useMutation({
    mutationFn: (digits: string) =>
      client.send("POST", "/v1/auth/email/verify", verified, { body: { email, code: digits, return: safeReturn(returnPath) } }),
    // A full load, so the console starts with the new session cookie.
    onSuccess: (done) => window.location.assign(safeReturn(done.return)),
  });
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (code.length === CODE_LENGTH) verify.mutate(code);
  };
  const problem = verify.isError ? errorText(verify.error) : resendError;
  return (
    <div className="au-view au-view-inner">
      <AuthHead
        eyebrow="Check your inbox"
        title="Enter the code"
        sub={
          <>
            We sent a {CODE_LENGTH}-digit code to <strong>{email}</strong>. It expires in a few minutes.
          </>
        }
      />
      <form className="au-form" onSubmit={submit} noValidate>
        <div className="au-field">
          <label htmlFor="au-code">Sign-in code</label>
          <input
            id="au-code"
            className="input au-code"
            inputMode="numeric"
            autoComplete="one-time-code"
            autoFocus
            maxLength={CODE_LENGTH}
            placeholder="••••••"
            value={code}
            aria-invalid={problem !== null}
            aria-describedby={problem ? "au-code-problem" : undefined}
            onChange={(e) => {
              const digits = e.target.value.replace(/\D/g, "").slice(0, CODE_LENGTH);
              setCode(digits);
              verify.reset();
              if (digits.length === CODE_LENGTH && !verify.isPending) verify.mutate(digits);
            }}
          />
          {problem && (
            <p id="au-code-problem" className="form-error" role="alert">
              {problem}
            </p>
          )}
        </div>
        <button className="btn btn-primary" type="submit" disabled={code.length !== CODE_LENGTH || verify.isPending || verify.isSuccess}>
          {verify.isPending || verify.isSuccess ? "Signing in…" : "Verify and continue"} <span className="mk-arrow">→</span>
        </button>
      </form>
      <p className="au-switch">
        {resent && !resending && !resendError ? "Sent again. " : "Didn't get it? "}
        <button
          type="button"
          className="linklike"
          disabled={resending}
          onClick={() => {
            setResent(true);
            resend();
          }}
        >
          Resend code
        </button>{" "}
        ·{" "}
        <button type="button" className="linklike" onClick={back}>
          Use another email
        </button>
      </p>
    </div>
  );
}
