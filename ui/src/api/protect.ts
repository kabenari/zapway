import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type ProtectMode = components["schemas"]["ProtectionStatus"]["mode"];

/** useProtection is the auto-protect and emergency-stop state; admins and viewers only. */
export function useProtection(enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: ["protection"],
    enabled,
    // A stop or a pause made elsewhere shows up without a reload.
    refetchInterval: 30_000,
    queryFn: async () => unwrap(await api.GET("/protection")),
  });
}

function useRefresh() {
  const qc = useQueryClient();
  return () => {
    void qc.invalidateQueries({ queryKey: ["protection"] });
    void qc.invalidateQueries({ queryKey: ["key-protection"] });
  };
}

export function usePutProtection() {
  const api = useApi();
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (mode: ProtectMode) => unwrap(await api.PUT("/protection", { body: { mode } })),
    onSuccess: refresh,
  });
}

/** useSwitchTraffic stops all model traffic, or lets it through again. */
export function useSwitchTraffic() {
  const api = useApi();
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (to: "STOP" | "START") =>
      unwrap(await api.POST(to === "STOP" ? "/traffic/stop" : "/traffic/start", { body: { confirm: to } })),
    onSuccess: refresh,
  });
}

export function useKeyProtection(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["key-protection", id],
    queryFn: async () => unwrap(await api.GET("/keys/{id}/protection", { params: { path: { id } } })),
  });
}

export function useResumeKey() {
  const api = useApi();
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (id: string) => unwrap(await api.POST("/keys/{id}/resume", { params: { path: { id } } })),
    onSuccess: refresh,
  });
}

export function useExemptKey(id: string) {
  const api = useApi();
  const refresh = useRefresh();
  return useMutation({
    mutationFn: async (exempt: boolean) =>
      unwrap(await api.PUT("/keys/{id}/protection", { params: { path: { id } }, body: { exempt } })),
    onSuccess: refresh,
  });
}
