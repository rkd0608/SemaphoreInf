/// <reference types="vite/client" />
interface ImportMetaEnv {
  readonly VITE_SEMA_DEMO?: string;
  /** The gateway origin for the test page in local development; hosted, the console's own origin. */
  readonly VITE_SEMA_GATEWAY_URL?: string;
}
