import { useState } from "react";
import { useCancelInvite, useIdentity, useInvitations, useInvite, useMembers, useRemoveMember, useResendInvite, useSetRole } from "../api/hooks";
import type { Member } from "../api/schemas";
import { Icon } from "../components/Icon";
import { OneTimeSecret } from "../components/OneTimeSecret";
import { useOrg } from "../components/Shell";
import { useToast } from "../components/toast";
import { AdminsOnly, Badge, Card, Confirm, Empty, errorText, LoadError, Modal, PageHead, SkeletonRows } from "../components/ui";
import { formatUtc, relativeTime } from "../lib/format";
import { ASSIGNABLE_ROLES, can } from "../lib/permissions";

const ROLE_HELP: Readonly<Record<string, string>> = {
  viewer: "Reads apps, logs and usage.",
  developer: "Also deploys and controls traffic.",
  admin: "Also manages the team and API keys.",
};

export function Team() {
  const { org } = useOrg();
  const manage = can(org.role, "manage_team");
  const members = useMembers(org.id, manage);
  const invitations = useInvitations(org.id, manage);
  const identity = useIdentity();
  const setRole = useSetRole(org.id);
  const remove = useRemoveMember(org.id);
  const invite = useInvite(org.id);
  const resend = useResendInvite(org.id);
  const cancel = useCancelInvite(org.id);
  const toast = useToast();
  const [inviting, setInviting] = useState(false);
  const [email, setEmail] = useState("");
  const [role, setRoleChoice] = useState<string>("developer");
  const [removing, setRemoving] = useState<Member | null>(null);
  const [token, setToken] = useState<string | null>(null);
  const roles = ASSIGNABLE_ROLES.filter((r) => r !== "admin" || can(org.role, "invite_admin"));
  const emailOk = /^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(email.trim());
  const pendingInvites = (invitations.data ?? []).filter((i) => i.state === "pending");

  return (
    <>
      <PageHead
        eyebrow={org.name}
        title="Team"
        sub="Who can see and change this organization. Roles apply to every app in it."
        actions={
          manage && (
            <button className="btn btn-primary" type="button" onClick={() => { invite.reset(); setEmail(""); setInviting(true); }}>
              <Icon name="plus" />
              Invite member
            </button>
          )
        }
      />
      {!manage && <AdminsOnly what="Members and invitations" role={org.role} />}
      <div className="stack" hidden={!manage}>
        <Card title="Members" note={members.data ? (members.data.length >= 100 ? "First 100 people" : `${members.data.length} people`) : undefined} flush>
          {members.isPending ? (
            <SkeletonRows />
          ) : members.isError ? (
            <div className="card-body">
              <LoadError error={members.error} retry={() => void members.refetch()} />
            </div>
          ) : (
            <div className="table-wrap">
              <table className="data">
                <thead>
                  <tr>
                    <th>Member</th>
                    <th>Role</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {members.data.map((m) => {
                    const self = identity.data?.subject === m.subject;
                    const editable = manage && m.role !== "owner" && !self && (m.role !== "admin" || can(org.role, "invite_admin"));
                    return (
                      <tr key={m.subject}>
                        <td>
                          <span className="row-link">{m.email}</span>
                          {self && <span className="cell-sub">You</span>}
                        </td>
                        <td>
                          {editable ? (
                            <select
                              className="select"
                              aria-label={`Role for ${m.email}`}
                              value={m.role}
                              disabled={setRole.isPending}
                              onChange={(e) => setRole.mutate({ subject: m.subject, role: e.target.value }, { onSuccess: () => toast.ok(`${m.email} is now ${e.target.value}.`), onError: toast.fail })}
                              style={{ height: 30 }}
                            >
                              {roles.map((r) => (
                                <option key={r} value={r}>
                                  {r}
                                </option>
                              ))}
                            </select>
                          ) : (
                            <Badge state={m.role} tone={m.role === "owner" ? "info" : "neutral"} />
                          )}
                        </td>
                        <td className="actions">
                          {editable && (
                            <button className="btn btn-sm btn-ghost" type="button" onClick={() => { remove.reset(); setRemoving(m); }}>
                              Remove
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
        </Card>

        {manage && (
          <Card title="Invitations" note={`${pendingInvites.length} pending`} flush>
            {invitations.isPending ? (
              <SkeletonRows rows={2} />
            ) : invitations.isError ? (
              <div className="card-body">
                <LoadError error={invitations.error} />
              </div>
            ) : invitations.data.length === 0 ? (
              <Empty title="No invitations">Invite a teammate by email. They join after they sign in and accept.</Empty>
            ) : (
              <div className="table-wrap">
                <table className="data">
                  <thead>
                    <tr>
                      <th>Email</th>
                      <th>Role</th>
                      <th>Status</th>
                      <th>Invited by</th>
                      <th />
                    </tr>
                  </thead>
                  <tbody>
                    {invitations.data.map((i) => (
                      <tr key={i.id}>
                        <td>{i.email}</td>
                        <td className="muted">{i.role}</td>
                        <td>
                          <Badge state={i.state} />
                          {i.state === "pending" && (
                            <span className="cell-sub" title={formatUtc(i.expires_at)}>
                              Expires {relativeTime(i.expires_at)}
                            </span>
                          )}
                        </td>
                        <td className="muted">{i.invited_by}</td>
                        <td className="actions">
                          {i.state === "pending" && (
                            <>
                              <button className="btn btn-sm" type="button" disabled={resend.isPending} onClick={() => resend.mutate(i.id, { onSuccess: (issued) => setToken(issued.token), onError: toast.fail })}>
                                New link
                              </button>
                              <button className="btn btn-sm btn-ghost" type="button" disabled={cancel.isPending} onClick={() => cancel.mutate(i.id, { onSuccess: () => toast.ok("Invitation cancelled."), onError: toast.fail })}>
                                Cancel
                              </button>
                            </>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Card>
        )}
      </div>

      <Modal
        open={inviting}
        onClose={() => setInviting(false)}
        title="Invite a member"
        description="They get access after they sign in with this email address and accept."
        footer={
          <>
            <button className="btn btn-ghost" type="button" onClick={() => setInviting(false)}>
              Cancel
            </button>
            <button
              className="btn btn-primary"
              type="button"
              disabled={!emailOk || invite.isPending}
              onClick={() => invite.mutate({ email: email.trim(), role }, { onSuccess: (issued) => { setInviting(false); setToken(issued.token); } })}
            >
              {invite.isPending ? "Creating…" : "Create invitation"}
            </button>
          </>
        }
      >
        <label className="field">
          <span>Email</span>
          <input className="input" type="email" autoComplete="off" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="name@company.com" />
        </label>
        <div className="checks" role="radiogroup" aria-label="Role">
          {roles.map((r) => (
            <label className="check" key={r}>
              <input type="radio" name="role" checked={role === r} onChange={() => setRoleChoice(r)} />
              <span style={{ color: "inherit", fontSize: "inherit" }}>
                <b>{r}</b>
                <span>{ROLE_HELP[r]}</span>
              </span>
            </label>
          ))}
        </div>
        {invite.isError && <div className="form-error">{errorText(invite.error)}</div>}
      </Modal>

      <OneTimeSecret title="Invitation created" value={token} hint="Send this invitation code to your teammate over a channel you trust." onClose={() => { setToken(null); invite.reset(); resend.reset(); }} />

      {removing && (
        <Confirm
          open
          onClose={() => setRemoving(null)}
          onConfirm={() => remove.mutate(removing.subject, { onSuccess: () => { toast.ok(`${removing.email} was removed.`); setRemoving(null); } })}
          title="Remove this member?"
          description={`${removing.email} loses access to ${org.name} straight away. Keys they created keep working until revoked.`}
          confirmLabel="Remove member"
          danger
          pending={remove.isPending}
          error={remove.error ?? undefined}
        />
      )}
    </>
  );
}
