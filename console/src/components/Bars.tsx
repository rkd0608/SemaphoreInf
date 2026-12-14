// Waveform-style bars: the art on model cards and the playground's output.

/** Bar heights for a model card's art, fixed per model so the picture does not change on refresh. */
export function artBars(seed: string, count: number): number[] {
  let h = Array.from(seed).reduce((a, c) => (Math.imul(a, 31) + c.charCodeAt(0)) >>> 0, 7);
  return Array.from({ length: count }, (_, i) => {
    h = (Math.imul(h ^ (h >>> 15), 2246822519) + i) >>> 0;
    const envelope = Math.sin((Math.PI * (i + 0.5)) / count);
    return Math.round(12 + 88 * envelope * (0.35 + 0.65 * ((h % 1000) / 1000)));
  });
}

export function Bars({ heights, dimFrom }: { heights: readonly number[]; dimFrom?: number }) {
  return (
    <div className="bars" aria-hidden="true">
      {heights.map((h, i) => (
        <i key={i} className={dimFrom !== undefined && i >= dimFrom ? "dim" : undefined} style={{ height: `${Math.max(3, h)}%` }} />
      ))}
    </div>
  );
}
