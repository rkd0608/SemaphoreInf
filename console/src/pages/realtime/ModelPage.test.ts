// Server-rendered checks of the model page's states: licence gating, anonymous visitors, the
// cold-model start card and the paused free playground. Data comes from the demo fixtures,
// parsed through the same schemas the hooks use.
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { createElement as h } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter, Route, Routes } from "react-router";
import { describe, expect, it } from "vitest";
import { rtDetail } from "../../api/mock/realtime";
import { realtimeBilling, realtimeDetail } from "../../api/realtimeSchemas";
import { ModelPage } from "./ModelPage";

const ORG = "org_fixture";
const MICROS = 1_000_000;

function render(id: string, opts: { orgId: string | null; tab?: string; billing?: Record<string, unknown> }): string {
  const [owner, name] = id.split("/") as [string, string];
  const queries = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } });
  queries.setQueryData(["rt-model", owner, name], realtimeDetail.parse(rtDetail(id)));
  if (opts.orgId !== null) {
    queries.setQueryData(["rt-billing", opts.orgId], realtimeBilling.parse({ balance_micros: 18 * MICROS, held_micros: 0, regime: "paying", floor_micros: -25 * MICROS, ...opts.billing }));
  }
  const base = opts.orgId === null ? "/explore" : `/${opts.orgId}/catalog`;
  const path = `${base}/${id}${opts.tab ? `/${opts.tab}` : ""}`;
  const html = renderToStaticMarkup(
    h(QueryClientProvider, { client: queries }, h(MemoryRouter, { initialEntries: [path] }, h(Routes, null, h(Route, { path: `${base}/:owner/:name/:tab?`, element: h(ModelPage, { orgId: opts.orgId, catalogBase: base }) })))),
  );
  queries.clear();
  return html;
}

describe("model page", () => {
  it("offers Get code and a live key for a commercial model on a paying account", () => {
    const html = render("qwen/qwen3-omni", { orgId: ORG });
    expect(html).toContain("Create API key");
    expect(html).toContain("Listen first");
    expect(html).not.toContain("API not available");
  });

  it("keeps a non-commercial model playground-only and names the refusal", () => {
    const html = render("nvidia/personaplex-7b", { orgId: ORG });
    expect(html).toContain("API not available");
    expect(html).toContain("model_not_licensed_for_api");
    expect(html).not.toContain("Create API key");
  });

  it("asks an anonymous visitor to sign up instead of talking", () => {
    const html = render("qwen/qwen3-omni", { orgId: null });
    expect(html).toContain("Sign up to talk · $5 free");
    expect(html).toContain("/signup?return=%2Fgo%2Fmodels%2Fqwen%2Fqwen3-omni");
    expect(html).not.toContain("Create API key");
  });

  it("shows the start card before a cold model's playground", () => {
    const html = render("qwen/qwen2.5-omni-7b", { orgId: ORG, tab: "playground" });
    expect(html).toContain('data-testid="cold"');
    expect(html).toContain("Start it for me");
  });

  it("shows the paused free playground to a strict account when the kill switch is on", () => {
    const html = render("qwen/qwen3-omni", { orgId: ORG, tab: "playground", billing: { regime: "strict", free_playground: { open: false, reopens_at: "2026-12-18T00:00:00Z" } } });
    expect(html).toContain('data-testid="paused"');
    expect(html).toContain("Reopens at 00:00 UTC");
  });

  it("holds back live keys until a strict account adds credit", () => {
    const html = render("qwen/qwen3-omni", { orgId: ORG, tab: "api", billing: { regime: "strict" } });
    expect(html).toContain("Add credit to create a live API key");
    expect(html).toContain("Use a free test key");
  });
});
