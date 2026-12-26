import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";
import type { Period } from "./wi24Queries";

export type SharedBudget = components["schemas"]["SharedBudget"];
export type SharedBudgetCreate = components["schemas"]["SharedBudgetCreate"];

const ALL = 1000;

export function useSharedBudgets() {
  const api = useApi();
  return useQuery({
    queryKey: ["shared-budgets"],
    queryFn: async () => unwrap(await api.GET("/shared-budgets", { params: { query: { limit: ALL } } })).data,
  });
}

export function useCreateSharedBudget() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: SharedBudgetCreate) => unwrap(await api.POST("/shared-budgets", { body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["shared-budgets"] }),
  });
}

/** useSaveSharedBudget sets the changed periods; a null limit removes one. */
export function useSaveSharedBudget(id: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (changes: { period: Period; limit: number | null }[]) => {
      // Sets go first: the server refuses to remove the last period.
      for (const { period, limit } of [...changes].sort((a, b) => Number(a.limit === null) - Number(b.limit === null))) {
        const params = { path: { id, period } };
        if (limit === null) unwrapVoid(await api.DELETE("/shared-budgets/{id}/{period}", { params }));
        else unwrap(await api.PUT("/shared-budgets/{id}/{period}", { params, body: { limit_usd: limit } }));
      }
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ["shared-budgets"] }),
  });
}

export function useDeleteSharedBudget() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/shared-budgets/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["shared-budgets"] }),
  });
}
