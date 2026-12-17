// Package realtime holds the contract of the /v1/realtime front door (ADR-151): model
// references, the typed errors the routes answer with, and the two interfaces the gateway
// depends on — Resolver (catalog and app resolution, ADR-152) and SessionBilling (per-second
// session billing, ADR-151 §11) — plus the claims and control messages sent to the in-container
// protocol adapter (§9).
//
// The package has no dependency on the gateway, the directory or a database, so the catalog
// (R4-catalog) and billing (R4-billing) implementations build against it in parallel with the
// gateway (R3). Keep it small and stable: a change to an exported type here is a change to
// three sessions' work.
//
// Nothing here reads or writes a realtime frame. The gateway stays payload-blind (ADR-056).
package realtime
