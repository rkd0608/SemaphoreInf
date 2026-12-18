import { useState } from "react";
import { useApps, useIssueKey, useKeys, useRevokeKey, useRotateKey } from "../api/hooks";
import type { ServiceKey } from "../api/schemas";
import { Icon } from "../components/Icon";
import { OneTimeSecret } from "../components/OneTimeSecret";
import { Pager, usePaged } from "../components/pager";
import { useOrg } from "../components/Shell";
import { useToast } from "../components/toast";
import { AdminsOnly, Badge, Card, Confirm, Empty, errorText, LoadError, Modal, PageHead, SkeletonRows } from "../components/ui";
import { formatUtc, relativeTime, shortId } from "../lib/format";
import { can } from "../lib/permissions";

const DAY_S = 86_400;
const SCOPES = [
  { id: "apps:read", help: "Read app status and revisions." },
  { id: "deploy:write", help: "Stage, promote and control traffic." },
  { id: "secrets:bind", help: "Bind secret versions to a revision." },
  { id: "logs:read", help: "Read logs and diagnostics." },
  { id: "usage:read", help: "Read usage and export reports." },
  { id: "models:invoke", help: "Call Model APIs, charged to your credit." },
] as const;
// A key limited to one app may only read that app's logs and usage (the API refuses other scopes).
const APP_KEY_SCOPES: readonly string[] = ["logs:read", "usage:read"];
const LIFETIMES = [
  { days: 1, label: "1 day" },
  { days: 7, label: "7 days" },
  { days: 30, label: "30 days (longest)" },
] as const;
type Kind = "service" | "sessions";

function keyState(key: ServiceKey, now: number): { state: string; label?: string } {
  if (key.revoked_at) return { state: "revoked" };
  const left = Date.parse(key.expires_at) - now;
  if (left <= 0) return { state: "expired" };
  if (key.rotated_to) return { state: "paused", label: "Rotating out" };
  if (left < 3 * DAY_S * 1000) return { state: "paused", label: "Expires soon" };
  return { state: "active" };
}

export function Keys() {
  const { org } = useOrg();
  const manage = can(org.role, "manage_keys");
  const keys = useKeys(org.id, manage);
  const paged = usePaged(keys.data ?? []);
  const apps = useApps(org.id);
  const issue = useIssueKey(org.id);
  const rotate = useRotateKey(org.id);
  const revoke = useRevokeKey(org.id);
  const toast = useToast();
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState("");
  const [kind, setKind] = useState<Kind>("service");
  const [scopes, setScopes] = useState<readonly string[]>(["apps:read"]);
  const [app, setApp] = useState("");
  const [days, setDays] = useState(7);
  const [token, setToken] = useState<string | null>(null);
  const [revoking, setRevoking] = useState<ServiceKey | null>(null);
  const [rotating, setRotating] = useState<ServiceKey | null>(null);
  const now = Date.now();
  const nameOk = /^[A-Za-z0-9][A-Za-z0-9 ._-]{0,79}$/.test(name.trim());
  const offered = kind === "service" && app !== "" ? SCOPES.filter((sc) => APP_KEY_SCOPES.includes(sc.id)) : SCOPES;
  const chosen = scopes.filter((id) => offered.some((sc) => sc.id === id));
  const valid = nameOk && (kind === "sessions" ? app !== "" : chosen.length > 0);

  const openCreate = () => {
    issue.reset();
    setName("");
    setKind("service");
    setScopes(["apps:read"]);
    setApp("");
    setDays(7);
    setCreating(true);
  };
  const submit = () =>
    issue.mutate(
      kind === "sessions" ? { name: name.trim(), scopes: ["sessions:mint"], app, ttl_seconds: days * DAY_S } : { name: name.trim(), scopes: [...chosen].sort(), ttl_seconds: days * DAY_S, ...(app ? { app } : {}) },
      { onSuccess: (key) => { setCreating(false); setToken(key.token ?? null); } },
    );

  return (
    <>
      <PageHead
        eyebrow={org.name}
        title="API keys"
        sub="Keys let your CI and services call Semafore. Each key has a fixed set of scopes and always expires."
        actions={
          manage && (
            <button className="btn btn-primary" type="button" onClick={openCreate}>
              <Icon name="plus" />
              Create key
            </button>
          )
        }
      />
      {!manage ? (
        <AdminsOnly what="API keys" role={org.role} />
      ) : (
      <Card flush>
        {keys.isPending ? (
          <SkeletonRows />
        ) : keys.isError ? (
          <div className="card-body">
            <LoadError error={keys.error} retry={() => void keys.refetch()} />
          </div>
        ) : keys.data.length === 0 ? (
          <Empty title="No API keys" action={manage ? <button className="btn btn-primary" type="button" onClick={openCreate}>Create key</button> : undefined}>
            Create a key for your CI to deploy, or for a backend to mint session grants.
          </Empty>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Scopes</th>
                  <th>Status</th>
                  <th>Last used</th>
                  <th>Expires</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {paged.rows.map((key) => {
                  const status = keyState(key, now);
                  const usable = status.state !== "revoked" && status.state !== "expired";
                  return (
                    <tr key={key.id} style={usable ? undefined : { opacity: 0.6 }}>
                      <td>
                        <span className="row-link">{key.name}</span>
                        <span className="cell-sub mono">
                          <span title={key.id}>{shortId(key.id)}</span>
                          {key.app && ` · ${key.app}`}
                        </span>
                      </td>
                      <td>
                        <span style={{ display: "inline-flex", gap: 5, flexWrap: "wrap" }}>
                          {key.scopes.map((sc) => (
                            <span className="chip" key={sc}>
                              {sc}
                            </span>
                          ))}
                        </span>
                      </td>
                      <td>
                        <Badge state={status.state} label={status.label} />
                      </td>
                      <td className="muted" title={formatUtc(key.last_used_at)}>
                        {key.last_used_at ? relativeTime(key.last_used_at) : "Never"}
                      </td>
                      <td className="muted" title={formatUtc(key.expires_at)}>
                        {relativeTime(key.expires_at)}
                      </td>
                      <td className="actions">
                        {manage && usable && (
                          <>
                            {!key.rotated_to && (
                              <button className="btn btn-sm" type="button" onClick={() => { rotate.reset(); setRotating(key); }}>
                                Rotate
                              </button>
                            )}
                            <button className="btn btn-sm btn-ghost" type="button" onClick={() => { revoke.reset(); setRevoking(key); }}>
                              Revoke
                            </button>
                          </>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
        {keys.data && keys.data.length > 0 && <Pager paged={paged} noun="keys" />}
      </Card>
      )}

      <Modal
        open={creating}
        onClose={() => setCreating(false)}
        title="Create an API key"
        footer={
          <>
            <button className="btn btn-ghost" type="button" onClick={() => setCreating(false)}>
              Cancel
            </button>
            <button className="btn btn-primary" type="button" disabled={!valid || issue.isPending} onClick={submit}>
              {issue.isPending ? "Creating…" : "Create key"}
            </button>
          </>
        }
      >
        <label className="field">
          <span>Name</span>
          <input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder="ci-deploy" autoComplete="off" aria-invalid={name !== "" && !nameOk} />
        </label>
        <div className="field">
          <span>Used for</span>
          <div className="segmented" role="group" aria-label="Key type" style={{ alignSelf: "flex-start" }}>
            <button type="button" aria-pressed={kind === "service"} onClick={() => setKind("service")}>
              Automation
            </button>
            <button type="button" aria-pressed={kind === "sessions"} onClick={() => setKind("sessions")}>
              Minting sessions
            </button>
          </div>
        </div>
        {kind === "service" ? (
          <div className="checks">
            {offered.map((sc) => (
              <label className="check" key={sc.id}>
                <input type="checkbox" checked={chosen.includes(sc.id)} onChange={(e) => setScopes((prev) => (e.target.checked ? [...prev, sc.id] : prev.filter((x) => x !== sc.id)))} />
                <span style={{ color: "inherit", fontSize: "inherit" }}>
                  <b>{sc.id}</b>
                  <span>{sc.help}</span>
                </span>
              </label>
            ))}
          </div>
        ) : (
          <p className="muted">A session key can only mint session grants for one app. Your backend uses it to let an end user open a session.</p>
        )}
        <label className="field">
          <span>{kind === "sessions" ? "App" : "Limit to one app (optional)"}</span>
          <select className="select" value={app} onChange={(e) => setApp(e.target.value)}>
            <option value="">{kind === "sessions" ? "Choose an app" : "All apps"}</option>
            {(apps.data ?? []).map((a) => (
              <option key={a.app} value={a.app}>
                {a.app}
              </option>
            ))}
          </select>
          {kind === "service" && app !== "" && <small>A key limited to one app can only read that app's logs and usage.</small>}
        </label>
        <label className="field">
          <span>Expires after</span>
          <select className="select" value={days} onChange={(e) => setDays(Number(e.target.value))}>
            {LIFETIMES.map((l) => (
              <option key={l.days} value={l.days}>
                {l.label}
              </option>
            ))}
          </select>
        </label>
        {issue.isError && <div className="form-error">{errorText(issue.error)}</div>}
      </Modal>

      <OneTimeSecret title="Key created" value={token} hint="Copy this key into your secret manager now." onClose={() => { setToken(null); issue.reset(); rotate.reset(); }} />

      {rotating && (
        <Confirm
          open
          onClose={() => setRotating(null)}
          onConfirm={() => rotate.mutate({ id: rotating.id, ttl_seconds: 7 * DAY_S, overlap_seconds: DAY_S }, { onSuccess: (key) => { setRotating(null); setToken(key.token ?? null); } })}
          title={`Rotate ${rotating.name}?`}
          description="A new key with the same scopes is created and lasts 7 days. The current key keeps working for 24 more hours so you can switch over without downtime."
          confirmLabel="Rotate key"
          pending={rotate.isPending}
          error={rotate.error ?? undefined}
        />
      )}
      {revoking && (
        <Confirm
          open
          onClose={() => setRevoking(null)}
          onConfirm={() => revoke.mutate(revoking.id, { onSuccess: () => { toast.ok(`${revoking.name} was revoked.`); setRevoking(null); } })}
          title={`Revoke ${revoking.name}?`}
          description="Requests using this key are refused straight away. This cannot be undone."
          confirmLabel="Revoke key"
          danger
          pending={revoke.isPending}
          error={revoke.error ?? undefined}
        />
      )}
    </>
  );
}
