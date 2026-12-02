import { useCallback, useEffect, useRef, useState } from "react";
import { useInterval, useReducedMotion } from "../../lib/motion";

type Point = readonly [col: number, rowFromTop: number];

export interface SkylineLayout {
  /** Blocks that cut into the gradient. Rows count from the top of a 6-row band. */
  readonly blocks: readonly Point[];
  /** Where each tag sits, in the same order as `tags`. */
  readonly tags: readonly Point[];
}

export interface SkylineProps {
  readonly cols: number;
  readonly layouts: readonly SkylineLayout[];
  readonly tags: readonly (readonly [label: string, reading: string])[];
  readonly className?: string;
}

const ROW = 42;
const BAND_ROWS = 6;
const STEP_MS = 3400;

/** The stepped gradient band from the landing hero: blocks and labels move between layouts. */
export function Skyline({ cols, layouts, tags, className = "mk-sky" }: SkylineProps) {
  const reduced = useReducedMotion();
  const box = useRef<HTMLDivElement>(null);
  const [size, setSize] = useState({ w: 0, h: 0 });
  const [step, setStep] = useState(0);

  const measure = useCallback(() => {
    const el = box.current;
    if (el !== null) setSize({ w: el.clientWidth, h: el.clientHeight });
  }, []);
  useEffect(() => {
    measure();
    const el = box.current;
    if (el === null) return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [measure]);
  useInterval(() => setStep((s) => s + 1), reduced ? null : STEP_MS);

  const layout = layouts[step % layouts.length] ?? layouts[0];
  const cell = size.w / cols;
  const top = (row: number) => size.h - (BAND_ROWS - row) * ROW;
  const ready = size.w > 0 && layout !== undefined;

  return (
    <div className={className} aria-hidden="true">
      <div className="mk-sky-glow" />
      <div className="mk-sky-grid" />
      <div className="mk-sky-cells" ref={box}>
        {ready &&
          layout.blocks.map(([x, y], i) => (
            <div key={`b${i}`} className="mk-cell" style={{ left: x * cell, top: top(y), width: cell + 1, height: ROW + 1 }} />
          ))}
        {ready &&
          tags.map(([label, reading], i) => {
            const [x, y] = layout.tags[i] ?? [0, 0];
            return (
              <div key={label} className="mk-tag" style={{ left: Math.max(0, Math.min(x * cell, size.w - 150)), top: top(y) + 8 }}>
                <i>
                  <b>{reading}</b>
                </i>
                {label}
              </div>
            );
          })}
      </div>
    </div>
  );
}
