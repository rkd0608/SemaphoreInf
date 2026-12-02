/** Line glyphs used only on the landing and sign-in pages. The console's own set is in Icon.tsx. */
const GLYPHS = {
  check: "M5 12.5l4.5 4.5L19 7.5",
  file: "M4 4h10l6 6v10H4zM14 4v6h6",
  code: "M8 6l-6 6 6 6M16 6l6 6-6 6",
  clock: "M12 4a8 8 0 1 0 0 16 8 8 0 0 0 0-16M12 8v4l3 2",
  socket: "M4 8h16M4 16h16M8 4l-4 4 4 4M16 12l4 4-4 4",
  video: "M3 6h13v12H3zM16 10l5-3v10l-5-3",
  wave: "M3 12h4l2-6 4 12 2-6h6",
  terminal: "M3 4h18v16H3zM7 9l3 3-3 3M13 15h4",
  gateway: "M4 20V9l8-5 8 5v11M9 20v-6h6v6",
  list: "M4 6h16M4 12h16M4 18h10",
  shield: "M12 3l8 4v5c0 5-3.5 8-8 9-4.5-1-8-4-8-9V7zM8.5 12l2.5 2.5 4.5-4.5",
  grid: "M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h7v7h-7z",
  person: "M12 4a4 4 0 1 0 0 8 4 4 0 0 0 0-8M4 21c1.5-4 4.5-6 8-6s6.5 2 8 6",
  key: "M8 11a4 4 0 1 0 0 8 4 4 0 0 0 0-8M11 12l9-9M17 6l3 3",
  doc: "M6 3h9l4 4v14H6zM9 11h7M9 15h7M9 7h4",
  lock: "M3 10h18v11H3zM7 10V7a5 5 0 0 1 10 0v3",
  people: "M9 5a3 3 0 1 0 0 6 3 3 0 0 0 0-6M3 20c.8-3.5 3.2-5 6-5s5.2 1.5 6 5M17 6.5a2.5 2.5 0 1 0 0 5M15 15c2.8 0 4.6 1.2 5.5 4",
  docker: "M3 10h4v3H3zM7 10h4v3H7zM11 10h4v3h-4zM7 7h4v3H7zM11 7h4v3h-4zM2 13h17c1.5 0 2.5-1 3-2 0 6-5 9-11 9-5 0-8-3-9-7z",
  python: "M12 3c-4 0-4 1.7-4 3v2h4v1H6c-2 0-3 1.5-3 4s1 4 3 4h2v-3c0-1.5 1-2.5 2.5-2.5h4c1.4 0 2.5-1 2.5-2.5V6c0-1.5-1.5-3-5-3zM12 21c4 0 4-1.7 4-3v-2h-4v-1h6c2 0 3-1.5 3-4s-1-4-3-4h-2",
  github:
    "M9 19c-4.3 1.4-4.3-2.5-6-3m12 5v-3.5c0-1 .1-1.4-.5-2 2.8-.3 5.5-1.4 5.5-6a4.6 4.6 0 0 0-1.3-3.2 4.2 4.2 0 0 0-.1-3.2s-1.1-.3-3.5 1.3a12.3 12.3 0 0 0-6.2 0C6.5 2.8 5.4 3.1 5.4 3.1a4.2 4.2 0 0 0-.1 3.2A4.6 4.6 0 0 0 4 9.5c0 4.6 2.7 5.7 5.5 6-.6.6-.6 1.2-.5 2V21",
} as const;

export type GlyphName = keyof typeof GLYPHS;

export function Glyph({ name, size = 16, stroke = 1.6 }: { name: GlyphName; size?: number; stroke?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={stroke} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d={GLYPHS[name]} />
    </svg>
  );
}
