// Get code (mockup 07c) and Create API key (07d). The drawer shows code pinned to the dated
// revision with the settings just used; copying it is a funnel event. The key modal creates a
// live models:invoke key, or a realtime:test key in test mode, and shows it once.
import { useEffect, useState, type ReactNode } from "react";
import { useIssueKey } from "../../api/hooks";
import { funnel } from "../../lib/realtime/funnel";
import { CODE_LANGUAGES, realtimeSnippet, type CodeInput, type CodeLanguage } from "../../lib/realtime/snippets";
import { Icon } from "../Icon";
import { OneTimeSecret } from "../OneTimeSecret";
import { errorText, Modal, Notice, Segmented } from "../ui";

export function GetCodeDrawer({ open, onClose, input, org, footer }: { open: boolean; onClose: () => void; input: CodeInput; org: string | null; footer?: ReactNode }) {
  const [language, setLanguage] = useState<CodeLanguage>("server");
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!open) return;
    const close = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    document.addEventListener("keydown", close);
    return () => document.removeEventListener("keydown", close);
  }, [open, onClose]);
  if (!open) return null;
  const code = realtimeSnippet(language, input);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(code);
      setCopied(true);
      setTimeout(() => setCopied(false), 1_500);
    } catch {
      setCopied(false);
    }
    funnel("get_code_copy", org, input.model);
  };
  return (
    <>
      <div className="pg-scrim" onClick={onClose} aria-hidden="true" />
      <aside className="pg-drawer" role="dialog" aria-modal="true" aria-label="Get code">
        <header className="pg-drawer-head">
          <h2>Get code</h2>
          <button className="btn btn-ghost btn-icon" type="button" aria-label="Close" onClick={onClose}>
            <Icon name="x" />
          </button>
        </header>
        <div className="pg-drawer-body">
          <p className="pg-mini">
            The settings you used, pinned to <span className="mono">{input.model}</span>. Keys come from the environment; nothing secret is in this code.
          </p>
          <Segmented value={language} options={CODE_LANGUAGES} onChange={setLanguage} label="Language" />
          <pre className="pg-code" data-testid="code">
            {code}
          </pre>
          <button className="btn" type="button" onClick={() => void copy()} data-testid="copy-code">
            <Icon name={copied ? "check" : "copy"} size={14} />
            {copied ? "Copied" : "Copy code"}
          </button>
        </div>
        {footer && <div className="pg-drawer-foot">{footer}</div>}
      </aside>
    </>
  );
}

const DAY_S = 86_400;

/** Creates a key for the realtime API and shows it once (07d, 06a). */
export function CreateKeyModal({ open, onClose, org, test, onCreated }: { open: boolean; onClose: () => void; org: string; test: boolean; onCreated?: (token: string) => void }) {
  const issue = useIssueKey(org);
  const [name, setName] = useState(test ? "test-mode" : "realtime");
  const [token, setToken] = useState<string | null>(null);
  const close = () => {
    setToken(null);
    issue.reset();
    onClose();
  };
  const submit = () =>
    issue.mutate(
      { name: name.trim(), scopes: [test ? "realtime:test" : "models:invoke"], ttl_seconds: (test ? 30 : 90) * DAY_S },
      {
        onSuccess: (key) => {
          const value = "token" in key && typeof key.token === "string" ? key.token : null;
          setToken(value);
          funnel("key_created", org);
          if (value) onCreated?.(value);
        },
      },
    );
  if (token !== null) {
    return (
      <OneTimeSecret
        title={test ? "Your test key" : "Your API key"}
        value={token}
        hint={test ? "Starts with svc_test_. It opens only the semafore/* test models, is free, and is never billed. Set it as SEMAFORE_TEST_KEY." : "Set it as SEMAFORE_API_KEY on your server. Your Get code snippet already reads it."}
        onClose={close}
      />
    );
  }
  return (
    <Modal
      open={open}
      onClose={close}
      title={test ? "Create a test key" : "Create an API key"}
      description={test ? "Test keys open the CPU fakes only, with forced outcomes for your error handling. Free, rate-limited, never a GPU." : "A live key with the models:invoke scope, for your server. Sessions are billed per second from your credit."}
      footer={
        <>
          <button className="btn" type="button" onClick={close}>
            Cancel
          </button>
          <button className="btn btn-primary" type="button" disabled={name.trim() === "" || issue.isPending} onClick={submit} data-testid="create-key-submit">
            {issue.isPending ? "Creating…" : "Create key"}
          </button>
        </>
      }
    >
      <label className="field">
        <span>Name</span>
        <input className="input" value={name} maxLength={64} onChange={(e) => setName(e.target.value)} />
      </label>
      <p className="pg-mini">
        Scope <span className="mono">{test ? "realtime:test" : "models:invoke"}</span> · expires in {test ? 30 : 90} days
      </p>
      {issue.isError && <Notice tone="bad">{errorText(issue.error)}</Notice>}
    </Modal>
  );
}
