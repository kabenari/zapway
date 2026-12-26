import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type ServiceAccount = components["schemas"]["ServiceAccount"];

const ALL = 1000;

export function useServiceAccounts() {
  const api = useApi();
  return useQuery({
    queryKey: ["service-accounts"],
    queryFn: async () => unwrap(await api.GET("/service-accounts", { params: { query: { limit: ALL } } })).data,
  });
}

export function useServiceAccount(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["service-accounts", id],
    queryFn: async () => unwrap(await api.GET("/service-accounts/{id}", { params: { path: { id } } })),
  });
}

export function useCreateServiceAccount() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: { team_id: string; name: string }) => unwrap(await api.POST("/service-accounts", { body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["service-accounts"] }),
  });
}

export function useUpdateServiceAccount() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id: string; disabled: boolean }) =>
      unwrap(await api.PATCH("/service-accounts/{id}", { params: { path: { id: v.id } }, body: { disabled: v.disabled } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["service-accounts"] }),
  });
}

export function useDeleteServiceAccount() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/service-accounts/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["service-accounts"], exact: true }),
  });
}

/** useAccountKeys sits under ["keys"], so every key mutation refreshes it. */
export function useAccountKeys(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["keys", "service-account", id],
    queryFn: async () => unwrap(await api.GET("/keys", { params: { query: { service_account_id: id, limit: ALL } } })).data,
  });
}
