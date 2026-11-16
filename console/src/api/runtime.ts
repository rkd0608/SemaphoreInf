import { createClient, type Client } from "./client";

/** Demo mode swaps the network for in-browser fixtures. The fixture code is loaded only then. */
export const isDemo = import.meta.env.VITE_SEMA_DEMO === "1";

export const client: Client = isDemo
  ? createClient((await import("./mock/transport")).createDemoTransport())
  : createClient();
