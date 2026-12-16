import { createElement as h } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Outlet, Route, Routes } from "react-router";
import { describe, expect, it } from "vitest";
import { ModelFeatureGate } from "./ModelFeatureGate";
import { useOrg } from "./Shell";

const org = { id: "org_fixture", name: "Fixture", role: "owner", state: "active" } as const;
function Child() { return h("p", null, `child-org:${useOrg().org.id}`); }
describe("deployed model capability gate", () => {
  for (const enabled of [false, true]) {
    it(enabled ? "preserves org context for enabled child routes" : "explains disabled state before rendering child routes", () => {
      const queries = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      queries.setQueryData(["capabilities", org.id], { model_apis: enabled });
      const html = renderToStaticMarkup(h(QueryClientProvider, { client: queries },
        h(MemoryRouter, null, h(Routes, null,
          h(Route, { element: h(Outlet, { context: { org } }) },
            h(Route, { element: h(ModelFeatureGate) }, h(Route, { path: "/", element: h(Child) })))))));
      queries.clear();
      expect(html.includes("child-org:org_fixture")).toBe(enabled);
      expect(html.includes("Model APIs are not available here")).toBe(!enabled);
    });
  }
});
