import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type Commitment = components["schemas"]["ProviderCommitment"];
export type CommitmentValues = components["schemas"]["ProviderCommitmentValues"];

const key = (id: string) => ["provider-commitment", id];

/** useCommitment reads a provider's commitment or credit and what is used of it. */
export function useCommitment(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: key(id),
    refetchInterval: 30_000,
    queryFn: async () => unwrap(await api.GET("/providers/{id}/commitment", { params: { path: { id } } })),
  });
}

/** useSaveCommitment sets the commitment of a provider. */
export function useSaveCommitment(id: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: CommitmentValues) =>
      unwrap(await api.PUT("/providers/{id}/commitment", { params: { path: { id } }, body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: key(id) }),
  });
}

/** useRemoveCommitment removes the commitment of a provider. */
export function useRemoveCommitment(id: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async () => unwrapVoid(await api.DELETE("/providers/{id}/commitment", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: key(id) }),
  });
}
