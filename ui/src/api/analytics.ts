import { queryOptions, useQuery } from "@tanstack/react-query";
import type { ApiClient } from "./client";
import { toApiError } from "./client";
import { useApi } from "./queries";
import type { components, operations } from "./schema";

export type UsageReport = components["schemas"]["UsageReport"];
export type UsageStats = components["schemas"]["UsageStats"];
export type BudgetStatus = components["schemas"]["BudgetStatus"];
export type UsageParams = NonNullable<operations["getUsageAnalytics"]["parameters"]["query"]>;

const usageQuery = (api: ApiClient, params: UsageParams, keyId?: string) =>
  queryOptions({
    queryKey: ["analytics", "usage", params, keyId ?? ""],
    queryFn: async (): Promise<UsageReport> => {
      const r = keyId
        ? await api.GET("/keys/{id}/usage", { params: { path: { id: keyId }, query: params } })
        : await api.GET("/analytics/usage", { params: { query: params } });
      if (!r.response.ok || r.data === undefined) throw toApiError(r.error, r.response);
      return r.data;
    },
  });

/** useUsage is the organisation's usage report, or one key's. */
export const useUsage = (params: UsageParams, keyId?: string) => useQuery(usageQuery(useApi(), params, keyId));

export function useBudgetStatus() {
  const api = useApi();
  return useQuery({
    queryKey: ["analytics", "budgets"],
    queryFn: async () => {
      const r = await api.GET("/analytics/budgets");
      if (!r.response.ok || r.data === undefined) throw toApiError(r.error, r.response);
      return r.data.data;
    },
  });
}

/** csvHref is the download link for the groups of params. The session cookie authenticates it. */
export function csvHref(params: UsageParams): string {
  const q = new URLSearchParams();
  for (const k of ["from", "to", "group_by", "tag_key"] as const) {
    const v = params[k];
    if (v) q.set(k, v);
  }
  for (const f of params.filter ?? []) q.append("filter", f);
  return `/api/v1/analytics/usage.csv?${q.toString()}`;
}

/** LIVE_LIMIT is how many of the newest requests the live map reads. */
export const LIVE_LIMIT = 200;

/**
 * useLiveRequests polls the newest requests. now is the server's clock at the
 * answer, so ages do not depend on the browser's.
 */
export function useLiveRequests() {
  const api = useApi();
  return useQuery({
    queryKey: ["analytics", "live"],
    queryFn: async () => {
      const r = await api.GET("/analytics/requests", { params: { query: { limit: LIVE_LIMIT } } });
      if (!r.response.ok || r.data === undefined) throw toApiError(r.error, r.response);
      const date = Date.parse(r.response.headers.get("Date") ?? "");
      return { rows: r.data.data, now: Number.isNaN(date) ? Date.now() : date };
    },
    refetchInterval: 3000,
    retry: false,
  });
}
