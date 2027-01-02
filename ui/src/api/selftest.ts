import { useMutation } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";

export function useSelfTest() {
  const api = useApi();
  return useMutation({ mutationFn: async () => unwrap(await api.POST("/security/self-test")) });
}

export function usePromptEstimate() {
  const api = useApi();
  return useMutation({
    mutationFn: async (query: { key_id: string; model: string }) =>
      unwrap(await api.GET("/security/self-test/prompts", { params: { query } })),
  });
}

export function usePromptTest() {
  const api = useApi();
  return useMutation({
    mutationFn: async (body: { key_id: string; model: string; accept_cost_usd: number }) =>
      unwrap(await api.POST("/security/self-test/prompts", { body })),
  });
}
