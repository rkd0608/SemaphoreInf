// Demo mode's stand-in for a realtime connection: replays the scripted conversation in
// realtime.ts on timers, so the playground's states, meter and transcript can be reviewed
// without a gateway. Never used outside demo mode.
import type { Connection, Handlers } from "../../lib/realtime/transport";
import { RT_SCRIPT } from "./realtime";

export function demoConnection(handlers: Handlers, maxSessionSeconds: number): Connection {
  const timers: ReturnType<typeof setTimeout>[] = [];
  let open = true;
  const end = (code: number, reason: string) => {
    if (!open) return;
    open = false;
    timers.forEach(clearTimeout);
    handlers.onClose(code, reason);
  };
  for (const [delay, event] of RT_SCRIPT) timers.push(setTimeout(() => open && handlers.onEvent(event), delay));
  const goingAwayAt = Math.max(0, maxSessionSeconds - 60) * 1000;
  timers.push(setTimeout(() => open && handlers.onEvent({ type: "semafore.session.going_away", reason: "max_duration", time_left_ms: 60_000 }), goingAwayAt));
  timers.push(setTimeout(() => end(1008, "max_duration"), maxSessionSeconds * 1000));
  return {
    transport: "webrtc",
    send: (event) => {
      if (open && event.type === "conversation.item.create") {
        timers.push(setTimeout(() => handlers.onEvent({ type: "response.output_audio_transcript.delta", response_id: "rt", delta: "(demo) I heard you." }), 300));
        timers.push(setTimeout(() => handlers.onEvent({ type: "response.done", response: { id: "rt", status: "completed" } }), 600));
        timers.push(setTimeout(() => handlers.onEvent({ type: "semafore.latency", response_id: "rt", first_audio_ms: 377, turn_ms: 600 }), 610));
      }
    },
    setMicLive: () => undefined,
    rttMs: async () => 38,
    recordStream: null,
    close: () => end(1000, "closed"),
  };
}
