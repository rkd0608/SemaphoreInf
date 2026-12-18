// A catalog model's playground tab (mockups 03, 04, 07b, 07h, 08). Before the session: the
// cold-model start card (one start request a day on free credit, the warm-up wait) and the
// paused free playground. The session itself is the shared PlaygroundSession.
import { useMemo, useState } from "react";
import { Link, useSearchParams } from "react-router";
import { mintPlaygroundSecret } from "../../api/realtimeHooks";
import type { RealtimeBilling, RealtimeDetail } from "../../api/realtimeSchemas";
import { Icon } from "../../components/Icon";
import { PlaygroundSession } from "../../components/realtime/PlaygroundSession";
import type { PlaygroundTarget } from "../../components/realtime/usePlayground";
import { Card } from "../../components/ui";
import { availability, licenceView, microsPerMinute, pinnedRef } from "../../lib/realtime/catalog";
import { funnel } from "../../lib/realtime/funnel";
import { REFUSALS } from "../../lib/realtime/reasons";

function utc(iso: string | undefined): string {
  if (!iso) return "00:00 UTC";
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? "00:00 UTC" : `${d.toISOString().slice(11, 16)} UTC`;
}

export function ModelPlayground({ detail, orgId, billing, onGetCode }: { detail: RealtimeDetail; orgId: string; billing: RealtimeBilling | undefined; onGetCode?: (preset: Record<string, unknown>) => void }) {
  const [params] = useSearchParams();
  const lic = licenceView(detail.license_class, detail.playground_allowed);
  const temp = availability(detail);
  const [startAsked, setStartAsked] = useState(false);
  const model = pinnedRef(detail);
  const target = useMemo<PlaygroundTarget>(
    () => ({
      model,
      mint: async (preset, signal) => {
        const s = await mintPlaygroundSecret(orgId, { type: "realtime", model, ...preset }, signal);
        return { secret: s.value, resolvedModel: s.x_semafore.resolved_model, maxSessionSeconds: s.x_semafore.max_session_seconds, idleTimeoutSeconds: s.x_semafore.idle_timeout_seconds };
      },
      onLive: () => funnel("first_playground_session", orgId, detail.id),
    }),
    [model, orgId, detail.id],
  );

  if (!lic.playground) {
    return (
      <Card title="Not in the playground">
        <p className="muted">{lic.reason ?? "This model is not open in the playground."} Samples and benchmarks are still public.</p>
      </Card>
    );
  }

  const strict = billing?.regime === "strict";
  if (strict && billing?.free_playground?.open === false) {
    const copy = REFUSALS.free_playground_closed;
    return (
      <div className="pg-wait" data-testid="paused">
        <div className="pg-wait-main card" style={{ padding: 22 }}>
          <h3>{copy?.title}</h3>
          <p className="muted">{copy?.body}</p>
          <p className="pg-mini">Reopens at {utc(billing.free_playground.reopens_at)}. Live sessions already running finish normally.</p>
          <div className="pg-row">
            <Link className="btn btn-primary" to={`/${orgId}/billing`}>
              Add credit to keep talking
            </Link>
            <Link className="btn" to={`/${orgId}/test-mode`}>
              Try test mode
            </Link>
          </div>
        </div>
      </div>
    );
  }

  if ((temp.temp === "cold" || temp.temp === "starting") && !startAsked) {
    return (
      <div className="pg-wait" data-testid="cold">
        <div className="pg-wait-main card" style={{ padding: 22 }}>
          <h3>{temp.temp === "starting" ? "This model is starting" : `${detail.name} is asleep`}</h3>
          <p className="muted">
            {temp.temp === "starting"
              ? "Someone already asked for it. Join now and wait in the playground; waiting is free."
              : "Previews without steady traffic sleep to keep prices low. Starting one takes about 20 minutes and costs you nothing: the start is charged to the model's own budget."}
          </p>
          <div className="pg-big-num">
            ~20<small>min to warm · stays warm 15 min after the last session</small>
          </div>
          <ul className="pg-phases">
            <li data-s="">
              <i />
              <span>Find a GPU set</span>
              <span className="t" />
            </li>
            <li data-s="">
              <i />
              <span>Pull the image and weights</span>
              <span className="t" />
            </li>
            <li data-s="">
              <i />
              <span>Load the engine and warm up</span>
              <span className="t" />
            </li>
          </ul>
          <div className="pg-row">
            <button className="btn btn-primary" type="button" onClick={() => setStartAsked(true)} data-testid="start-model">
              <Icon name="rocket" size={14} />
              {temp.temp === "starting" ? "Join and wait" : "Start it for me"}
            </button>
            <span className="pg-mini">{strict ? "Free-credit accounts get one start request a day; the next is at 00:00 UTC." : "Paying accounts are limited only by the model's monthly start budget."}</span>
          </div>
        </div>
        <aside className="pg-wait-side card" style={{ padding: 18 }}>
          <h3 style={{ fontSize: 16 }}>Meanwhile</h3>
          <p className="pg-mini">Listen to the recorded samples on the Overview tab, or talk to a warm model now. Others can use it while it is warm, so you may find it already running.</p>
        </aside>
      </div>
    );
  }

  return (
    <PlaygroundSession
      host="catalog"
      who={detail.name}
      target={target}
      controlSchema={detail.control_schema}
      perMinuteMicros={detail.test_mode ? 0 : microsPerMinute(detail)}
      illustrative={detail.price?.illustrative}
      billing={billing}
      topUpHref={`/${orgId}/billing`}
      welcome={params.get("welcome") === "1"}
      onGetCode={onGetCode}
    />
  );
}
