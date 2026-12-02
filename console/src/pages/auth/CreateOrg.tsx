import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router";
import { client } from "../../api/runtime";
import * as s from "../../api/schemas";
import { LoadError } from "../../components/ui";
import { BRAND, MAX_ORG_NAME, orgNameProblem } from "../../lib/marketing";
import { STARTERS, firstRunSteps, rememberStarter, starterById, type StarterId } from "../../lib/onboarding";
import { AuthHead, AuthLayout } from "./AuthLayout";

/** Shown after first sign-in, when the account belongs to no organization yet. */
export function CreateOrg({ email }: { email?: string }) {
  const [name, setName] = useState("");
  const [touched, setTouched] = useState(false);
  const [starter, setStarter] = useState<StarterId>("voice");
  const [created, setCreated] = useState<s.Organization | null>(null);
  const create = useMutation({
    mutationFn: (orgName: string) => client.send("POST", "/v1/orgs", s.organization, { body: { name: orgName } }),
    onSuccess: (org) => {
      rememberStarter(org.id, starter);
      setCreated(org);
    },
  });
  if (created !== null) return <Welcome org={created} starter={starter} email={email} />;
  const problem = orgNameProblem(name);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    setTouched(true);
    if (problem === null) create.mutate(name.trim());
  };
  return (
    <AuthLayout topLink={email}>
      <div className="au-view">
        <AuthHead
          eyebrow="Step 2 of 2 · Organization"
          title="Name your organization"
          sub={`Apps, keys, usage and billing belong to an organization in ${BRAND}. You can invite your team once it exists.`}
        />
        <form className="au-form" onSubmit={submit} noValidate>
          <div className="au-field">
            <label htmlFor="org-name">Organization name</label>
            <input
              id="org-name"
              className="input"
              value={name}
              maxLength={MAX_ORG_NAME + 20}
              autoComplete="organization"
              placeholder="Northwind Voice"
              autoFocus
              aria-invalid={touched && problem !== null}
              aria-describedby="org-name-hint"
              onChange={(e) => setName(e.target.value)}
            />
            <p id="org-name-hint" className={touched && problem ? "form-error" : "au-hint"}>
              {touched && problem ? problem : "Usually your company or team name. You can rename it later in Settings."}
            </p>
          </div>
          <fieldset className="au-field au-fieldset">
            <legend>What are you serving first?</legend>
            <div className="au-choices">
              {STARTERS.map((choice) => (
                <button
                  key={choice.id}
                  type="button"
                  className="au-choice"
                  aria-pressed={starter === choice.id}
                  onClick={() => setStarter(choice.id)}
                >
                  <strong>{choice.title}</strong>
                  <span>{choice.detail}</span>
                </button>
              ))}
            </div>
            <p className="au-hint">Only picks a starter template. Every app runs the same way.</p>
          </fieldset>
          {create.isError && <LoadError error={create.error} />}
          <button className="btn btn-primary" type="submit" disabled={create.isPending}>
            {create.isPending ? "Creating…" : "Create organization"} <span className="mk-arrow">→</span>
          </button>
        </form>
        <p className="au-hint">
          Prefer the terminal? <code>sema-app org create --name NAME</code> does the same.
        </p>
      </div>
    </AuthLayout>
  );
}

/** "Opening your console": the organization exists; here is the first run, then the dashboard. */
function Welcome({ org, starter, email }: { org: s.Organization; starter: StarterId; email?: string }) {
  const queries = useQueryClient();
  const navigate = useNavigate();
  const [opening, setOpening] = useState(false);
  const commands = firstRunSteps(starterById(starter)).flatMap((step) => (step.command ? [step.command] : []));
  const open = async () => {
    setOpening(true);
    await queries.invalidateQueries({ queryKey: ["orgs"] });
    navigate(`/${org.id}`, { replace: true });
  };
  return (
    <AuthLayout topLink={email}>
      <div className="au-view">
        <AuthHead eyebrow="You're in" title={<>Opening your <em>console</em></>} sub={`${org.name} is ready. Next: install the CLI and deploy your first app.`} />
        <ul className="au-handoff" aria-label="Setup">
          <li>Account signed in</li>
          <li>{org.name} created · Owner</li>
          <li>Starter picked · {starterById(starter).title}</li>
        </ul>
        <div className="au-device">
          <div className="au-device-head">
            <span>First run</span>
            <span>~10 min</span>
          </div>
          <pre className="au-pre au-pre-flush">{commands.map((c) => `$ ${c}`).join("\n")}</pre>
        </div>
        <button className="btn btn-primary" type="button" onClick={() => void open()} disabled={opening}>
          {opening ? "Opening…" : "Go to the console"} <span className="mk-arrow">→</span>
        </button>
        <p className="au-hint">These steps stay on your Overview until your first app is deployed.</p>
      </div>
    </AuthLayout>
  );
}
