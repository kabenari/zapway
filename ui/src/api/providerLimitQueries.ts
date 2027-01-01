import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type ProviderLimit = components["schemas"]["ProviderLimit"];
export type ProviderLimitValues = components["schemas"]["ProviderLimitValues"];
export type ProviderLimits = components["schemas"]["ProviderLimits"];

/** useProviderLimits reads the limits and their usage, which it keeps fresh. */
export function useProviderLimits(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["provider-limits", id],
    refetchInterval: 10_000,
    queryFn: async () => unwrap(await api.GET("/providers/{id}/limits", { params: { path: { id } } })),
  });
}

/** useSaveProviderLimit saves the limits of a provider, or of one credential. */
export function useSaveProviderLimit(providerId: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { credentialId?: string; body: ProviderLimitValues }) =>
      v.credentialId
        ? unwrap(
            await api.PUT("/providers/{id}/credentials/{cred_id}/limits", {
              params: { path: { id: providerId, cred_id: v.credentialId } },
              body: v.body,
            }),
          )
        : unwrap(await api.PUT("/providers/{id}/limits", { params: { path: { id: providerId } }, body: v.body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["provider-limits", providerId] }),
  });
}
