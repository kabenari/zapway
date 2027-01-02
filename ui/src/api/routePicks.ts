import { useQuery } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type RoutePick = components["schemas"]["RoutePick"];
export type RoutePickSummary = components["schemas"]["RoutePickSummary"];

/** How often the picture asks for newer picks. */
export const PICK_POLL_MS = 10_000;

export function useNewestPicks() {
  const api = useApi();
  return useQuery({
    queryKey: ["route-picks"],
    refetchInterval: PICK_POLL_MS,
    queryFn: async () => unwrap(await api.GET("/request-types/picks", { params: { query: { limit: 5 } } })).data,
  });
}

export function useRoutePickSummary(configId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["route-pick-summary", configId],
    queryFn: async () => unwrap(await api.GET("/request-types/picks/summary", { params: { query: { config_id: configId } } })),
  });
}
