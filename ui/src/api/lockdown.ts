import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type TwoStepStatus = components["schemas"]["TwoStepStatus"];
export type PasswordAndCode = components["schemas"]["PasswordAndCode"];

// Every mutation here that carries a password, a code or a secret has gcTime 0,
// so nothing stays in the cache once its component is gone.

export function useAuthOptions() {
  const api = useApi();
  return useQuery({ queryKey: ["auth-options"], staleTime: 60_000, queryFn: async () => unwrap(await api.GET("/auth/options")) });
}

export function useRequestReset() {
  const api = useApi();
  return useMutation({
    gcTime: 0,
    mutationFn: async (email: string) => unwrapVoid(await api.POST("/auth/password-reset", { body: { email } })),
  });
}

export function useConfirmReset() {
  const api = useApi();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: { token: string; password: string }) =>
      unwrapVoid(await api.POST("/auth/password-reset/confirm", { body })),
  });
}

export function useTwoStep() {
  const api = useApi();
  return useQuery({ queryKey: ["two-step"], queryFn: async () => unwrap(await api.GET("/auth/two-step")) });
}

function useRefreshTwoStep() {
  const qc = useQueryClient();
  return () => {
    void qc.invalidateQueries({ queryKey: ["two-step"] });
  };
}

export function useStartTwoStep() {
  const api = useApi();
  return useMutation({
    gcTime: 0,
    mutationFn: async (password: string) => unwrap(await api.POST("/auth/two-step/setup", { body: { password } })),
  });
}

/** useConfirmTwoStep turns two-step login on; the caller shows the codes and then calls done. */
export function useConfirmTwoStep() {
  const api = useApi();
  const refresh = useRefreshTwoStep();
  return useMutation({
    gcTime: 0,
    mutationFn: async (code: string) => unwrap(await api.POST("/auth/two-step/confirm", { body: { code } })),
    onSuccess: refresh,
  });
}

export function useNewRecoveryCodes() {
  const api = useApi();
  const refresh = useRefreshTwoStep();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: PasswordAndCode) => unwrap(await api.POST("/auth/two-step/recovery-codes", { body })),
    onSuccess: refresh,
  });
}

export function useDisableTwoStep() {
  const api = useApi();
  const refresh = useRefreshTwoStep();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: PasswordAndCode) => unwrapVoid(await api.POST("/auth/two-step/disable", { body })),
    onSuccess: refresh,
  });
}

export function useResetUserTwoStep() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) =>
      unwrapVoid(await api.DELETE("/users/{id}/two-step", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["users"] }),
  });
}

export function useSignInSettings() {
  const api = useApi();
  return useQuery({ queryKey: ["sign-in"], queryFn: async () => unwrap(await api.GET("/security/sign-in")) });
}

export function usePutSignInSettings() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (require_two_step: boolean) =>
      unwrap(await api.PUT("/security/sign-in", { body: { require_two_step } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["sign-in"] }),
  });
}

export function useKeySources(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["key-sources", id],
    queryFn: async () => unwrap(await api.GET("/keys/{id}/allowed-sources", { params: { path: { id } } })),
  });
}

export function usePutKeySources(id: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (sources: string[]) =>
      unwrap(await api.PUT("/keys/{id}/allowed-sources", { params: { path: { id } }, body: { sources } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["key-sources", id] }),
  });
}
