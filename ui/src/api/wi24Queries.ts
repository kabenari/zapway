import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type ConnectionTestResult = components["schemas"]["ConnectionTestResult"];
export type UpstreamModels = components["schemas"]["UpstreamModels"];
export type ModelImport = components["schemas"]["ModelImport"];
export type Config = components["schemas"]["Config"];
export type Alias = components["schemas"]["Alias"];
export type KeyPolicy = components["schemas"]["KeyPolicy"];
export type Budget = components["schemas"]["Budget"];
export type Period = Budget["period"];

const ALL = 1000;

export function useTestConnection() {
  const api = useApi();
  return useMutation({
    mutationFn: async (v: { id: string; modelId?: string }) =>
      unwrap(
        await api.POST("/providers/{id}/test", {
          params: { path: { id: v.id } },
          body: v.modelId ? { model_id: v.modelId } : {},
        }),
      ),
  });
}

export function useDiscoverModels() {
  const api = useApi();
  return useMutation({
    mutationFn: async (id: string) => unwrap(await api.GET("/providers/{id}/upstream-models", { params: { path: { id } } })),
  });
}

export function useImportModels() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { providerId: string; body: ModelImport }) =>
      unwrap(await api.POST("/providers/{id}/models/import", { params: { path: { id: v.providerId } }, body: v.body })),
    onSuccess: (_d, v) =>
      Promise.all([qc.invalidateQueries({ queryKey: ["models", v.providerId] }), qc.invalidateQueries({ queryKey: ["model-slugs"] })]),
  });
}

/** useModelSlugs lists every model slug, for pickers. */
export function useModelSlugs() {
  const api = useApi();
  return useQuery({
    queryKey: ["model-slugs"],
    queryFn: async () => unwrap(await api.GET("/models", { params: { query: { limit: ALL } } })).data.map((m) => m.slug),
  });
}

export function useConfigs() {
  const api = useApi();
  return useQuery({
    queryKey: ["configs"],
    queryFn: async () => unwrap(await api.GET("/configs", { params: { query: { limit: ALL } } })).data,
  });
}

export function useAliases() {
  const api = useApi();
  return useQuery({
    queryKey: ["aliases"],
    queryFn: async () => unwrap(await api.GET("/aliases", { params: { query: { limit: ALL } } })).data,
  });
}

export function useSaveConfig() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id?: string; name: string; body: Record<string, unknown> }) => {
      const body = { name: v.name, body: v.body };
      return v.id
        ? unwrap(await api.PATCH("/configs/{id}", { params: { path: { id: v.id } }, body }))
        : unwrap(await api.POST("/configs", { body }));
    },
    onSuccess: () => qc.invalidateQueries({ queryKey: ["configs"] }),
  });
}

export function useDeleteConfig() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/configs/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["configs"] }),
  });
}

export function useCreateAlias() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: { name: string; config_id: string }) => unwrap(await api.POST("/aliases", { body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["aliases"] }),
  });
}

export function useDeleteAlias() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/aliases/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["aliases"] }),
  });
}
