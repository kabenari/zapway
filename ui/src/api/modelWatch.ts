import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type ModelProblem = components["schemas"]["ModelWatch"]["problems"][number];

export function useModelWatch() {
  const api = useApi();
  return useQuery({ queryKey: ["model-watch"], queryFn: async () => unwrap(await api.GET("/model-watch")) });
}

/** useAllowModelFeed allows or stops the public retirement feed. */
export function useAllowModelFeed() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (enabled: boolean) => unwrap(await api.PUT("/model-watch/feed", { body: { enabled } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["model-watch"] }),
  });
}
