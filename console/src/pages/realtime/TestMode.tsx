// Test mode (mockups 06a, 06b): a svc_test_ key opens only the semafore/* CPU fakes, free and
// never on a GPU, and test grants can force an outcome with simulate. The key lives in this tab's
// memory only; reload and it is gone.
// Realtime styles load with the realtime pages only (they are lazy chunks).
import "../../styles/playground.css";
import { useMemo, useState } from "react";
import { mintTestSecret, useCatalog } from "../../api/realtimeHooks";
import { CreateKeyModal, GetCodeDrawer } from "../../components/realtime/GetCode";
import { PlaygroundSession } from "../../components/realtime/PlaygroundSession";
import type { PlaygroundTarget } from "../../components/realtime/usePlayground";
import { Icon } from "../../components/Icon";
import { useOrg } from "../../components/Shell";
import { Card, Empty, Notice, PageHead, Segmented } from "../../components/ui";
import { pinnedRef } from "../../lib/realtime/catalog";
import { SIMULATE_INFO, SIMULATE_OUTCOMES, simulateValue, TEST_KEY, TEST_MODELS, type SimulateOutcome } from "../../lib/realtime/simulate";
import { gatewayOrigin } from "../../lib/tryApp";

function SimulateCard({ outcome, afterS, onOutcome, onAfter, disabled }: { outcome: SimulateOutcome; afterS: number; onOutcome: (o: SimulateOutcome) => void; onAfter: (s: number) => void; disabled: boolean }) {
  const info = SIMULATE_INFO[outcome];
  return (
    <section className="card pg-sim">
      <header className="card-head">
        <h2 className="card-title">Simulate</h2>
        <span className="card-note">x_semafore.simulate</span>
      </header>
      <div className="card-body stack" style={{ gap: 10 }}>
        <label className="field">
          <span>Outcome</span>
          <select className="select" value={outcome} disabled={disabled} onChange={(e) => onOutcome(e.target.value as SimulateOutcome)} data-testid="simulate">
            {SIMULATE_OUTCOMES.map((o) => (
              <option key={o} value={o}>
                {SIMULATE_INFO[o].label}
                {o === "none" ? "" : ` (${o})`}
              </option>
            ))}
          </select>
        </label>
        {info.usesAfter && (
          <label className="field">
            <span>After (seconds)</span>
            <input className="input" type="number" min={0} max={3600} value={afterS} disabled={disabled} onChange={(e) => onAfter(Number(e.target.value) || 0)} />
          </label>
        )}
        <p className="pg-mini">
          <b>Expect:</b> {info.expect}
        </p>
      </div>
    </section>
  );
}

export function TestMode() {
  const { org } = useOrg();
  const catalog = useCatalog();
  const [key, setKey] = useState<string | null>(null);
  const [pasted, setPasted] = useState("");
  const [creating, setCreating] = useState(false);
  const [modelId, setModelId] = useState<string>("semafore/fake-turn");
  const [outcome, setOutcome] = useState<SimulateOutcome>("none");
  const [afterS, setAfterS] = useState(30);
  const [live, setLive] = useState(false);
  const [codeFor, setCodeFor] = useState<Record<string, unknown> | null>(null);
  const testModels = (catalog.data ?? []).filter((m) => m.test_mode);
  const model = testModels.find((m) => m.id === modelId) ?? testModels[0];
  const ref = model ? pinnedRef(model) : modelId;

  const target = useMemo<PlaygroundTarget>(
    () => ({
      model: ref,
      mint: async (preset, signal) => {
        const session = { type: "realtime", model: ref, ...preset };
        const s = await mintTestSecret(gatewayOrigin(import.meta.env.VITE_SEMA_GATEWAY_URL, window.location.origin), key ?? "", session, simulateValue({ outcome, afterS }), signal);
        return { secret: s.value, resolvedModel: s.x_semafore.resolved_model, maxSessionSeconds: s.x_semafore.max_session_seconds, idleTimeoutSeconds: s.x_semafore.idle_timeout_seconds };
      },
    }),
    [ref, key, outcome, afterS],
  );

  return (
    <div data-shell="test">
      <div className="pg-testbar" role="status" data-testid="test-banner">
        <Icon name="alert" size={14} />
        Test mode · {key ? <span className="mono">{key.slice(0, 13)}…</span> : "no test key yet"} · only semafore/* test models · nothing is billed
      </div>
      <PageHead title="Test mode" sub="Build against the realtime API before you pay: CPU fakes that speak the full protocol, with forced outcomes for your error handling. Free, rate-limited, never a GPU." />
      {key === null ? (
        <div className="grid cols-2">
          <Card title="Create a test key" note="svc_test_…">
            <p className="muted">A test key opens only semafore/echo, semafore/fake-turn and semafore/fake-duplex. Use it in CI and local development; switch to a live key when you are ready.</p>
            <div className="pg-row" style={{ marginTop: 12 }}>
              <button className="btn btn-primary" type="button" onClick={() => setCreating(true)} data-testid="create-test-key">
                <Icon name="plus" size={14} />
                Create test key
              </button>
            </div>
          </Card>
          <Card title="Already have one?" note="kept in this tab's memory only">
            <form
              className="pg-row"
              onSubmit={(e) => {
                e.preventDefault();
                if (TEST_KEY.test(pasted.trim())) setKey(pasted.trim());
                setPasted("");
              }}
            >
              <input className="input mono" type="password" autoComplete="off" placeholder="svc_test_…" value={pasted} onChange={(e) => setPasted(e.target.value)} aria-label="Test key" style={{ flex: 1 }} />
              <button className="btn" type="submit" disabled={!TEST_KEY.test(pasted.trim())}>
                Use key
              </button>
            </form>
            <p className="pg-mini" style={{ marginTop: 8 }}>
              Live keys are refused here: test mode accepts only keys that start with <span className="mono">svc_test_</span>.
            </p>
          </Card>
        </div>
      ) : testModels.length === 0 ? (
        <Empty title="No test models on this deployment">The semafore/* fakes appear once the catalog seeds them.</Empty>
      ) : (
        <>
          <div className="catalog-bar">
            <Segmented value={model?.id ?? modelId} options={testModels.filter((m) => (TEST_MODELS as readonly string[]).includes(m.id)).map((m) => ({ id: m.id, label: m.id }))} onChange={(v) => !live && setModelId(v)} label="Test model" />
            <button className="btn btn-sm" type="button" onClick={() => setKey(null)} disabled={live}>
              Forget key
            </button>
          </div>
          <Notice tone="info" icon="info">
            The fake replies with tones and canned transcripts; the event log and meter behave as in production, including <span className="mono">semafore.latency</span>.
          </Notice>
          <PlaygroundSession
            key={model?.id}
            host="test"
            who={model?.name ?? "fake"}
            target={target}
            controlSchema={model?.control_schema}
            perMinuteMicros={0}
            billing={undefined}
            topUpHref={`/${org.id}/billing`}
            onGetCode={(preset) => setCodeFor(preset)}
            onLiveChange={setLive}
            extra={<SimulateCard outcome={outcome} afterS={afterS} onOutcome={setOutcome} onAfter={setAfterS} disabled={live} />}
          />
        </>
      )}
      <CreateKeyModal open={creating} onClose={() => setCreating(false)} org={org.id} test onCreated={(t) => TEST_KEY.test(t) && setKey(t)} />
      <GetCodeDrawer open={codeFor !== null} onClose={() => setCodeFor(null)} org={org.id} input={{ model: ref, alias: model?.id ?? null, preset: codeFor ?? {}, test: true }} />
    </div>
  );
}
