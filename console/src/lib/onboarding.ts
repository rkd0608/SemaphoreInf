import { INSTALL_COMMAND } from "./marketing";

/** What a new organization serves first. It only chooses the starter `sema-app init` writes. */
export type StarterId = "voice" | "llm" | "other";

export interface Starter {
  readonly id: StarterId;
  readonly title: string;
  readonly detail: string;
  /** The `sema-app init --template` value. */
  readonly template: "echo" | "llm";
}

export const STARTERS: readonly Starter[] = [
  { id: "voice", title: "Voice", detail: "Full-duplex speech over WebSocket", template: "echo" },
  { id: "llm", title: "Language model", detail: "Streaming text on a GPU", template: "llm" },
  { id: "other", title: "Something else", detail: "World models or any session app", template: "echo" },
];

const KEY = "semafore.starter.";

export function starterById(id: string | null | undefined): Starter {
  return STARTERS.find((s) => s.id === id) ?? STARTERS[0]!;
}

/** Remembers the choice in this browser so the dashboard's first-run steps match it. */
export function rememberStarter(orgId: string, id: StarterId, storage: Pick<Storage, "setItem"> = window.localStorage): void {
  try {
    storage.setItem(KEY + orgId, id);
  } catch {
    // Private windows may refuse storage; the default starter still works.
  }
}

export function recalledStarter(orgId: string, storage: Pick<Storage, "getItem"> = window.localStorage): Starter {
  try {
    return starterById(storage.getItem(KEY + orgId));
  } catch {
    return starterById(null);
  }
}

export interface FirstRunStep {
  readonly title: string;
  readonly command?: string;
  readonly detail: string;
}

/** The terminal steps from install to a live session, in order. */
export function firstRunSteps(starter: Starter): FirstRunStep[] {
  const init = starter.template === "echo" ? "sema-app init my-app && cd my-app" : `sema-app init --template ${starter.template} my-app && cd my-app`;
  return [
    { title: "Install the CLI", command: INSTALL_COMMAND, detail: "macOS or Linux. It checks the download before installing." },
    { title: "Sign in", command: "sema-app auth login", detail: "Approve the code in this console. No keys to copy." },
    { title: "Create your app", command: init, detail: starter.template === "llm" ? "A vLLM server streaming over HTTP, on one L40S." : "A WebSocket echo server that runs on CPU." },
    { title: "Deploy", command: "sema-app deploy", detail: "Builds, uploads and rolls out. Your app appears in Apps." },
    { title: "Open a live session", detail: "Use the app's Test tab to talk to it from this browser." },
  ];
}
