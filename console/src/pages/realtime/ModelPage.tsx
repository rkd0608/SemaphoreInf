// A realtime model's page (mockups 02a-02c, 03, 04, 08): Overview, Playground, API and
// Benchmarks tabs. Signed in it is /:org/catalog/:owner/:name/:tab; anonymous visitors get the
// same overview and benchmarks at /explore/:owner/:name with a sign-up card instead of talk.
import { useEffect, useState, type ReactNode } from "react";
import { Link, useParams } from "react-router";
import { useCatalogModel, useRealtimeBilling } from "../../api/realtimeHooks";
import type { RealtimeDetail } from "../../api/realtimeSchemas";
import { Icon } from "../../components/Icon";
import { CreateKeyModal, GetCodeDrawer } from "../../components/realtime/GetCode";
import { BreakEvenCard, Conformance, LicenceCard, ModelHeader, PriceKpi, Samples, type ModelTab } from "../../components/realtime/ModelParts";
import { Card, LoadError, Skeleton } from "../../components/ui";
import { licenceView, pinnedRef } from "../../lib/realtime/catalog";
import { funnel } from "../../lib/realtime/funnel";
import { Benchmarks } from "./ModelBenchmarks";
import { ModelApi } from "./ModelApi";
import { ModelPlayground } from "./ModelPlayground";

const TABS: readonly ModelTab[] = ["overview", "playground", "api", "benchmarks"];

export interface ModelPageProps {
  /** Null for an anonymous visitor. */
  readonly orgId: string | null;
  /** Where the catalog lives: /:org/catalog or /explore. */
  readonly catalogBase: string;
}

function Details({ detail }: { detail: RealtimeDetail }) {
  return (
    <Card title="Details">
      <dl className="facts">
        <dt>Model</dt>
        <dd className="mono">{detail.id}</dd>
        <dt>Pinned</dt>
        <dd className="mono">{pinnedRef(detail)}</dd>
        <dt>Endpoint</dt>
        <dd className="mono">wss://api.semafore.app/v1/realtime</dd>
        <dt>Mode</dt>
        <dd>{detail.control_schema?.mode === "duplex" ? "Full duplex" : "Turn-based"}</dd>
        <dt>Voices</dt>
        <dd>{detail.voices.map((v) => v.name).join(", ") || "—"}</dd>
        {detail.dedicated && (
          <>
            <dt>Runs on</dt>
            <dd>{detail.dedicated.gpu_set} per replica</dd>
          </>
        )}
        <dt>Engine</dt>
        <dd>{detail.engine ?? "—"}</dd>
      </dl>
    </Card>
  );
}

function SignUpCard({ detail }: { detail: RealtimeDetail }) {
  const ref = `/go/models/${detail.id}`;
  return (
    <Card title="Talk to it live" note={detail.replica_state === "warm" ? "warm now" : "starts on request"}>
      <div className="stack" style={{ gap: 12 }}>
        <p className="muted">
          Sign up and get <b style={{ color: "var(--text)" }}>$5 of free credit</b>. Live sessions need an account; we don't offer anonymous sessions.
        </p>
        <ul className="pg-checklist">
          <li>
            <span className="n">1</span>
            <span className="what">
              Sign up with a verified email<small>no card</small>
            </span>
            <span />
          </li>
          <li>
            <span className="n">2</span>
            <span className="what">
              Talk in the playground<small>5-minute sessions, 30 minutes a day on free credit</small>
            </span>
            <span />
          </li>
          <li>
            <span className="n">3</span>
            <span className="what">
              Get code pinned to this revision<small>add credit to create a live API key</small>
            </span>
            <span />
          </li>
        </ul>
        <Link className="btn btn-primary" to={`/signup?return=${encodeURIComponent(ref)}`}>
          <Icon name="mic" size={15} />
          Sign up to talk · $5 free
        </Link>
      </div>
    </Card>
  );
}

function Overview({ detail, orgId, base }: { detail: RealtimeDetail; orgId: string | null; base: string }) {
  const lic = licenceView(detail.license_class, detail.playground_allowed);
  return (
    <div className="grid cols-2">
      <div className="stack">
        <Samples model={detail} />
        <Conformance detail={detail} />
        <LicenceCard detail={detail} />
      </div>
      <div className="stack">
        <PriceKpi model={detail} />
        {orgId === null ? (
          <SignUpCard detail={detail} />
        ) : (
          <Card title="Talk to it live" note={lic.playground ? "in your playground" : "not open"}>
            <p className="muted">{lic.playground ? "Open the playground to talk. Queueing and warm-up are free; billing starts when the model answers." : "This model is not open in the playground."}</p>
            {lic.playground && (
              <Link className="btn btn-primary" to={`${base}/playground`} style={{ marginTop: 12 }}>
                <Icon name="mic" size={15} />
                Open the playground
              </Link>
            )}
          </Card>
        )}
        {!detail.test_mode && <BreakEvenCard model={detail} deployTo={orgId !== null && lic.dedicated ? `${base}/deploy` : null} />}
        <Details detail={detail} />
      </div>
    </div>
  );
}

export function ModelPage({ orgId, catalogBase }: ModelPageProps) {
  const { owner = "", name = "", tab: rawTab } = useParams();
  const tab: ModelTab = TABS.includes(rawTab as ModelTab) ? (rawTab as ModelTab) : "overview";
  const model = useCatalogModel(owner, name);
  const billing = useRealtimeBilling(orgId);
  const [codeFor, setCodeFor] = useState<Record<string, unknown> | null>(null);
  const [keyOpen, setKeyOpen] = useState(false);
  const base = `${catalogBase}/${owner}/${name}`;
  const id = `${owner}/${name}`;

  useEffect(() => {
    funnel("model_page_view", orgId, id);
  }, [orgId, id]);

  if (model.isPending) return <Skeleton width={260} height={28} />;
  if (model.isError) return <LoadError error={model.error} retry={() => void model.refetch()} />;
  const detail = model.data;
  const lic = licenceView(detail.license_class, detail.playground_allowed);
  const paying = billing.data?.regime !== "strict";
  const keyReason = !lic.api ? (lic.reason ?? "Not licensed for API use") : !paying ? "Add credit to create a live API key" : null;

  let actions: ReactNode;
  if (orgId === null) {
    actions = (
      <Link className="btn btn-primary" to={`/signup?return=${encodeURIComponent(`/go/models/${detail.id}`)}`}>
        <Icon name="mic" size={15} />
        Sign up to talk · $5 free
      </Link>
    );
  } else if (!lic.api) {
    actions = (
      <>
        <button className="btn" type="button" disabled title={lic.reason ?? ""}>
          <Icon name="code" size={15} />
          Get code
        </button>
        <button className="btn btn-primary" type="button" disabled title={`${lic.reason ?? ""} (${lic.refusalCode})`}>
          <Icon name="lock" size={15} />
          API not available
        </button>
      </>
    );
  } else {
    actions = (
      <>
        <button className="btn" type="button" onClick={() => setCodeFor({})} data-testid="head-get-code">
          <Icon name="code" size={15} />
          Get code
        </button>
        <button className="btn btn-primary" type="button" disabled={keyReason !== null} title={keyReason ?? ""} onClick={() => setKeyOpen(true)} data-testid="create-key">
          <Icon name="plus" size={15} />
          Create API key
        </button>
      </>
    );
  }

  const eyebrow = (
    <>
      <Link to={catalogBase}>Models</Link> <Icon name="right" size={12} /> <span className="mono">{detail.id}</span>
    </>
  );

  return (
    <>
      <ModelHeader model={detail} base={base} eyebrow={eyebrow} actions={actions} tabs />
      {!lic.api && orgId !== null && (
        <div className="notice" data-tone="warn">
          <Icon name="lock" />
          <div>
            <strong>{lic.label}.</strong> {lic.reason} Get code and dedicated deploys stay closed; the API answers <span className="mono">{lic.refusalCode}</span>.
          </div>
        </div>
      )}
      {tab === "overview" && <Overview detail={detail} orgId={orgId} base={base} />}
      {tab === "benchmarks" && <Benchmarks detail={detail} />}
      {tab === "api" && <ModelApi detail={detail} orgId={orgId} billing={billing.data} onGetCode={() => setCodeFor({})} onCreateKey={() => setKeyOpen(true)} keyReason={keyReason} />}
      {tab === "playground" &&
        (orgId === null ? (
          <div className="grid cols-2">
            <SignUpCard detail={detail} />
            <Samples model={detail} />
          </div>
        ) : (
          <ModelPlayground detail={detail} orgId={orgId} billing={billing.data} onGetCode={lic.api ? (preset) => setCodeFor(preset) : undefined} />
        ))}
      {orgId !== null && (
        <>
          <GetCodeDrawer
            open={codeFor !== null}
            onClose={() => setCodeFor(null)}
            org={orgId}
            input={{ model: pinnedRef(detail), alias: detail.id, preset: codeFor ?? {}, test: detail.test_mode }}
            footer={
              <>
                <span className="pg-mini">{paying ? "Your key goes in SEMAFORE_API_KEY on your server." : "Add $10 of credit to use the API, or try it free with a test key."}</span>
                {paying ? (
                  <button className="btn btn-primary" type="button" onClick={() => (setCodeFor(null), setKeyOpen(true))}>
                    <Icon name="plus" size={14} />
                    Create API key
                  </button>
                ) : (
                  <Link className="btn btn-primary" to={`/${orgId}/billing`}>
                    Add credit
                  </Link>
                )}
              </>
            }
          />
          <CreateKeyModal open={keyOpen} onClose={() => setKeyOpen(false)} org={orgId} test={detail.test_mode} />
        </>
      )}
    </>
  );
}
