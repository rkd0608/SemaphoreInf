import { useEffect, useState } from "react";
import { REALTIME_CONSOLE } from "../lib/realtime/flags";
import { funnel } from "../lib/realtime/funnel";
import { useNavigate, useSearchParams } from "react-router";
import { useBilling, useCharges, useCheckout, useRefreshBilling, useSetLimit } from "../api/modelHooks";
import type { BillingAccount, BillingCharge } from "../api/schemas";
import { Icon } from "../components/Icon";
import { Pager, usePaged } from "../components/pager";
import { useOrg } from "../components/Shell";
import { useToast } from "../components/toast";
import { Badge, Card, Empty, errorText, Kpi, LoadError, Meter, Modal, Notice, PageHead, Skeleton, SkeletonRows } from "../components/ui";
import { formatUtc, relativeTime } from "../lib/format";
import { can } from "../lib/permissions";
import { formatUsd, parseUsd, safeCheckoutUrl } from "../lib/modelapi";

const PRESETS = [10, 25, 100, 500] as const;
const MICROS = 1_000_000;
const MONTH = new Intl.DateTimeFormat("en-US", { month: "long" }).format(new Date());

const STATUS: Readonly<Record<string, { label: string; state: string }>> = {
  charged: { label: "Charged", state: "succeeded" },
  not_charged: { label: "Not charged", state: "cancelled" },
  credit_added: { label: "Credit added", state: "active" },
  insufficient_credit: { label: "Refused: no credit", state: "paused" },
  spend_limit_reached: { label: "Refused: limit", state: "paused" },
};

function AddCredit({ orgId, account, manage }: { orgId: string; account: BillingAccount; manage: boolean }) {
  const checkout = useCheckout(orgId);
  const navigate = useNavigate();
  const [preset, setPreset] = useState<number | null>(25);
  const [other, setOther] = useState("");
  const parsed = preset !== null ? { micros: preset * MICROS } : parseUsd(other, account.min_topup_micros, account.max_topup_micros);
  const invalid = "error" in parsed ? parsed.error : null;
  const [refused, setRefused] = useState<string | null>(null);

  const pay = (): void => {
    if ("error" in parsed) return;
    setRefused(null);
    checkout.mutate(parsed.micros, {
      onSuccess: ({ url }) => {
        const target = safeCheckoutUrl(url, window.location.origin);
        if (target === null) setRefused("The payment page address was not one this console trusts, so it was not opened.");
        else if (new URL(target).origin === window.location.origin) navigate(target.slice(window.location.origin.length));
        else window.location.assign(target);
      },
    });
  };

  if (!manage) {
    return (
      <Card title="Add credit">
        <Notice>Only organization admins and owners can add credit.</Notice>
      </Card>
    );
  }
  return (
    <Card title="Add credit" note="Card payment through Stripe">
      <div className="amounts" role="group" aria-label="Amount">
        {PRESETS.map((usd) => (
          <button key={usd} type="button" className="btn" aria-pressed={preset === usd} onClick={() => setPreset(usd)}>
            ${usd}
          </button>
        ))}
        <button type="button" className="btn" aria-pressed={preset === null} onClick={() => setPreset(null)}>
          Other amount
        </button>
      </div>
      <div className="topup-row">
        {preset === null && (
          <label className="field">
            <span>
              Amount ({formatUsd(account.min_topup_micros)} to {formatUsd(account.max_topup_micros)})
            </span>
            <input className="input num" inputMode="decimal" placeholder="$50" value={other} aria-invalid={other !== "" && invalid !== null} onChange={(e) => setOther(e.target.value)} autoFocus />
          </label>
        )}
        <button type="button" className="btn btn-primary" disabled={!account.checkout_enabled || invalid !== null || checkout.isPending} onClick={pay}>
          {checkout.isPending ? "Opening payment…" : `Continue to payment${"micros" in parsed ? ` · ${formatUsd(parsed.micros)}` : ""}`}
        </button>
      </div>
      {preset === null && other !== "" && invalid && <p className="card-note" style={{ marginTop: 8 }}>{invalid}</p>}
      <div className="stack" style={{ marginTop: 14 }}>
        {!account.checkout_enabled && <Notice tone="warn">Card payments are not set up on this deployment yet.</Notice>}
        {checkout.isError && <Notice tone="bad">{errorText(checkout.error)}</Notice>}
        {refused && <Notice tone="bad">{refused}</Notice>}
        <Notice icon="info">Credit is added as soon as the payment clears and never expires. Requests stop when it runs out; you are never billed after the fact.</Notice>
      </div>
    </Card>
  );
}

function LimitModal({ orgId, account, open, onClose }: { orgId: string; account: BillingAccount; open: boolean; onClose: () => void }) {
  const setLimit = useSetLimit(orgId);
  const toast = useToast();
  const [text, setText] = useState(account.monthly_limit_micros === null ? "" : String(account.monthly_limit_micros / MICROS));
  const parsed = text.trim() === "" ? { micros: null } : parseUsd(text, MICROS, 1_000_000 * MICROS);
  const invalid = "error" in parsed ? parsed.error : null;
  const save = (): void => {
    if ("error" in parsed) return;
    setLimit.mutate(parsed.micros, {
      onSuccess: () => {
        toast.ok(parsed.micros === null ? "Monthly limit removed." : `Monthly limit set to ${formatUsd(parsed.micros)}.`);
        onClose();
      },
    });
  };
  return (
    <Modal
      open={open}
      onClose={onClose}
      title="Monthly limit"
      description="Requests that would take this month's spend past the limit are refused before they run. Leave it empty for no limit."
      footer={
        <>
          <button type="button" className="btn btn-ghost" onClick={onClose}>
            Cancel
          </button>
          <button type="button" className="btn btn-primary" disabled={invalid !== null || setLimit.isPending} onClick={save}>
            {setLimit.isPending ? "Saving…" : "Save limit"}
          </button>
        </>
      }
    >
      <label className="field">
        <span>Limit per calendar month (UTC)</span>
        <input className="input num" inputMode="decimal" placeholder="No limit" value={text} aria-invalid={invalid !== null} onChange={(e) => setText(e.target.value)} />
      </label>
      {invalid && <p className="card-note" style={{ marginTop: 8 }}>{invalid}</p>}
      {setLimit.isError && <div style={{ marginTop: 12 }}><Notice tone="bad">{errorText(setLimit.error)}</Notice></div>}
    </Modal>
  );
}

function ChargeRow({ c }: { c: BillingCharge }) {
  const status = STATUS[c.status] ?? { label: c.status, state: "neutral" };
  const credit = c.kind === "credit";
  return (
    <tr>
      <td title={formatUtc(c.at)}>{relativeTime(c.at)}</td>
      <td>{credit ? "Credit top-up" : <span className="mono">{c.model ?? "—"}</span>}</td>
      <td>{c.key_name ?? "—"}</td>
      <td className="right num">{c.characters?.toLocaleString("en-US") ?? "—"}</td>
      <td className="right num">{c.audio_seconds === undefined ? "—" : `${c.audio_seconds.toFixed(1)} s`}</td>
      <td className="right num" style={credit ? { color: "var(--good)" } : undefined}>
        {credit ? `+${formatUsd(c.amount_micros)}` : formatUsd(c.amount_micros)}
      </td>
      <td>
        <Badge state={status.state} label={status.label} />
      </td>
    </tr>
  );
}

function Charges({ orgId }: { orgId: string }) {
  const charges = useCharges(orgId);
  const paged = usePaged(charges.data?.charges ?? []);
  if (charges.isPending) return <Card title="Recent charges"><SkeletonRows rows={6} /></Card>;
  if (charges.isError) return <LoadError error={charges.error} retry={() => void charges.refetch()} />;
  if (charges.data.charges.length === 0) return <Empty title="No charges yet">Requests to Model APIs and credit top-ups appear here.</Empty>;
  return (
    <Card title="Recent charges" note="Failed and cancelled requests cost $0" flush>
      <div style={{ overflowX: "auto" }}>
        <table className="data tight">
          <thead>
            <tr>
              <th>Time</th>
              <th>Model</th>
              <th>Key</th>
              <th className="right">Characters</th>
              <th className="right">Audio</th>
              <th className="right">Amount</th>
              <th>Status</th>
            </tr>
          </thead>
          <tbody>
            {paged.rows.map((c) => (
              <ChargeRow key={c.id} c={c} />
            ))}
          </tbody>
        </table>
      </div>
      <Pager paged={paged} noun="charges" />
    </Card>
  );
}

export function Billing() {
  const { org } = useOrg();
  const manage = can(org.role, "manage");
  const billing = useBilling(org.id);
  const [limitOpen, setLimitOpen] = useState(false);
  const [params, setParams] = useSearchParams();
  const toast = useToast();
  const topup = params.get("topup");
  const refreshBilling = useRefreshBilling(org.id);

  useEffect(() => {
    if (topup === null) return;
    if (topup === "success") {
      toast.ok("Payment received. Your credit updates as soon as it clears.");
      refreshBilling();
    }
    setParams({}, { replace: true });
  }, [topup, setParams, toast, refreshBilling, org.id]);

  // The first paid top-up, from the API's first_paid_at (the funnel keeps one per browser and org).
  const firstPaid = billing.data?.first_paid_at;
  useEffect(() => {
    if (REALTIME_CONSOLE && firstPaid) funnel("first_top_up", org.id);
  }, [firstPaid, org.id]);

  const a = billing.data;
  const limitRatio = a && a.monthly_limit_micros ? a.month_spent_micros / a.monthly_limit_micros : null;

  return (
    <>
      <PageHead
        title="Billing"
        sub="Model APIs are paid from prepaid credit. Requests are refused, not overcharged, when credit or your monthly limit runs out."
        actions={
          manage &&
          a && (
            <>
              <button type="button" className="btn" onClick={() => setLimitOpen(true)}>
                Set monthly limit
              </button>
              <a className="btn btn-primary" href="#add-credit">
                <Icon name="plus" size={15} /> Add credit
              </a>
            </>
          )
        }
      />
      {billing.isError ? (
        <LoadError error={billing.error} retry={() => void billing.refetch()} />
      ) : (
        <div className="stack">
          <div className="grid kpis">
            <Kpi
              label="Credit balance"
              value={a ? formatUsd(a.balance_micros) : <Skeleton width={120} height={36} />}
              foot={a && (a.held_micros > 0 ? `${formatUsd(a.held_micros)} held by requests in flight` : "Nothing held right now")}
            />
            <Kpi
              label={`Spent in ${MONTH}`}
              value={a ? formatUsd(a.month_spent_micros) : <Skeleton width={120} height={36} />}
              foot={a && `${a.month_requests.toLocaleString("en-US")} requests · ${a.month_characters.toLocaleString("en-US")} characters`}
            />
            <Kpi
              label="Monthly limit"
              value={a ? (a.monthly_limit_micros === null ? "None" : formatUsd(a.monthly_limit_micros)) : <Skeleton width={120} height={36} />}
              foot={a && a.monthly_limit_micros !== null ? <Meter ratio={limitRatio} label="Share of monthly limit spent" /> : "Spend is limited only by your credit"}
            />
          </div>
          <div id="add-credit">{a ? <AddCredit orgId={org.id} account={a} manage={manage} /> : <Card title="Add credit"><Skeleton height={80} /></Card>}</div>
          <Charges orgId={org.id} />
        </div>
      )}
      {a && limitOpen && <LimitModal orgId={org.id} account={a} open={limitOpen} onClose={() => setLimitOpen(false)} />}
    </>
  );
}
