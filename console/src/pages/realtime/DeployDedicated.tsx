// Deploy a dedicated copy (mockups 07f, 07g): copy the catalog revision into the org as an app,
// then call it by app name. The copy route is proposed (gap D1), so a deployment without it
// says so instead of pretending.
// Realtime styles load with the realtime pages only (they are lazy chunks).
import "../../styles/playground.css";
import { useMemo, useState } from "react";
import { Link, useParams } from "react-router";
import { ApiError } from "../../api/client";
import { useCatalogModel, useDeployDedicated, useRealtimeBilling } from "../../api/realtimeHooks";
import { Icon } from "../../components/Icon";
import { BreakEvenCard } from "../../components/realtime/ModelParts";
import { useOrg } from "../../components/Shell";
import { Card, errorText, LoadError, Notice, PageHead, Skeleton } from "../../components/ui";
import { licenceView, pinnedRef, suggestAppName, validAppName } from "../../lib/realtime/catalog";
import { funnel } from "../../lib/realtime/funnel";
import { realtimeSnippet } from "../../lib/realtime/snippets";
import { formatUsd } from "../../lib/modelapi";

export function DeployDedicated() {
  const { org } = useOrg();
  const { owner = "", name = "" } = useParams();
  const model = useCatalogModel(owner, name);
  const billing = useRealtimeBilling(org.id);
  const deploy = useDeployDedicated(org.id);
  const [appName, setAppName] = useState<string | null>(null);
  const [replicas, setReplicas] = useState(1);
  // One idempotency key per intent: it changes only when the name or size does.
  const intent = useMemo(() => crypto.randomUUID(), [appName, replicas]);
  if (model.isPending) return <Skeleton width={260} height={28} />;
  if (model.isError) return <LoadError error={model.error} retry={() => void model.refetch()} />;
  const detail = model.data;
  const lic = licenceView(detail.license_class, detail.playground_allowed);
  const appValue = appName ?? suggestAppName(detail);
  const strict = billing.data?.regime === "strict";
  const base = `/${org.id}/catalog/${owner}/${name}`;
  const nameOk = validAppName(appValue);

  if (deploy.isSuccess) {
    const app = deploy.data.app;
    return (
      <>
        <PageHead eyebrow={<Link to={base}>{detail.name}</Link>} title={`${app} is deploying`} sub="Your dedicated copy of the pinned revision. Only your organization's keys resolve this name." />
        <Notice tone="info" icon="check">
          <strong>Copied {pinnedRef(detail)} into your organization as {app}.</strong> It warms up like any app; sessions on it are not charged per minute, the replicas are billed per second.
        </Notice>
        <div className="grid cols-2">
          <Card title="Call it by name" note="a one-line change">
            <p className="pg-mini">
              Before: <span className="mono">model="{pinnedRef(detail)}"</span> · After: <span className="mono">model="{app}"</span>
            </p>
            <pre className="pg-code" data-testid="dedicated-code">
              {realtimeSnippet("server", { model: app, alias: null, preset: {} })}
            </pre>
          </Card>
          <Card title="Next">
            <div className="pg-row">
              <Link className="btn btn-primary" to={`/${org.id}/apps/${app}/test`} data-testid="open-app-test">
                <Icon name="mic" size={14} />
                Talk to {app}
              </Link>
              <Link className="btn" to={`/${org.id}/apps/${app}`}>
                App overview
              </Link>
            </div>
          </Card>
        </div>
      </>
    );
  }

  // A route the API does not serve (SEMA_CATALOG_DEDICATED off) is a bare 404 with no error code;
  // a 404 with code not_found means the model or revision is gone.
  const unavailable = deploy.error instanceof ApiError && ((deploy.error.kind === "not_found" && deploy.error.code === undefined) || deploy.error.status === 405);
  const d = detail.dedicated;
  return (
    <>
      <PageHead eyebrow={<Link to={base}>{detail.name}</Link>} title="Deploy a dedicated copy" sub="Your own replicas of this revision under your own app name. Paid per replica-second, not per minute." />
      {!lic.dedicated ? (
        <Notice tone="warn" icon="lock">
          <strong>{lic.label}.</strong> {lic.reason} Dedicated copies are open to <span className="mono">commercial</span> and <span className="mono">commercial_conditions</span> models only.
        </Notice>
      ) : (
        <div className="grid cols-2">
          <Card title="Your copy">
            <form
              className="stack"
              style={{ gap: 12 }}
              onSubmit={(e) => {
                e.preventDefault();
                if (!nameOk || strict) return;
                deploy.mutate({ ref: pinnedRef(detail), app_name: appValue, replicas, intent }, { onSuccess: () => funnel("dedicated_deployed", org.id, detail.id) });
              }}
            >
              <label className="field">
                <span>App name</span>
                <input className="input mono" value={appValue} maxLength={64} onChange={(e) => setAppName(e.target.value.toLowerCase())} aria-invalid={!nameOk} data-testid="app-name" />
              </label>
              {!nameOk && <p className="pg-mini" style={{ color: "var(--bad)" }}>Use 3-64 lower-case letters, digits and single hyphens, starting with a letter.</p>}
              <label className="field">
                <span>Replicas (always on)</span>
                <input className="input" type="number" min={1} max={8} value={replicas} onChange={(e) => setReplicas(Math.max(1, Math.min(8, Number(e.target.value) || 1)))} />
              </label>
              <dl className="facts">
                <dt>Revision</dt>
                <dd className="mono">{pinnedRef(detail)}</dd>
                <dt>GPU set</dt>
                <dd>{d?.gpu_set ?? "from the revision's spec"}</dd>
                <dt>Cost</dt>
                <dd className="num">{d ? `${formatUsd(d.replica_price_micros_per_hour * replicas)}/h · ${formatUsd(d.replica_price_micros_per_hour * replicas * 730)}/month` : "billed per replica-second at your GPU price"}</dd>
                {lic.cls === "commercial_conditions" && (
                  <>
                    <dt>Conditions</dt>
                    <dd>The licence conditions travel with the copy.</dd>
                  </>
                )}
              </dl>
              {strict && (
                <Notice tone="warn" icon="alert">
                  Dedicated deploys need a paid top-up first. <Link className="pg-link" to={`/${org.id}/billing`}>Add credit</Link>
                </Notice>
              )}
              {deploy.isError && <Notice tone={unavailable ? "warn" : "bad"}>{unavailable ? "Dedicated copies are not enabled on this deployment yet (the copy route is still being built)." : errorText(deploy.error)}</Notice>}
              <button className="btn btn-primary" type="submit" disabled={!nameOk || strict || deploy.isPending} data-testid="deploy-submit">
                <Icon name="rocket" size={14} />
                {deploy.isPending ? "Deploying…" : `Deploy ${appValue}`}
              </button>
            </form>
          </Card>
          <BreakEvenCard model={detail} deployTo={null} />
        </div>
      )}
    </>
  );
}
