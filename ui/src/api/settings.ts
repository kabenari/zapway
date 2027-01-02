import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type Settings = components["schemas"]["Settings"];
export type SettingsUpdate = components["schemas"]["SettingsUpdate"];

export function useSettings() {
  const api = useApi();
  return useQuery({ queryKey: ["settings"], queryFn: async () => unwrap(await api.GET("/settings")) });
}

export function useSaveSettings() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: SettingsUpdate) => unwrap(await api.PUT("/settings", { body })),
    onSuccess: (data) => qc.setQueryData(["settings"], data),
  });
}

/** useRetentionPreview asks what keeping the logs for fewer days would delete. */
export function useRetentionPreview() {
  const api = useApi();
  return useMutation({
    mutationFn: async (days: number) =>
      unwrap(await api.GET("/settings/log-retention/preview", { params: { query: { days } } })),
  });
}
