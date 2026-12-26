import { useInfiniteQuery } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type AuditEvent = components["schemas"]["AuditEvent"];

/** AuditFilter is what the Audit page narrows by; empty strings do not filter. */
export interface AuditFilter {
  action: string;
  resource_id: string;
}

export function useAuditEvents(filter: AuditFilter) {
  const api = useApi();
  const query = Object.fromEntries(Object.entries(filter).filter(([, v]) => v !== ""));
  return useInfiniteQuery({
    queryKey: ["audit", query],
    initialPageParam: "",
    queryFn: async ({ pageParam }) =>
      unwrap(await api.GET("/audit", { params: { query: { ...query, ...(pageParam ? { after: pageParam } : {}) } } })),
    getNextPageParam: (last) => last.next_after ?? undefined,
  });
}
