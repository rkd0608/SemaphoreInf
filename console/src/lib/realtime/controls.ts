// Playground controls generated from a model's control schema (semafore-realtime controls.py):
// initial values, which controls show, and the session preset a playground secret carries.
import type { Control, ControlSchema } from "../../api/realtimeSchemas";

export type ControlValues = Readonly<Record<string, unknown>>;

export function initialValues(schema: ControlSchema | null | undefined): ControlValues {
  // No prototype: a control id such as "__proto__" stays an ordinary key.
  const out: Record<string, unknown> = Object.create(null) as Record<string, unknown>;
  for (const c of schema?.controls ?? []) out[c.id] = c.default ?? (c.type === "toggle" ? false : c.type === "text" ? "" : null);
  return out;
}

/** A control shows when every visible_when condition matches the current values. */
export function visible(control: Control, values: ControlValues): boolean {
  if (control.visible_when === undefined) return true;
  return Object.entries(control.visible_when).every(([id, want]) => values[id] === want);
}

/** A control can change now: never-editable ones are fixed, and a live session locks the rest. */
export function editable(control: Control, live: boolean): boolean {
  if (control.editable === "never") return false;
  return !live;
}

/** Writes value at a dotted path, returning a new object. */
function setPath(target: Readonly<Record<string, unknown>>, path: readonly string[], value: unknown): Record<string, unknown> {
  const [head, ...rest] = path;
  if (head === undefined) return { ...target };
  if (rest.length === 0) return { ...target, [head]: value };
  const child = target[head];
  const base = typeof child === "object" && child !== null && !Array.isArray(child) ? (child as Record<string, unknown>) : {};
  return { ...target, [head]: setPath(base, rest, value) };
}

const BLOCKED = new Set(["__proto__", "prototype", "constructor"]);

/**
 * The session preset for the playground secret: each visible control's value written at its
 * path (without the leading "session."). Unset values are left to the model's defaults.
 */
export function buildPreset(schema: ControlSchema | null | undefined, values: ControlValues): Record<string, unknown> {
  let preset: Record<string, unknown> = {};
  for (const c of schema?.controls ?? []) {
    if (!visible(c, values) || c.editable === "never") continue;
    const parts = c.path.replace(/^session\./, "").split(".");
    if (parts.some((p) => p === "" || BLOCKED.has(p)) || parts[0] === "model") continue;
    let value = values[c.id];
    if (c.type === "toggle") value = value ? (c.on_value ?? true) : (c.off_value ?? null);
    if (c.path.endsWith("turn_detection.type") && value === null) {
      // Manual turns are turn_detection: null, not a type of null; only when the model offers them.
      if (c.options.some((o) => o.value === null)) preset = setPath(preset, parts.slice(0, -1), null);
      continue;
    }
    if (value === null || value === undefined || (c.type === "text" && value === "")) continue;
    preset = setPath(preset, parts, value);
  }
  return preset;
}

/** Push-to-talk works when the model allows manual turns (commit_turn) and is not full duplex. */
export function supportsPushToTalk(schema: ControlSchema | null | undefined): boolean {
  return schema?.mode !== "duplex" && (schema?.actions ?? []).includes("commit_turn");
}

export function supportsText(schema: ControlSchema | null | undefined): boolean {
  return (schema?.actions ?? []).includes("send_text");
}

const FEATURE_NAMES: Readonly<Record<string, string>> = {
  tools: "tools",
  cancel_response: "response.cancel",
  send_text: "text input",
  truncate_on_interrupt: "audio truncation",
  commit_turn: "push to talk",
};

/** What the model does not support, named rather than silently hidden. */
export function unsupported(schema: ControlSchema | null | undefined): string[] {
  const actions = new Set(schema?.actions ?? []);
  const out: string[] = [];
  if (!schema?.tools) out.push(FEATURE_NAMES.tools as string);
  for (const id of ["cancel_response", "send_text", "truncate_on_interrupt"]) if (!actions.has(id)) out.push(FEATURE_NAMES[id] as string);
  if (schema?.mode === "duplex") out.push("turn detection (the model decides when to speak)");
  return out;
}
