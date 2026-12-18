import { createClient, type Client, type Transport } from "./client";

/** Demo mode swaps the network for in-browser fixtures. The fixture code is loaded only then. */
export const isDemo = import.meta.env.VITE_SEMA_DEMO === "1";

/** The fetch the client uses: the demo stand-in, or the network. */
export const transport: Transport = isDemo ? (await import("./mock/transport")).createDemoTransport() : (url, init) => fetch(url, init);

export const client: Client = createClient(transport);
