// Reads and writes for the Model APIs pages: the catalog, the organization's credit and charges,
// card top-ups and the monthly limit, and the playground's streamed speech request.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback } from "react";
import { collectPages } from "./pages";
import { seg } from "./client";
import { client } from "./runtime";
import * as s from "./schemas";

const base = (org: string): string => `/v1/orgs/${seg(org)}`;
const BILLING_MS = 15_000;

export const useModels = (org: string) =>
  useQuery({ queryKey: ["models", org], staleTime: 60_000, queryFn: ({ signal }) => client.get(`${base(org)}/models`, s.modelCatalog, signal) });

export const useModel = (org: string, id: string) =>
  useQuery({ queryKey: ["model", org, id], staleTime: 60_000, queryFn: ({ signal }) => client.get(`${base(org)}/models/${seg(id)}`, s.modelEntry, signal) });

export const useBilling = (org: string) =>
  useQuery({ queryKey: ["billing", org], refetchInterval: BILLING_MS, queryFn: ({ signal }) => client.get(`${base(org)}/billing`, s.billingAccount, signal) });

export const useCharges = (org: string) =>
  useQuery({
    queryKey: ["charges", org],
    refetchInterval: BILLING_MS,
    queryFn: async ({ signal }) => ({charges:await collectPages(client,`${base(org)}/billing/charges`,s.billingCharges,p=>p.charges,p=>p.next_cursor,signal)}),
  });

/** Starts a card top-up. The caller sends the browser to the returned Stripe Checkout page. */
export function useCheckout(org: string) {
  return useMutation({
    mutationFn: (amountMicros: number) =>
      client.send("POST", `${base(org)}/billing/checkout`, s.checkoutSession, { body: { amount_micros: amountMicros }, idempotencyKey: crypto.randomUUID() }),
  });
}

/** Sets the monthly spending limit, or removes it with null. */
export function useSetLimit(org: string) {
  const queries = useQueryClient();
  return useMutation({
    mutationFn: (limitMicros: number | null) => client.send("PUT", `${base(org)}/billing/limit`, s.billingAccount, { body: { monthly_limit_micros: limitMicros } }),
    onSuccess: (account) => queries.setQueryData(["billing", org], account),
    onSettled: () => void queries.invalidateQueries({ queryKey: ["audit", org] }),
  });
}

export interface SpeechRequest {
  readonly input: string;
  readonly voice: string;
  readonly language?: string;
}

/**
 * The console playground's request: signed in with the browser session and charged to the
 * organization's credit like an API call. Returns the open audio stream (WAV header, then PCM).
 */
export const requestSpeech = (org: string, model: string, body: SpeechRequest, signal: AbortSignal): Promise<Response> =>
  client.sendForStream(`${base(org)}/models/${seg(model)}/speech`, body, signal);

/** After a playground request, the balance and the charges table have changed. */
export function useRefreshBilling(org: string): () => void {
  const queries = useQueryClient();
  return useCallback(() => {
    void queries.invalidateQueries({ queryKey: ["billing", org] });
    void queries.invalidateQueries({ queryKey: ["charges", org] });
  }, [queries, org]);
}
