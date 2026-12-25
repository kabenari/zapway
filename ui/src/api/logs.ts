import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type LogEntry = components["schemas"]["LogEntry"];
export type LogDetail = components["schemas"]["LogDetail"];

/** LogFilter is what the Logs page narrows by; empty strings do not filter. */
export interface LogFilter {
  trace_id: string;
  model: string;
  outcome: string;
}

export function useLogs(filter: LogFilter) {
  const api = useApi();
  const query = Object.fromEntries(Object.entries(filter).filter(([, v]) => v !== ""));
  return useInfiniteQuery({
    queryKey: ["logs", query],
    initialPageParam: "",
    queryFn: async ({ pageParam }) =>
      unwrap(await api.GET("/logs", { params: { query: { ...query, ...(pageParam ? { after: pageParam } : {}) } } })),
    getNextPageParam: (last) => last.next_after ?? undefined,
  });
}

export function useLog(traceId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["log", traceId],
    // Bodies are not kept in the browser cache once the dialog closes.
    gcTime: 0,
    queryFn: async () => unwrap(await api.GET("/logs/{trace_id}", { params: { path: { trace_id: traceId } } })),
  });
}
