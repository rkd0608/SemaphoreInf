import { useEffect, useRef, useState, type ReactNode } from "react";
import { ApiError } from "../api/client";
import { relativeTime, titleCase } from "../lib/format";
import { DOCS_ORIGIN } from "../lib/hosts";
import { toneOf, type Tone } from "../lib/status";
import { Icon, type IconName } from "./Icon";

export function Badge({ state, label, tone }: { state: string; label?: string; tone?: Tone }) {
  return (
    <span className="badge" data-tone={tone ?? toneOf(state)}>
      {label ?? titleCase(state)}
    </span>
  );
}

export function Card({ title, note, children, action, flush = false }: { title?: ReactNode; note?: ReactNode; action?: ReactNode; children: ReactNode; flush?: boolean }) {
  return (
    <section className="card">
      {title !== undefined && (
        <header className="card-head">
          <h2 className="card-title">{title}</h2>
          {action ?? (note !== undefined && <span className="card-note">{note}</span>)}
        </header>
      )}
      {flush ? <div style={{ paddingTop: title !== undefined ? 8 : 0 }}>{children}</div> : <div className="card-body">{children}</div>}
    </section>
  );
}

export function Kpi({ label, value, unit, foot, spark, live = false }: { label: string; value: ReactNode; unit?: string; foot?: ReactNode; spark?: ReactNode; live?: boolean }) {
  return (
    <div className="card kpi">
      <div className="kpi-label">
        {live && <span className="live-dot" aria-hidden="true" />}
        {label}
      </div>
      <div className="kpi-value num">
        {value}
        {unit && <small>{unit}</small>}
      </div>
      <div className="kpi-foot">{foot}</div>
      {spark && <div className="kpi-spark">{spark}</div>}
    </div>
  );
}

export function Skeleton({ width = "100%", height = 14 }: { width?: number | string; height?: number }) {
  return <span className="skeleton" style={{ width, height }} aria-hidden="true" />;
}

export function SkeletonRows({ rows = 4 }: { rows?: number }) {
  return (
    <div className="card-body stack" aria-busy="true" aria-label="Loading">
      {Array.from({ length: rows }, (_, i) => (
        <Skeleton key={i} width={`${92 - i * 11}%`} />
      ))}
    </div>
  );
}

export function Empty({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="empty">
      <h3>{title}</h3>
      {children && <p>{children}</p>}
      {action}
    </div>
  );
}

export function Notice({ tone = "info", icon, children }: { tone?: "info" | "warn" | "bad"; icon?: IconName; children: ReactNode }) {
  return (
    <div className="notice" data-tone={tone} role={tone === "bad" ? "alert" : undefined}>
      <Icon name={icon ?? (tone === "info" ? "info" : "alert")} />
      <div>{children}</div>
    </div>
  );
}

export function errorText(error: unknown): string {
  return error instanceof Error ? error.message : "Something went wrong.";
}

/** A failed load. The API's request ID is shown so support can find the request. */
export function LoadError({ error, retry }: { error: unknown; retry?: () => void }) {
  const requestId = error instanceof ApiError ? error.requestId : undefined;
  const code = error instanceof ApiError ? error.code : undefined;
  return (
    <Notice tone="bad">
      <strong>Could not load this.</strong> {errorText(error)}
      {code && (
        <>
          {" "}
          <a className="mono faint" href={`${DOCS_ORIGIN}/errors#${code}`} target="_blank" rel="noreferrer">
            {code}
          </a>
        </>
      )}
      {requestId && (
        <>
          {" "}
          <span className="mono faint">Request {requestId}</span>
        </>
      )}
      {retry && (
        <>
          {" "}
          <button className="btn btn-sm" onClick={retry} style={{ marginLeft: 8 }}>
            Try again
          </button>
        </>
      )}
    </Notice>
  );
}

/** When a panel last loaded, and whether the latest refresh failed. */
export function Freshness({ updatedAt, failing }: { updatedAt: number; failing: boolean }) {
  const [, tick] = useState(0);
  useEffect(() => {
    const id = setInterval(() => tick((n) => n + 1), 5_000);
    return () => clearInterval(id);
  }, []);
  if (updatedAt === 0) return null;
  const age = Date.now() - updatedAt;
  const stale = failing || age > 20_000;
  return (
    <span className="freshness" title={new Date(updatedAt).toISOString()}>
      <span className="live-dot" data-state={stale ? "stale" : "live"} aria-hidden="true" />
      {failing ? `Refresh failing · last loaded ${relativeTime(new Date(updatedAt).toISOString())}` : stale ? `Updated ${relativeTime(new Date(updatedAt).toISOString())}` : "Live"}
    </span>
  );
}

export function Segmented<T extends string>({ value, options, onChange, label }: { value: T; options: readonly { id: T; label: string }[]; onChange: (v: T) => void; label: string }) {
  return (
    <div className="segmented" role="group" aria-label={label}>
      {options.map((o) => (
        <button key={o.id} type="button" aria-pressed={o.id === value} onClick={() => onChange(o.id)}>
          {o.label}
        </button>
      ))}
    </div>
  );
}

export function Copy({ value, display, mono = true }: { value: string; display?: ReactNode; mono?: boolean }) {
  const [copied, setCopied] = useState(false);
  const copy = () => {
    navigator.clipboard.writeText(value).then(
      () => {
        setCopied(true);
        setTimeout(() => setCopied(false), 1400);
      },
      () => setCopied(false),
    );
  };
  return (
    <span className="copy">
      <span className={mono ? "mono" : undefined} title={value}>
        {display ?? value}
      </span>
      <button type="button" onClick={copy} aria-label={copied ? "Copied" : "Copy"}>
        <Icon name={copied ? "check" : "copy"} size={13} />
      </button>
    </span>
  );
}

/** `dismissible={false}` ignores Escape and backdrop clicks, for content that cannot be shown again. */
export function Modal({ open, onClose, title, description, children, footer, dismissible = true }: { open: boolean; onClose: () => void; title: string; description?: ReactNode; children?: ReactNode; footer: ReactNode; dismissible?: boolean }) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dialog = ref.current;
    if (!dialog) return;
    if (open && !dialog.open) dialog.showModal();
    if (!open && dialog.open) dialog.close();
  }, [open]);
  return (
    <dialog
      ref={ref}
      className="modal"
      onClose={onClose}
      onCancel={(e) => {
        if (!dismissible) e.preventDefault();
      }}
      onClick={(e) => {
        if (dismissible && e.target === ref.current) onClose();
      }}
    >
      {open && (
        <>
          <div className="modal-head">
            <h2>{title}</h2>
            {description && <p>{description}</p>}
          </div>
          {children && <div className="modal-body">{children}</div>}
          <div className="modal-foot">{footer}</div>
        </>
      )}
    </dialog>
  );
}

/** A confirmation for actions that interrupt traffic or cannot be undone. */
export function Confirm({ open, onClose, onConfirm, title, description, confirmLabel, danger = false, typed, pending, error }: {
  open: boolean;
  onClose: () => void;
  onConfirm: () => void;
  title: string;
  description: ReactNode;
  confirmLabel: string;
  danger?: boolean;
  /** When set, the user must type this text to enable the action. */
  typed?: string;
  pending: boolean;
  error?: unknown;
}) {
  const [text, setText] = useState("");
  useEffect(() => {
    if (!open) setText("");
  }, [open]);
  const blocked = pending || (typed !== undefined && text !== typed);
  return (
    <Modal
      open={open}
      onClose={onClose}
      title={title}
      description={description}
      footer={
        <>
          <button className="btn btn-ghost" type="button" onClick={onClose}>
            Cancel
          </button>
          <button className={`btn ${danger ? "btn-danger" : "btn-primary"}`} type="button" disabled={blocked} onClick={onConfirm}>
            {pending ? "Working…" : confirmLabel}
          </button>
        </>
      }
    >
      {(typed !== undefined || error !== undefined) && (
        <>
          {typed !== undefined && (
            <label className="field">
              <span>
                Type <b className="mono">{typed}</b> to confirm
              </span>
              <input className="input mono" value={text} onChange={(e) => setText(e.target.value)} autoComplete="off" spellCheck={false} />
            </label>
          )}
          {error !== undefined && error !== null && <div className="form-error">{errorText(error)}</div>}
        </>
      )}
    </Modal>
  );
}

/** Shown in place of a page whose data the API limits to admins and owners. */
export function AdminsOnly({ what, role }: { what: string; role: string }) {
  return (
    <section className="card">
      <Empty title="Admins and owners only">
        {what} can be seen by admins and owners of this organization. Your role is {role}. Ask an owner if you need access.
      </Empty>
    </section>
  );
}

export function PageHead({ eyebrow, title, sub, actions }: { eyebrow?: ReactNode; title: ReactNode; sub?: ReactNode; actions?: ReactNode }) {
  return (
    <header className="page-head">
      <div>
        {eyebrow && <div className="eyebrow">{eyebrow}</div>}
        <h1 className="page-title">{title}</h1>
        {sub && <p className="page-sub">{sub}</p>}
      </div>
      {actions && <div className="head-actions">{actions}</div>}
    </header>
  );
}

/** A share of a whole. `plain` turns off the high and full warning colours for simple ranking bars. */
export function Meter({ ratio, label, plain = false }: { ratio: number | null; label: string; plain?: boolean }) {
  const pct = ratio === null ? 0 : Math.min(100, Math.max(0, ratio * 100));
  const level = ratio === null || plain ? "none" : ratio >= 0.98 ? "full" : ratio >= 0.8 ? "high" : "ok";
  return (
    <div className="meter" data-level={level} role="meter" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(pct)}>
      <span style={{ width: `${pct}%` }} />
    </div>
  );
}
