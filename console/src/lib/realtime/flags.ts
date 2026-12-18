// The realtime console (Plan 39 R5) ships off by default, because main deploys to stage. It is
// on only in a build made with VITE_SEMA_REALTIME_CONSOLE=1 (and in the demo when that is set).

export function realtimeConsoleEnabled(env: { readonly VITE_SEMA_REALTIME_CONSOLE?: string }): boolean {
  return env.VITE_SEMA_REALTIME_CONSOLE === "1";
}

export const REALTIME_CONSOLE = realtimeConsoleEnabled(import.meta.env);
