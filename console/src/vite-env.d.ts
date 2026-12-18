/// <reference types="vite/client" />
interface ImportMetaEnv {
  readonly VITE_SEMA_DEMO?: string;
  /** The gateway origin for the test page in local development; hosted, the console's own origin. */
  readonly VITE_SEMA_GATEWAY_URL?: string;
  /** "1" turns on the realtime catalog, playground and test mode (Plan 39 R5); off by default. */
  readonly VITE_SEMA_REALTIME_CONSOLE?: string;
  /** A same-origin path the funnel events are beaconed to; unset sends none. */
  readonly VITE_SEMA_FUNNEL_URL?: string;
}
