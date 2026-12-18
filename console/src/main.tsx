import "@fontsource-variable/geist";
import "@fontsource-variable/geist-mono";
import "@fontsource/instrument-serif";
import "./styles/tokens.css";
import "./styles/base.css";
import "./styles/components.css";
import "./styles/models.css";
import "./styles/playground.css";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter } from "react-router";
import { ApiError } from "./api/client";
import { App } from "./App";
import { ToastProvider } from "./components/toast";

const queries = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 4_000,
      refetchOnWindowFocus: true,
      // Polling stops while the tab is hidden; a signed-out or refused request is not retried.
      refetchIntervalInBackground: false,
      retry: (count, error) => count < 2 && !(error instanceof ApiError && ["unauthorized", "forbidden", "not_found", "invalid", "invalid_response", "too_large"].includes(error.kind)),
    },
  },
});

const root = document.getElementById("root");
if (root === null) throw new Error("Console root element is missing.");
createRoot(root).render(
  <StrictMode>
    <QueryClientProvider client={queries}>
      <BrowserRouter>
        <ToastProvider>
          <App />
        </ToastProvider>
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>,
);
