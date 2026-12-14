import { useMemo, useState } from "react";
import { Link } from "react-router";
import { useModels } from "../api/modelHooks";
import { MODEL_CATEGORIES, type ModelEntry } from "../api/schemas";
import { artBars, Bars } from "../components/Bars";
import { Icon } from "../components/Icon";
import { useOrg } from "../components/Shell";
import { Badge, Empty, LoadError, PageHead, Segmented, Skeleton } from "../components/ui";
import { CATEGORY_LABEL, formatUsd, STATUS_LABEL } from "../lib/modelapi";
import { formatLatency } from "../lib/format";

type Filter = "all" | ModelEntry["category"];
const FILTERS: readonly { id: Filter; label: string }[] = [{ id: "all", label: "All" }, ...MODEL_CATEGORIES.map((c) => ({ id: c, label: CATEGORY_LABEL[c] }))];
const STATUS_TONE = { live: "good", preview: "info", coming_soon: "neutral" } as const;

function priceStat(model: ModelEntry): { value: string; unit: string } {
  if (model.price === null) return { value: "—", unit: "price to come" };
  return { value: formatUsd(model.price.micros_per_unit).replace(/\.00$/, ""), unit: `per ${model.price.unit}` };
}

function ModelCard({ model, orgId }: { model: ModelEntry; orgId: string }) {
  const price = priceStat(model);
  const body = (
    <>
      <div className="model-art" data-category={model.category}>
        <Bars heights={artBars(model.id, 36)} />
        <span className="corner">
          <Badge state={model.status} label={STATUS_LABEL[model.status]} tone={STATUS_TONE[model.status]} />
        </span>
      </div>
      <div className="model-body">
        <div className="chips">
          <span className="chip">{model.id}</span>
          <span className="chip">{CATEGORY_LABEL[model.category]}</span>
        </div>
        <h3>{model.name}</h3>
        <p>{model.tagline}</p>
        <div className="model-stats">
          <div>
            <b className="num">{model.first_audio_p95_ms == null ? "—" : formatLatency(model.first_audio_p95_ms)}</b>
            first audio p95
          </div>
          <div>
            <b className="num">{price.value}</b>
            {price.unit}
          </div>
        </div>
      </div>
    </>
  );
  if (model.status === "coming_soon") {
    return (
      <div className="card model-card" aria-disabled="true">
        {body}
      </div>
    );
  }
  return (
    <Link className="card model-card" to={`/${orgId}/models/${encodeURIComponent(model.id)}`}>
      {body}
    </Link>
  );
}

export function Models() {
  const { org } = useOrg();
  const models = useModels(org.id);
  const [filter, setFilter] = useState<Filter>("all");
  const [query, setQuery] = useState("");

  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    return (models.data ?? []).filter(
      (m) => (filter === "all" || m.category === filter) && (q === "" || `${m.name} ${m.id} ${m.tagline} ${m.provider}`.toLowerCase().includes(q)),
    );
  }, [models.data, filter, query]);
  const note = models.data?.find((m) => m.latency_note !== undefined)?.latency_note;

  return (
    <>
      <PageHead
        title="Models"
        sub="Models we tune and run on our own engines. Call them with an API key; you pay per use from your credit."
        actions={
          <label className="search">
            <Icon name="search" size={15} />
            <input type="search" placeholder="Search models" value={query} onChange={(e) => setQuery(e.target.value)} aria-label="Search models" />
          </label>
        }
      />
      <div className="catalog-bar">
        <Segmented value={filter} options={FILTERS} onChange={setFilter} label="Model category" />
        {note && <span className="card-note">Latency: {note.charAt(0).toLowerCase() + note.slice(1)}</span>}
      </div>
      {models.isPending ? (
        <div className="models">
          {[0, 1, 2].map((i) => (
            <div key={i} className="card model-card">
              <Skeleton height={150} />
              <div className="model-body">
                <Skeleton width={160} height={18} />
                <Skeleton height={14} />
              </div>
            </div>
          ))}
        </div>
      ) : models.isError ? (
        <LoadError error={models.error} retry={() => void models.refetch()} />
      ) : shown.length === 0 ? (
        <Empty title={query ? "No models match your search" : "No models in this category yet"}>More models are on the way.</Empty>
      ) : (
        <div className="models">
          {shown.map((m) => (
            <ModelCard key={m.id} model={m} orgId={org.id} />
          ))}
        </div>
      )}
    </>
  );
}
