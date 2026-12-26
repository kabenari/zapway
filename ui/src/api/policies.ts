import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components, operations } from "./schema";

export type LimitPolicy = components["schemas"]["LimitPolicy"];
export type LimitPolicyWrite = components["schemas"]["LimitPolicyWrite"];
export type PolicyRequest = components["schemas"]["PolicyRequest"];
export type KeyLimitsView = components["schemas"]["KeyLimitsView"];
export type RecentRequest = components["schemas"]["RecentRequest"];
export type RecentParams = NonNullable<operations["listRecentRequests"]["parameters"]["query"]>;

export function useLimitPolicies() {
  const api = useApi();
  return useQuery({
    queryKey: ["limit-policies"],
    queryFn: async () => unwrap(await api.GET("/limit-policies", { params: { query: { limit: 1000 } } })).data,
  });
}

/** useSavePolicy creates a policy, or replaces the one with id. */
export function useSavePolicy(id?: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: LimitPolicyWrite) =>
      id
        ? unwrap(await api.PUT("/limit-policies/{id}", { params: { path: { id } }, body }))
        : unwrap(await api.POST("/limit-policies", { body })),
    // A policy write changes the keys on it, and may create or rename its pot.
    onSuccess: () => qc.invalidateQueries(),
  });
}

export function useDeletePolicy() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/limit-policies/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["limit-policies"] }),
  });
}

export function useKeyLimits(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["keys", id, "limits"],
    queryFn: async () => unwrap(await api.GET("/keys/{id}/limits", { params: { path: { id } } })),
  });
}

export function useKey(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["keys", id, "key"],
    queryFn: async () => unwrap(await api.GET("/keys/{id}", { params: { path: { id } } })),
  });
}

/** usePendingRequests lists the organisation's undecided requests (admins). */
export function usePendingRequests() {
  const api = useApi();
  return useQuery({
    queryKey: ["policy-requests"],
    queryFn: async () => unwrap(await api.GET("/policy-requests", { params: { query: { status: "pending" } } })).data,
  });
}

export function useKeyRequests(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["keys", id, "policy-requests"],
    queryFn: async () => unwrap(await api.GET("/keys/{id}/policy-requests", { params: { path: { id } } })).data,
  });
}

export function useAskPolicy(keyId: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: components["schemas"]["PolicyRequestCreate"]) =>
      unwrap(await api.POST("/keys/{id}/policy-requests", { params: { path: { id: keyId } }, body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["keys", keyId, "policy-requests"] }),
  });
}

export function useDecideRequest() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ r, approve }: { r: PolicyRequest; approve: boolean }) => {
      const params = { path: { id: r.key_id, request_id: r.id } };
      return approve
        ? unwrap(await api.POST("/keys/{id}/policy-requests/{request_id}/approve", { params, body: {} }))
        : unwrap(await api.POST("/keys/{id}/policy-requests/{request_id}/reject", { params, body: {} }));
    },
    onSettled: () => qc.invalidateQueries(),
  });
}

/** useRecentRequests reads one key's newest requests, or the organisation's. */
export function useRecentRequests(params: RecentParams, keyId?: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["analytics", "requests", keyId ?? "", params],
    queryFn: async () =>
      keyId
        ? unwrap(await api.GET("/keys/{id}/requests", { params: { path: { id: keyId }, query: params } })).data
        : unwrap(await api.GET("/analytics/requests", { params: { query: params } })).data,
  });
}
