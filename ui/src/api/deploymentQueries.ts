import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type ModelDeployment = components["schemas"]["ModelDeployment"];
export type DeploymentInput = components["schemas"]["DeploymentInput"];

export function useModelDeployments() {
  const api = useApi();
  return useQuery({
    queryKey: ["model-deployments"],
    queryFn: async () => unwrap(await api.GET("/model-deployments", { params: { query: { limit: 1000 } } })).data,
  });
}

/** A model is stored as an alias and a config, so both lists change with it. */
function useRefresh() {
  const qc = useQueryClient();
  return () => Promise.all(["model-deployments", "aliases", "configs"].map((k) => qc.invalidateQueries({ queryKey: [k] })));
}

export function useSaveModelDeployment() {
  const api = useApi();
  return useMutation({
    mutationFn: async (v: { id?: string; name: string; deployments: DeploymentInput[] }) => {
      const body = { name: v.name, deployments: v.deployments };
      return v.id
        ? unwrap(await api.PATCH("/model-deployments/{id}", { params: { path: { id: v.id } }, body }))
        : unwrap(await api.POST("/model-deployments", { body }));
    },
    onSuccess: useRefresh(),
  });
}

export function useDeleteModelDeployment() {
  const api = useApi();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/model-deployments/{id}", { params: { path: { id } } })),
    onSuccess: useRefresh(),
  });
}
