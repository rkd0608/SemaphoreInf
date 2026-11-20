import { useState } from "react";
import type { ConsoleCost } from "../api/schemas";
import { useSetCostBudget } from "../api/hooks";
import { useOrg } from "./Shell";
import { useToast } from "./toast";
import { Card, Empty, Kpi, Meter } from "./ui";
import { formatCost, formatCostRate, formatCount, formatMinutes, shortId } from "../lib/format";

/** Spend tiles (ADR-108, P22-A5). Session plus idle warm cost always equals the billed total. */
export function CostKpis({ cost }: { cost: ConsoleCost }) {
  const t = cost.totals;
  return (
    <div className="grid kpis">
      <Kpi
        label="Spend"
        value={formatCost(t.billed_micros)}
        foot={`${formatCount(t.workers)} workers · ${formatMinutes(t.worker_seconds / 60)} billed`}
      />
      <Kpi
        label="Serving cost"
        value={formatCost(t.session_micros)}
        foot={`${formatMinutes(t.session_minutes)} settled session-minutes`}
      />
      <Kpi
        label="Idle warm cost"
        value={formatCost(t.idle_micros)}
        foot={t.billed_micros > 0 ? `${Math.round((t.idle_micros * 100) / t.billed_micros)}% of spend had no session` : "No billed time yet"}
      />
      <Kpi
        label="Cost per session-minute"
        value={formatCostRate(t.micros_per_session_minute)}
        foot={t.session_micros_per_minute === undefined ? "No settled minutes" : `Serving alone ${formatCostRate(t.session_micros_per_minute)}`}
      />
      <Kpi label="GPU-hours" value={(t.gpu_seconds / 3600).toLocaleString("en-US", { maximumFractionDigits: 1 })} foot={t.unpriced ? `${formatCount(t.unpriced)} unpriced workers` : "At each worker's declared price"} />
    </div>
  );
}

/**
 * The monthly spend limit, or the form to set one. Serving the numbers never depends on this
 * call: a refused write leaves the tiles exactly as they were.
 */
export function CostBudgetCard({ cost }: { cost: ConsoleCost }) {
  const { org } = useOrg();
  const toast = useToast();
  const [editing, setEditing] = useState(false);
  const [dollars, setDollars] = useState("");
  const save = useSetCostBudget(org.id, cost.app);
  const budget = cost.budget;
  const limit = budget?.limit_micros ?? 0;
  const ratio = limit > 0 ? (budget?.spent_micros ?? 0) / limit : null;
  const start = () => {
    setDollars(limit > 0 ? (limit / 1_000_000).toFixed(2) : "");
    setEditing(true);
  };
  const submit = () => {
    const value = Number.parseFloat(dollars);
    if (!Number.isFinite(value) || value <= 0) {
      toast.fail(new Error("Enter a monthly limit above zero."));
      return;
    }
    save.mutate(
      { limit_micros: Math.round(value * 1_000_000), alert_percent: budget?.alert_percent ?? 80 },
      {
        onSuccess: () => {
          toast.ok("Monthly budget saved.");
          setEditing(false);
        },
        onError: (error) => toast.fail(error),
      },
    );
  };
  return (
    <Card
      title="Monthly budget"
      note={budget ? budget.period : undefined}
      action={
        !editing && (
          <button className="btn btn-sm" type="button" onClick={start}>
            {limit > 0 ? "Change" : "Set a budget"}
          </button>
        )
      }
    >
      {editing ? (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            submit();
          }}
        >
          <label className="field" style={{ maxWidth: 260 }}>
            Monthly limit ({cost.app ? `app ${cost.app}` : "this organization"})
            <input className="input" inputMode="decimal" value={dollars} onChange={(e) => setDollars(e.target.value)} placeholder="500.00" autoFocus />
          </label>
          <p className="faint" style={{ fontSize: 12.5 }}>
            Alerts are written once when spend crosses {budget?.alert_percent ?? 80}% and again at the limit.
          </p>
          <div style={{ display: "flex", gap: 8 }}>
            <button className="btn btn-sm" type="submit" disabled={save.isPending}>
              {save.isPending ? "Saving…" : "Save budget"}
            </button>
            <button className="btn btn-sm" type="button" onClick={() => setEditing(false)}>
              Cancel
            </button>
          </div>
        </form>
      ) : limit === 0 ? (
        <Empty title="No budget set">Set a monthly limit to see how much of it this window's spend uses.</Empty>
      ) : (
        <div className="stack">
          <div style={{ display: "flex", justifyContent: "space-between", gap: 12, alignItems: "baseline" }}>
            <div className="num" style={{ fontSize: 22 }}>
              {formatCost(budget?.spent_micros ?? 0)} <span className="faint">of {formatCost(limit)}</span>
            </div>
            <span className="faint">{Math.round((ratio ?? 0) * 100)}% used</span>
          </div>
          <Meter ratio={ratio} label="Monthly spend against the budget" />
          <p className="faint" style={{ fontSize: 12.5 }}>
            Month to date. An alert is written once at {budget?.alert_percent ?? 80}% and again when the limit is reached.
          </p>
        </div>
      )}
    </Card>
  );
}

/** Cost by app and revision, the unit economics behind the tiles. */
export function CostTable({ cost }: { cost: ConsoleCost }) {
  return (
    <Card title="Cost by app and revision" note="Each worker's billed time at its declared price" flush>
      {cost.groups.length === 0 ? (
        <Empty title="No billed workers in this window">Workers appear once the ledger has their launch time.</Empty>
      ) : (
        <div className="table-wrap">
          <table className="data">
            <thead>
              <tr>
                <th>App</th>
                <th>Revision</th>
                <th className="right">Workers</th>
                <th className="right">Billed</th>
                <th className="right">Serving</th>
                <th className="right">Idle warm</th>
                <th className="right">Session-minutes</th>
                <th className="right">Per minute</th>
              </tr>
            </thead>
            <tbody>
              {cost.groups.map((g) => (
                <tr key={`${g.app}/${g.revision ?? ""}`}>
                  <td>{g.app}</td>
                  <td className="mono">{g.revision ? shortId(g.revision) : "—"}</td>
                  <td className="right num">{formatCount(g.workers)}</td>
                  <td className="right num">{formatCost(g.billed_micros)}</td>
                  <td className="right num">{formatCost(g.session_micros)}</td>
                  <td className="right num">{formatCost(g.idle_micros)}</td>
                  <td className="right num">{g.session_minutes.toLocaleString("en-US", { maximumFractionDigits: 1 })}</td>
                  <td className="right num">{formatCostRate(g.micros_per_session_minute)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}
