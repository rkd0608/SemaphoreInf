import { useEffect, useRef, useState, type ReactNode } from "react";

function useWidth<T extends HTMLElement>(): [React.RefObject<T | null>, number] {
  const ref = useRef<T>(null);
  const [width, setWidth] = useState(0);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const observer = new ResizeObserver(([entry]) => setWidth(Math.floor(entry?.contentRect.width ?? 0)));
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  return [ref, width];
}

/** A "nice" axis maximum: 1, 2 or 5 times a power of ten, at or above the value. */
export function niceMax(value: number): number {
  if (!(value > 0)) return 1;
  const power = 10 ** Math.floor(Math.log10(value));
  const step = [1, 2, 5, 10].find((m) => m * power >= value) ?? 10;
  return step * power;
}

export interface BarDatum {
  readonly key: number;
  readonly value: number;
  readonly label: string;
  readonly detail: ReactNode;
}

/**
 * One series over time as thin bars on a single axis. Hovering a column shows its values; the
 * same numbers are available in the table on the page.
 */
export function BarChart({ data, height = 220, series = 1, formatTick, ariaLabel }: { data: readonly BarDatum[]; height?: number; series?: 1 | 2; formatTick: (v: number) => string; ariaLabel: string }) {
  const [ref, width] = useWidth<HTMLDivElement>();
  const [active, setActive] = useState<number | null>(null);
  const pad = { top: 10, right: 4, bottom: 24, left: 40 };
  const innerW = Math.max(width - pad.left - pad.right, 0);
  const innerH = height - pad.top - pad.bottom;
  const max = niceMax(Math.max(...data.map((d) => d.value), 0));
  const band = data.length > 0 ? innerW / data.length : 0;
  const barW = Math.max(Math.min(band - 2, 34), 1);
  const ticks = [0, 0.5, 1].map((t) => t * max);
  const labelEvery = Math.max(1, Math.ceil(data.length / Math.max(Math.floor(innerW / 64), 1)));
  const hovered = active === null ? undefined : data[active];

  return (
    <div className="chart" data-series={series} ref={ref} style={{ height }}>
      {width > 0 && (
        <svg height={height} role="img" aria-label={ariaLabel} onMouseLeave={() => setActive(null)}>
          {ticks.map((t) => {
            const y = pad.top + innerH - (t / max) * innerH;
            return (
              <g key={t}>
                <line className="gridline" x1={pad.left} x2={width - pad.right} y1={y} y2={y} />
                <text x={pad.left - 8} y={y + 3.5} textAnchor="end">
                  {formatTick(t)}
                </text>
              </g>
            );
          })}
          {data.map((d, i) => {
            const h = d.value <= 0 ? 0 : Math.max((d.value / max) * innerH, 2);
            const x = pad.left + i * band + (band - barW) / 2;
            const r = Math.min(4, barW / 2, h);
            const y = pad.top + innerH - h;
            return (
              <g key={d.key}>
                {h > 0 && (
                  <path
                    className="bar"
                    data-active={active === i}
                    d={`M${x},${y + h} V${y + r} Q${x},${y} ${x + r},${y} H${x + barW - r} Q${x + barW},${y} ${x + barW},${y + r} V${y + h} Z`}
                  />
                )}
                {i % labelEvery === 0 && (
                  <text x={x + barW / 2} y={height - 6} textAnchor="middle">
                    {d.label}
                  </text>
                )}
                <rect x={pad.left + i * band} y={pad.top} width={band} height={innerH} fill="transparent" onMouseEnter={() => setActive(i)} />
              </g>
            );
          })}
        </svg>
      )}
      {hovered !== undefined && active !== null && (
        <div className="tooltip" style={{ left: Math.min(Math.max(pad.left + (active + 0.5) * band, 76), Math.max(width - 76, 76)), top: pad.top + innerH - (hovered.value / max) * innerH }}>
          {hovered.detail}
        </div>
      )}
    </div>
  );
}

/** A small trend line with no axes, for a tile. */
export function Sparkline({ values, width = 84, height = 28 }: { values: readonly number[]; width?: number; height?: number }) {
  if (values.length < 2) return null;
  const max = Math.max(...values);
  const min = Math.min(...values);
  const span = max - min || 1;
  const points = values.map((v, i) => [(i / (values.length - 1)) * (width - 4) + 2, height - 3 - ((v - min) / span) * (height - 6)] as const);
  const line = points.map(([x, y], i) => `${i === 0 ? "M" : "L"}${x.toFixed(1)},${y.toFixed(1)}`).join(" ");
  const last = points[points.length - 1];
  return (
    <svg width={width} height={height} aria-hidden="true">
      <path d={`${line} L${width - 2},${height} L2,${height} Z`} fill="var(--series-1)" opacity="0.1" />
      <path d={line} fill="none" stroke="var(--series-1)" strokeWidth="1.75" strokeLinejoin="round" strokeLinecap="round" />
      {last && <circle cx={last[0]} cy={last[1]} r="2.5" fill="var(--series-1)" stroke="var(--surface)" strokeWidth="1.5" />}
    </svg>
  );
}

const SERIES = ["var(--series-1)", "var(--series-2)", "var(--series-3)", "var(--series-4)"] as const;

export interface Part {
  readonly key: string;
  readonly label: string;
  readonly value: number;
  readonly share: number;
  readonly detail: string;
}

/** Folds parts beyond the palette into "Other" so a colour is never reused. */
export function foldParts(parts: readonly Part[], max: number = SERIES.length): Part[] {
  if (parts.length <= max) return [...parts];
  const rest = parts.slice(max - 1);
  const other: Part = {
    key: "__other",
    label: `Other (${rest.length})`,
    value: rest.reduce((a, p) => a + p.value, 0),
    share: rest.reduce((a, p) => a + p.share, 0),
    detail: "",
  };
  return [...parts.slice(0, max - 1), other];
}

/** Parts of a whole as one segmented bar with a labelled legend carrying the exact values. */
export function ShareBar({ parts, ariaLabel }: { parts: readonly Part[]; ariaLabel: string }) {
  const shown = foldParts(parts);
  const color = (p: Part, i: number): string => (p.key === "__other" ? "var(--series-other)" : (SERIES[i] ?? "var(--series-other)"));
  return (
    <div>
      <div className="segbar" role="img" aria-label={ariaLabel}>
        {shown.map((p, i) => (
          <span key={p.key} style={{ flex: `${Math.max(p.share, 0.004)} 0 0`, background: color(p, i) }} title={`${p.label}: ${p.value}`} />
        ))}
      </div>
      <ul className="legend">
        {shown.map((p, i) => (
          <li key={p.key}>
            <i style={{ background: color(p, i) }} />
            <span>{p.label}</span>
            <span className="num muted">{p.detail}</span>
            <span className="num share">{p.share > 0 && p.share < 0.01 ? "<1%" : `${Math.round(p.share * 100)}%`}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}
