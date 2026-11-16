import { useEffect, useState } from "react";
import { useArchive, useArchiveOrg, useRenameOrg } from "../api/hooks";
import { useOrg } from "../components/Shell";
import { useToast } from "../components/toast";
import { Badge, Card, Confirm, Copy, errorText, PageHead } from "../components/ui";
import { shortId } from "../lib/format";
import { can } from "../lib/permissions";

export function Settings() {
  const { org } = useOrg();
  const rename = useRenameOrg(org.id);
  const archive = useArchiveOrg(org.id);
  const mayArchive = can(org.role, "archive");
  const status = useArchive(org.id, mayArchive);
  const toast = useToast();
  const [name, setName] = useState(org.name);
  const [confirming, setConfirming] = useState(false);
  useEffect(() => setName(org.name), [org.name]);
  const mayRename = can(org.role, "rename");
  const trimmed = name.trim();
  const nameOk = trimmed.length > 0 && trimmed.length <= 80;
  const winding = status.data && status.data.phase !== "active" && status.data.phase !== "archived";

  return (
    <>
      <PageHead eyebrow={org.name} title="Settings" sub="Details and lifecycle of this organization." />
      <div className="stack" style={{ maxWidth: 720 }}>
        <Card title="Organization">
          <form
            className="stack"
            onSubmit={(e) => {
              e.preventDefault();
              if (nameOk) rename.mutate(trimmed, { onSuccess: () => toast.ok("Organization renamed.") });
            }}
          >
            <dl className="facts">
              <dt>ID</dt>
              <dd>
                <Copy value={org.id} display={shortId(org.id)} />
              </dd>
              <dt>Your role</dt>
              <dd>
                <Badge state={org.role} tone="info" />
              </dd>
              <dt>State</dt>
              <dd>
                <Badge state={org.state} />
              </dd>
            </dl>
            <label className="field" style={{ maxWidth: 380 }}>
              <span>Name</span>
              <input className="input" value={name} disabled={!mayRename} maxLength={80} onChange={(e) => setName(e.target.value)} aria-invalid={!nameOk} />
            </label>
            {rename.isError && <div className="form-error">{errorText(rename.error)}</div>}
            {mayRename ? (
              <div>
                <button className="btn btn-primary" type="submit" disabled={!nameOk || trimmed === org.name || rename.isPending}>
                  {rename.isPending ? "Saving…" : "Save name"}
                </button>
              </div>
            ) : (
              <p className="faint">Only an owner can rename the organization.</p>
            )}
          </form>
        </Card>

        <Card title="Limits">
          <p className="muted">Session and fleet limits are set by Semaphore operators and are not readable through the organization API yet. Ask your Semaphore contact for your current limits.</p>
        </Card>

        {mayArchive && (
          <Card title="Archive organization">
            <div className="stack">
              <p className="muted">
                Archiving stops new sessions, drains open ones, stops every replica and releases its workers. Usage history is kept. It cannot be reversed from the console.
              </p>
              {winding && status.data && (
                <dl className="facts">
                  <dt>Phase</dt>
                  <dd>
                    <Badge state={status.data.phase} />
                  </dd>
                  <dt>Open sessions</dt>
                  <dd className="num">{status.data.open_sessions}</dd>
                  <dt>Replicas not released</dt>
                  <dd className="num">{status.data.unreleased_replicas}</dd>
                  <dt>Open allocations</dt>
                  <dd className="num">{status.data.open_allocations}</dd>
                </dl>
              )}
              <div>
                <button className="btn btn-danger" type="button" disabled={org.state !== "active"} onClick={() => { archive.reset(); setConfirming(true); }}>
                  Archive organization
                </button>
              </div>
            </div>
          </Card>
        )}
      </div>
      <Confirm
        open={confirming}
        onClose={() => setConfirming(false)}
        onConfirm={() => archive.mutate(undefined, { onSuccess: () => { toast.ok("Archiving has started."); setConfirming(false); } })}
        title={`Archive ${org.name}?`}
        description="Every app in this organization stops serving. Open sessions are drained first."
        confirmLabel="Archive organization"
        danger
        typed={org.name}
        pending={archive.isPending}
        error={archive.error ?? undefined}
      />
    </>
  );
}
