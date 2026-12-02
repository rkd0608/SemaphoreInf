import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router";
import { client } from "../../api/runtime";
import * as s from "../../api/schemas";
import { LoadError } from "../../components/ui";
import { BRAND, MAX_ORG_NAME, orgNameProblem } from "../../lib/marketing";
import { AuthHead, AuthLayout } from "./AuthLayout";

/** Shown after first sign-in, when the account belongs to no organization yet. */
export function CreateOrg({ email }: { email?: string }) {
  const [name, setName] = useState("");
  const [touched, setTouched] = useState(false);
  const queries = useQueryClient();
  const navigate = useNavigate();
  const create = useMutation({
    mutationFn: (orgName: string) => client.send("POST", "/v1/orgs", s.organization, { body: { name: orgName } }),
    onSuccess: async (org) => {
      await queries.invalidateQueries({ queryKey: ["orgs"] });
      navigate(`/${org.id}`, { replace: true });
    },
  });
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
          eyebrow="Last step · Organization"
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
