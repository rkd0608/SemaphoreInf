import { useMutation, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useSearchParams } from "react-router";
import { ApiError } from "../api/client";
import { client } from "../api/runtime";
import * as s from "../api/schemas";
import { LoadError } from "../components/ui";
import { relativeTime } from "../lib/format";
import { AuthHead, AuthLayout } from "./auth/AuthLayout";
import { RequireSignIn } from "./auth/Login";

/** XXXX-XXXX as the CLI shows it; typing is forgiving (case, spaces, dash). */
export function normalize(code: string): string {
  const compact = code.toUpperCase().replace(/[\s-]/g, "");
  return compact.length === 8 ? `${compact.slice(0, 4)}-${compact.slice(4)}` : compact;
}

/**
 * Approve a CLI sign-in (ADR-098). The person signs in here, compares the code with their
 * terminal, and approves or denies it. The CLI then receives a session for this person.
 */
export function CliAuthorize() {
  const [params, setParams] = useSearchParams();
  const code = normalize(params.get("code") ?? "");
  const [typed, setTyped] = useState(code);

  const pending = useQuery({
    queryKey: ["cli-device", code],
    enabled: code.length === 9,
    retry: false,
    queryFn: ({ signal }) => client.get(`/v1/auth/cli/device?code=${encodeURIComponent(code)}`, s.deviceLogin, signal),
  });
  const decide = useMutation({
    mutationFn: (approve: boolean) =>
      client.send("POST", "/v1/auth/cli/device/decide", s.deviceDecision, { body: { user_code: code, approve } }),
  });

  if (pending.error instanceof ApiError && pending.error.kind === "unauthorized") return <RequireSignIn />;

  let body: React.ReactNode;
  if (code.length !== 9) {
    body = (
      <form
        onSubmit={(event) => {
          event.preventDefault();
          setParams({ code: normalize(typed) });
        }}
      >
        <p>Enter the code your terminal shows after <code>sema-app auth login</code>.</p>
        <input aria-label="Sign-in code" className="input code-input" value={typed} onChange={(e) => setTyped(e.target.value)} placeholder="XXXX-XXXX" autoFocus />
        <button className="btn btn-primary" type="submit">
          Continue
        </button>
      </form>
    );
  } else if (decide.isSuccess) {
    body = decide.data.approved ? (
      <p>
        <strong>Approved.</strong> Return to your terminal: the CLI is signed in as you. You can close this page.
      </p>
    ) : (
      <p>
        <strong>Denied.</strong> The CLI that asked was not signed in.
      </p>
    );
  } else if (pending.isPending) {
    body = <p aria-busy="true">Looking up the code…</p>;
  } else if (pending.error instanceof ApiError && pending.error.kind === "not_found") {
    body = <p>This code is not valid, has expired, or was already used. Run <code>sema-app auth login</code> again.</p>;
  } else if (pending.isError) {
    body = <LoadError error={pending.error} retry={() => void pending.refetch()} />;
  } else {
    const login = pending.data;
    body = (
      <>
        <p className="device-code">{login.user_code}</p>
        <dl className="device-facts">
          <dt>Device</dt>
          <dd>{login.label ?? "not named"}</dd>
          <dt>Requested</dt>
          <dd>{relativeTime(login.requested_at)}</dd>
        </dl>
        <p className="notice" data-tone="warn">
          Approve only if you just ran <code>sema-app auth login</code> and your own terminal shows this code. Anyone who sent you this link
          would otherwise be signed in as you.
        </p>
        {decide.isError && <LoadError error={decide.error} />}
        <div className="row">
          <button className="btn btn-primary" disabled={decide.isPending} onClick={() => decide.mutate(true)}>
            Approve
          </button>
          <button className="btn" disabled={decide.isPending} onClick={() => decide.mutate(false)}>
            Deny
          </button>
        </div>
      </>
    );
  }

  return (
    <AuthLayout>
      <div className="au-view au-cli">
        <AuthHead eyebrow="Authorize the CLI" title="Sign in the Semafore CLI" />
        {body}
      </div>
    </AuthLayout>
  );
}
