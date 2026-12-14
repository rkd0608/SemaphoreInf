import { useState } from "react";
import { Link, useParams } from "react-router";
import { useBilling, useCharges, useModel } from "../api/modelHooks";
import type { BillingCharge, ModelEntry } from "../api/schemas";
import { Icon } from "../components/Icon";
import { Playground } from "../components/Playground";
import { useOrg } from "../components/Shell";
import { Badge, Card, Copy, Empty, Kpi, LoadError, PageHead, Segmented, Skeleton, SkeletonRows } from "../components/ui";
import { formatLatency, relativeTime } from "../lib/format";
import { CATEGORY_LABEL, estimateMicros, formatPrice, formatUsd, PUBLIC_API_ORIGIN, snippet, STATUS_LABEL, type SnippetLanguage } from "../lib/modelapi";

type Tab = "playground" | "api" | "pricing" | "usage";
const TABS: readonly { id: Tab; label: string }[] = [
  { id: "playground", label: "Playground" },
  { id: "api", label: "API" },
  { id: "pricing", label: "Pricing" },
  { id: "usage", label: "Usage" },
];
const LANGUAGES: readonly { id: SnippetLanguage; label: string }[] = [
  { id: "curl", label: "curl" },
  { id: "python", label: "Python" },
  { id: "typescript", label: "TypeScript" },
];
const STATUS_TONE = { live: "good", preview: "info", coming_soon: "neutral" } as const;

function CodeCard({ model }: { model: ModelEntry }) {
  const { org } = useOrg();
  const [language, setLanguage] = useState<SnippetLanguage>("curl");
  const code = snippet(language, model);
  return (
    <Card title="Call it from code" action={<Segmented value={language} options={LANGUAGES} onChange={setLanguage} label="Language" />}>
      <div className="code-bar">
        <span className="card-note">
          Create a key under <Link to={`/${org.id}/keys`}>API keys</Link> and set it as <span className="mono">SEMAFORE_API_KEY</span>.
        </span>
        <Copy value={code} display="Copy" mono={false} />
      </div>
      <pre className="code-block">{code}</pre>
    </Card>
  );
}

function Details({ model }: { model: ModelEntry }) {
  const endpoint = `${PUBLIC_API_ORIGIN}${model.endpoint ?? "/v1/audio/speech"}`;
  return (
    <Card title="Details">
      <dl className="facts">
        <dt>Model ID</dt>
        <dd>
          <Copy value={model.id} />
        </dd>
        <dt>Endpoint</dt>
        <dd>
          <Copy value={endpoint} display={`POST ${model.endpoint ?? "/v1/audio/speech"}`} />
        </dd>
        <dt>Category</dt>
        <dd>{CATEGORY_LABEL[model.category]}</dd>
        {model.engine && (
          <>
            <dt>Engine</dt>
            <dd>{model.engine}</dd>
          </>
        )}
        <dt>First audio</dt>
        <dd className="num">{model.first_audio_p95_ms == null ? "Not measured yet" : `${formatLatency(model.first_audio_p95_ms)} p95`}</dd>
        {model.sample_rate_hz && (
          <>
            <dt>Output</dt>
            <dd className="num">{model.sample_rate_hz / 1000} kHz, 16-bit mono WAV</dd>
          </>
        )}
        {model.max_input_characters && (
          <>
            <dt>Max input</dt>
            <dd className="num">{model.max_input_characters.toLocaleString("en-US")} characters</dd>
          </>
        )}
        {model.voices.length > 0 && (
          <>
            <dt>Voices</dt>
            <dd>{model.voices.map((v) => v.name).join(", ")}</dd>
          </>
        )}
      </dl>
    </Card>
  );
}

function PricingCards({ model, orgId }: { model: ModelEntry; orgId: string }) {
  const billing = useBilling(orgId);
  const unit = model.price?.unit;
  const amount = model.price === null ? "—" : formatUsd(model.price.micros_per_unit).replace(/\.00$/, "");
  return (
    <>
      <Kpi label="Price" value={amount} unit={unit ? `per ${unit}` : undefined} foot="Failed or cancelled requests are not charged." />
      <Kpi
        label="Your credit"
        value={billing.data ? formatUsd(billing.data.balance_micros) : <Skeleton width={110} height={34} />}
        foot={
          <Link className="btn btn-sm" to={`/${orgId}/billing`} style={{ marginTop: 6 }}>
            Add credit
          </Link>
        }
      />
    </>
  );
}

function PricingTab({ model }: { model: ModelEntry }) {
  const examples = [100, 1_000, 10_000, 1_000_000];
  return (
    <Card title="How you are charged" note={formatPrice(model)}>
      <div className="stack">
        <p className="page-sub" style={{ marginTop: 0 }}>
          Each request is charged for the characters you send, rounded up to the nearest millionth of a dollar. We hold the cost when the request starts and
          charge it only when all the audio is delivered. A request that fails, or that you cancel, costs nothing.
        </p>
        <table className="data">
          <thead>
            <tr>
              <th>Text sent</th>
              <th className="right">Cost</th>
            </tr>
          </thead>
          <tbody>
            {examples.map((n) => (
              <tr key={n}>
                <td className="num">{n.toLocaleString("en-US")} characters</td>
                <td className="right num">{formatUsd(estimateMicros(model, n))}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Card>
  );
}

function UsageTab({ model, orgId }: { model: ModelEntry; orgId: string }) {
  const charges = useCharges(orgId);
  if (charges.isPending) return <Card title="Recent requests"><SkeletonRows rows={5} /></Card>;
  if (charges.isError) return <LoadError error={charges.error} retry={() => void charges.refetch()} />;
  const rows = charges.data.charges.filter((c: BillingCharge) => c.model === model.id);
  if (rows.length === 0) return <Empty title="No requests yet">Requests to {model.name} from the playground or the API appear here.</Empty>;
  return (
    <Card title="Recent requests" note={<Link to={`/${orgId}/billing`}>All charges</Link>} flush>
      <table className="data">
        <thead>
          <tr>
            <th>Time</th>
            <th>Key</th>
            <th className="right">Characters</th>
            <th className="right">Audio</th>
            <th className="right">Cost</th>
            <th>Status</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((c) => (
            <tr key={c.id}>
              <td>{relativeTime(c.at)}</td>
              <td>{c.key_name ?? "—"}</td>
              <td className="right num">{c.characters?.toLocaleString("en-US") ?? "—"}</td>
              <td className="right num">{c.audio_seconds === undefined ? "—" : `${c.audio_seconds.toFixed(1)} s`}</td>
              <td className="right num">{formatUsd(c.amount_micros)}</td>
              <td>
                <Badge state={c.status === "charged" ? "succeeded" : "cancelled"} label={c.status === "charged" ? "Charged" : "Not charged"} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </Card>
  );
}

export function ModelDetail() {
  const { org } = useOrg();
  const { model: id = "" } = useParams();
  const model = useModel(org.id, id);
  const billing = useBilling(org.id);
  const [tab, setTab] = useState<Tab>("playground");
  const crumb = (
    <>
      <Link to={`/${org.id}/models`}>Models</Link> <Icon name="right" size={12} />
    </>
  );

  if (model.isPending) {
    return (
      <>
        <PageHead eyebrow={crumb} title={<Skeleton width={220} height={38} />} />
        <SkeletonRows rows={6} />
      </>
    );
  }
  if (model.isError) return <LoadError error={model.error} retry={() => void model.refetch()} />;
  const m = model.data;

  return (
    <>
      <PageHead
        eyebrow={crumb}
        title={
          <span style={{ display: "inline-flex", alignItems: "center", gap: 14, flexWrap: "wrap" }}>
            {m.name}
            <Badge state={m.status} label={STATUS_LABEL[m.status]} tone={STATUS_TONE[m.status]} />
          </span>
        }
        sub={m.tagline}
        actions={
          <>
            <button type="button" className="btn" onClick={() => setTab("api")}>
              API reference
            </button>
            <Link className="btn btn-primary" to={`/${org.id}/keys`}>
              <Icon name="plus" size={15} /> Create API key
            </Link>
          </>
        }
      />
      <nav className="tabs" aria-label="Model sections">
        {TABS.map((t) => (
          <button key={t.id} type="button" className={`tab${t.id === tab ? " active" : ""}`} aria-current={t.id === tab ? "page" : undefined} onClick={() => setTab(t.id)}>
            {t.label}
          </button>
        ))}
      </nav>
      <div className="grid cols-2">
        <div className="stack">
          {tab === "playground" && (m.status === "live" ? <Playground orgId={org.id} model={m} credit={billing.data?.balance_micros} /> : <Empty title="Not open yet">{m.name} is in preview. The playground opens when it goes live.</Empty>)}
          {(tab === "playground" || tab === "api") && <CodeCard model={m} />}
          {tab === "pricing" && <PricingTab model={m} />}
          {tab === "usage" && <UsageTab model={m} orgId={org.id} />}
        </div>
        <div className="stack">
          <Details model={m} />
          <PricingCards model={m} orgId={org.id} />
        </div>
      </div>
    </>
  );
}
