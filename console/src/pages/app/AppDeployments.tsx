import { useState } from "react";
import { useDeploymentAction, useDeployments, useRollback, useStartupLog } from "../../api/hooks";
import type { Deployment } from "../../api/schemas";
import { Pager, usePaged } from "../../components/pager";
import { useToast } from "../../components/toast";
import { Badge, Card, Confirm, Copy, Empty, LoadError, Modal, Notice, SkeletonRows } from "../../components/ui";
import { formatUtc, relativeTime, shortId, titleCase } from "../../lib/format";
import { can } from "../../lib/permissions";
import { useAppContext } from "./AppLayout";

type Pending = { kind: "promote" | "cancel" | "rollback"; op: Deployment };

function StartupLog({ org, app, revision, onClose }: { org: string; app: string; revision: string | null; onClose: () => void }) {
  const log = useStartupLog(org, app, revision);
  return (
    <Modal
      open={revision !== null}
      onClose={onClose}
      title="Startup failure"
      description={log.data ? `Failed in the ${titleCase(log.data.phase).toLowerCase()} phase: ${titleCase(log.data.reason).toLowerCase()}.` : undefined}
      footer={
        <button className="btn" type="button" onClick={onClose}>
          Close
        </button>
      }
    >
      {log.isPending ? (
        <SkeletonRows rows={3} />
      ) : log.isError ? (
        <LoadError error={log.error} />
      ) : (
        <>
          <dl className="facts">
            <dt>Replica</dt>
            <dd className="mono">{log.data.replica_id}</dd>
            <dt>Failed at</dt>
            <dd>{formatUtc(log.data.failed_at)}</dd>
          </dl>
          {log.data.tail === "" ? (
            <p className="muted">No output was captured. Turn on app output in this app's settings to keep it for the next failure.</p>
          ) : (
            <>
              <span className="faint" style={{ fontSize: 12 }}>
                Output from your app, shown as plain text
              </span>
              <pre className="log inset">{log.data.tail}</pre>
            </>
          )}
        </>
      )}
    </Modal>
  );
}

export function AppDeployments() {
  const { org, app } = useAppContext();
  const deployments = useDeployments(org.id, app.app);
  const paged = usePaged(deployments.data ?? [], null, 15);
  const act = useDeploymentAction(org.id, app.app);
  const rollback = useRollback(org.id, app.app);
  const toast = useToast();
  const [pending, setPending] = useState<Pending | null>(null);
  const [logFor, setLogFor] = useState<string | null>(null);
  const mayDeploy = can(org.role, "deploy");
  const open = (p: Pending) => {
    act.reset();
    rollback.reset();
    setPending(p);
  };
  const confirm = () => {
    if (!pending) return;
    const done = { onSuccess: () => { toast.ok(pending.kind === "promote" ? "Revision promoted." : pending.kind === "cancel" ? "Deployment cancelled." : "Rollback staged."); setPending(null); } };
    if (pending.kind === "rollback") rollback.mutate(pending.op.revision_id, done);
    else act.mutate({ id: pending.op.id, action: pending.kind }, done);
  };
  const text = pending && {
    promote: { title: "Promote this revision?", body: `New sessions go to ${shortId(pending.op.revision_id)}. Sessions open on the current revision finish there, then its replicas are recycled.`, label: "Promote" },
    cancel: { title: "Cancel this deployment?", body: "The staged revision's replicas are stopped. The active revision is not affected.", label: "Cancel deployment" },
    rollback: { title: "Roll back to this revision?", body: `A new deployment is staged from ${shortId(pending.op.revision_id)}. It warms next to the active revision and still needs to be promoted.`, label: "Stage rollback" },
  }[pending.kind];

  return (
    <div className="stack">
      <Notice>
        New revisions are staged from the CLI with <span className="mono">sema-app deploy</span>, which resolves the image digest. Promote, cancel and roll back here.
      </Notice>
      <Card title="Deployment history" note="Newest first" flush>
        {deployments.isPending ? (
          <SkeletonRows />
        ) : deployments.isError ? (
          <div className="card-body">
            <LoadError error={deployments.error} retry={() => void deployments.refetch()} />
          </div>
        ) : deployments.data.length === 0 ? (
          <Empty title="No deployments recorded">This app has not had a staged deployment yet.</Empty>
        ) : (
          <div className="table-wrap">
            <table className="data">
              <thead>
                <tr>
                  <th>State</th>
                  <th>Revision</th>
                  <th>Staged</th>
                  <th>Last change</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {paged.rows.map((op) => {
                  const active = op.revision_id === app.active_revision_id;
                  const openOp = op.state === "staged" || op.state === "ready";
                  return (
                    <tr key={op.id}>
                      <td>
                        {op.start_failed ? (
                          <span title={op.start_failed.message}>
                            <Badge state="failed" label="Start-up failed" />
                            <span className="cell-sub">{op.start_failed.message}</span>
                          </span>
                        ) : op.startup_failure ? (
                          <Badge state="failed" label="Failed to start" />
                        ) : openOp ? (
                          <Badge state={op.candidate_ready ? "ready" : "staged"} label={op.candidate_ready ? "Ready to promote" : "Warming"} />
                        ) : (
                          <Badge state={op.state} tone={op.state === "promoted" && !active ? "neutral" : undefined} label={op.state === "promoted" && !active ? "Previously served" : undefined} />
                        )}
                        {active && <span className="cell-sub">Serving now</span>}
                      </td>
                      <td>
                        <Copy value={op.revision_id} display={shortId(op.revision_id)} />
                        {op.rollback_source_revision_id && (
                          <span className="cell-sub">
                            Rollback of <span className="mono">{shortId(op.rollback_source_revision_id)}</span>
                          </span>
                        )}
                      </td>
                      <td title={formatUtc(op.created_at)}>{relativeTime(op.created_at)}</td>
                      <td title={formatUtc(op.updated_at)}>{relativeTime(op.updated_at)}</td>
                      <td className="actions">
                        {(op.startup_failure || op.start_failed) && (
                          <button className="btn btn-sm" type="button" onClick={() => setLogFor(op.revision_id)}>
                            View failure
                          </button>
                        )}
                        {mayDeploy && openOp && (
                          <>
                            <button className="btn btn-sm" type="button" onClick={() => open({ kind: "cancel", op })}>
                              Cancel
                            </button>
                            <button className="btn btn-sm btn-primary" type="button" disabled={!op.candidate_ready} title={op.candidate_ready ? undefined : "Waiting for a ready replica"} onClick={() => open({ kind: "promote", op })}>
                              Promote
                            </button>
                          </>
                        )}
                        {/* Only a revision that served before can be a rollback source (the API refuses others). */}
                        {mayDeploy && op.state === "promoted" && !active && (
                          <button className="btn btn-sm" type="button" onClick={() => open({ kind: "rollback", op })}>
                            Roll back
                          </button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
        {deployments.data && deployments.data.length > 0 && <Pager paged={paged} noun="deployments" />}
      </Card>
      {pending && text && (
        <Confirm open onClose={() => setPending(null)} onConfirm={confirm} title={text.title} description={text.body} confirmLabel={text.label} danger={pending.kind === "cancel"} pending={act.isPending || rollback.isPending} error={act.error ?? rollback.error ?? undefined} />
      )}
      <StartupLog org={org.id} app={app.app} revision={logFor} onClose={() => setLogFor(null)} />
    </div>
  );
}
