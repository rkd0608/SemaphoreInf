// The realtime model catalog (mockup 01): model cards with warm state, licence badge, status
// line and price. Signed in it lives under /:org/catalog; anonymous visitors see it at /explore.
import { useMemo, useState } from "react";
import { Link } from "react-router";
import { useCatalog, useRealtimeBilling } from "../../api/realtimeHooks";
import type { RealtimeEntry } from "../../api/realtimeSchemas";
import { artBars, Bars } from "../../components/Bars";
import { Icon } from "../../components/Icon";
import { Ph, Temp } from "../../components/realtime/ModelParts";
import { Badge, Empty, LoadError, PageHead, Segmented, Skeleton } from "../../components/ui";
import { licenceView, microsPerMinute, parseModelRef, perMinuteLabel } from "../../lib/realtime/catalog";

type Filter = "all" | "realtime" | "test";
const FILTERS: readonly { id: Filter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "realtime", label: "Speech to speech" },
  { id: "test", label: "Test models" },
];

function CatalogCard({ model, href }: { model: RealtimeEntry; href: string }) {
  const lic = licenceView(model.license_class, model.playground_allowed);
  const perMin = microsPerMinute(model);
  return (
    <Link className="card model-card" to={href} data-testid={`model-${model.id}`}>
      <div className="model-art" data-category="speech_to_speech">
        <Bars heights={artBars(model.id, 36)} />
        <span className="corner-left">
          <Temp model={model} />
        </span>
        <span className="corner">
          <Badge state={model.status} label={model.test_mode ? "Test" : model.serving_tier === "tuned" ? "Tuned" : "Preview"} tone={model.test_mode ? "warn" : "info"} />
        </span>
      </div>
      <div className="model-body">
        <div className="chips">
          <span className="chip">{model.id}</span>
          {!model.test_mode && (
            <span className="badge" data-tone={lic.tone}>
              {lic.api ? lic.label : "Playground only"}
            </span>
          )}
        </div>
        <h3>{model.name}</h3>
        <p>{model.tagline}</p>
        <p className="pg-card-line pg-mini">{model.status_line}</p>
        <div className="model-stats">
          <div>
            <b className="num">{model.samples[0]?.median_first_audio_ms != null ? `${Math.round(model.samples[0].median_first_audio_ms)} ms` : "—"}</b>
            first audio median
          </div>
          <div>
            <b className="num">
              <Ph on={model.price?.illustrative}>{model.test_mode ? "Free" : perMinuteLabel(perMin).replace("/min", "")}</Ph>
            </b>
            {model.test_mode ? "test keys" : "per connected minute"}
          </div>
        </div>
      </div>
    </Link>
  );
}

export function CatalogView({ base, orgId }: { base: string; orgId: string | null }) {
  const catalog = useCatalog();
  const billing = useRealtimeBilling(orgId);
  const [filter, setFilter] = useState<Filter>("realtime");
  const [query, setQuery] = useState("");
  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    return (catalog.data ?? []).filter(
      (m) => (filter === "all" || (filter === "test" ? m.test_mode : !m.test_mode)) && (q === "" || `${m.name} ${m.id} ${m.tagline} ${m.provider}`.toLowerCase().includes(q)),
    );
  }, [catalog.data, filter, query]);
  return (
    <>
      <PageHead
        title="Realtime models"
        sub="Newly released open models, production-ready behind one API. Listen to samples, talk in the playground, then call them pinned to a dated revision."
        actions={
          <label className="search">
            <Icon name="search" size={15} />
            <input type="search" placeholder="Search models" value={query} onChange={(e) => setQuery(e.target.value)} aria-label="Search models" />
          </label>
        }
      />
      {billing.data?.regime === "strict" && billing.data.balance_micros > 0 && (
        <div className="notice" style={{ borderColor: "color-mix(in srgb, var(--good) 35%, transparent)", background: "var(--good-bg)" }}>
          <Icon name="gift" />
          <div>
            <strong>You have {`$${(billing.data.balance_micros / 1_000_000).toFixed(2)}`} of free credit.</strong> Talk to any model in the playground: 5-minute sessions, 30 minutes a day.
          </div>
        </div>
      )}
      <div className="catalog-bar">
        <Segmented value={filter} options={FILTERS} onChange={setFilter} label="Model kind" />
        <span className="card-note">Prices with a dashed underline are placeholders until our benchmark run measures them.</span>
      </div>
      {catalog.isPending ? (
        <div className="models">
          {[0, 1, 2].map((i) => (
            <div key={i} className="card model-card">
              <Skeleton height={150} />
            </div>
          ))}
        </div>
      ) : catalog.isError ? (
        <LoadError error={catalog.error} retry={() => void catalog.refetch()} />
      ) : shown.length === 0 ? (
        <Empty title={query ? "No models match your search" : "No realtime models here yet"}>The realtime catalog appears once it is enabled on this deployment.</Empty>
      ) : (
        <div className="models pg-catalog">
          {shown.flatMap((m) => {
            const ref = parseModelRef(m.id);
            return ref ? [<CatalogCard key={m.id} model={m} href={`${base}/${ref.owner}/${ref.name}`} />] : [];
          })}
        </div>
      )}
    </>
  );
}
