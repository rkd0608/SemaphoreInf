// "Get code" for a realtime model (Plan 39 §9a, ADR-151 §4): the settings the person just used,
// pinned to the dated revision so an alias move never changes what their code talks to. The key
// always comes from the environment; no secret is ever written into a snippet.
import { PUBLIC_API_ORIGIN } from "../modelapi";

export type CodeLanguage = "server" | "browser" | "python";

export interface CodeInput {
  /** owner/name@YYYY-MM-DD, or an app name for a dedicated copy. */
  readonly model: string;
  /** The alias the pinned ref belongs to, for the explaining comment; null for app names. */
  readonly alias: string | null;
  readonly preset: Readonly<Record<string, unknown>>;
  /** Test mode: the key is a svc_test_ key and the snippet says so. */
  readonly test?: boolean;
  readonly origin?: string;
}

const indent = (text: string, by: string): string => text.split("\n").join(`\n${by}`);

function sessionBody(input: CodeInput): string {
  return JSON.stringify({ session: { type: "realtime", model: input.model, ...input.preset } }, null, 2);
}

function pinComment(input: CodeInput, mark: string): string {
  if (input.alias === null) return `${mark} "${input.model}" is your own app: only your organization's keys resolve it.`;
  return `${mark} Pinned to the dated revision. "${input.alias}" alone follows the alias, which may move to a newer engine.`;
}

export function realtimeSnippet(language: CodeLanguage, input: CodeInput): string {
  const origin = input.origin ?? PUBLIC_API_ORIGIN;
  const keyVar = input.test ? "SEMAFORE_TEST_KEY" : "SEMAFORE_API_KEY";
  const model = encodeURIComponent(input.model).replace(/%2F/g, "/").replace(/%40/g, "@");
  switch (language) {
    case "server":
      return [
        "// Your server: mint a one-use client secret (never send the API key to a browser).",
        pinComment(input, "//"),
        `const response = await fetch("${origin}/v1/realtime/client_secrets", {`,
        '  method: "POST",',
        "  headers: {",
        `    Authorization: \`Bearer \${process.env.${keyVar}}\`,`,
        '    "Content-Type": "application/json",',
        "  },",
        `  body: JSON.stringify(${indent(sessionBody(input), "  ")}),`,
        "});",
        "if (!response.ok) throw new Error(await response.text());",
        "const { value } = await response.json(); // sg_…, give this to the browser",
      ].join("\n");
    case "browser":
      return [
        "// The browser: WebRTC with the client secret from your server.",
        "const pc = new RTCPeerConnection();",
        "const audio = new Audio();",
        "audio.autoplay = true;",
        "pc.ontrack = (e) => (audio.srcObject = e.streams[0]);",
        "const mic = await navigator.mediaDevices.getUserMedia({ audio: true });",
        "pc.addTrack(mic.getTracks()[0], mic);",
        'const events = pc.createDataChannel("oai-events");',
        'events.onmessage = (e) => console.log(JSON.parse(e.data)); // semafore.latency, transcripts, …',
        "await pc.setLocalDescription(await pc.createOffer());",
        `const answer = await fetch("${origin}/v1/realtime/calls?model=${model}", {`,
        '  method: "POST",',
        '  headers: { Authorization: `Bearer ${clientSecret}`, "Content-Type": "application/sdp" },',
        "  body: pc.localDescription.sdp,",
        "});",
        'await pc.setRemoteDescription({ type: "answer", sdp: await answer.text() });',
      ].join("\n");
    case "python":
      return [
        "# A server-side session over WebSocket (pip install websockets).",
        pinComment(input, "#"),
        "import asyncio, json, os",
        "import websockets",
        "",
        "async def main():",
        `    url = "${origin.replace(/^http/, "ws")}/v1/realtime?model=${model}"`,
        `    headers = {"Authorization": f"Bearer {os.environ['${keyVar}']}"}`,
        "    async with websockets.connect(url, additional_headers=headers) as ws:",
        // JSON's true/false/null are not Python literals, so the preset is parsed, not pasted.
        `        session = json.loads(${pyString(JSON.stringify(input.preset))})`,
        '        await ws.send(json.dumps({"type": "session.update", "session": session}))',
        "        async for message in ws:",
        "            event = json.loads(message)",
        '            print(event["type"])',
        "",
        "asyncio.run(main())",
      ].join("\n");
  }
}

/** A single-quoted Python string literal. */
export function pyString(text: string): string {
  return `'${text.replace(/\\/g, "\\\\").replace(/'/g, "\\'").replace(/\n/g, "\\n")}'`;
}

export const CODE_LANGUAGES: readonly { id: CodeLanguage; label: string }[] = [
  { id: "server", label: "Server (Node)" },
  { id: "browser", label: "Browser (WebRTC)" },
  { id: "python", label: "Python" },
];
