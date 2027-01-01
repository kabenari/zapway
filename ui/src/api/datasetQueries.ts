import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type Dataset = components["schemas"]["Dataset"];
export type DatasetRow = components["schemas"]["DatasetRow"];
export type DatasetInput = { format: "csv" | "jsonl" | "rows"; content?: string; rows?: DatasetRow[] };

export function useDatasets() {
  const api = useApi();
  return useQuery({ queryKey: ["datasets"], queryFn: async () => unwrap(await api.GET("/datasets")).data });
}

export function useDatasetRows(id: string, version: number) {
  const api = useApi();
  return useQuery({
    queryKey: ["datasets", id, version],
    enabled: id !== "" && version > 0,
    queryFn: async () => unwrap(await api.GET("/datasets/{id}/versions/{version}", { params: { path: { id, version } } })).rows,
  });
}

/** useDatasetWrite runs one change and reloads the datasets. */
export function useDatasetWrite<V>(write: (api: ReturnType<typeof useApi>, v: V) => Promise<Dataset | void>) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: V) => write(api, v),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["datasets"] }),
  });
}

type Api = ReturnType<typeof useApi>;

export const createDataset = async (api: Api, body: DatasetInput & { team_id: string; name: string }) =>
  unwrap(await api.POST("/datasets", { body }));

export const addDatasetVersion = async (api: Api, v: { id: string; body: DatasetInput & { base_version: number } }) =>
  unwrap(await api.POST("/datasets/{id}/versions", { params: { path: { id: v.id } }, body: v.body }));

export const deleteDataset = async (api: Api, id: string) => unwrapVoid(await api.DELETE("/datasets/{id}", { params: { path: { id } } }));
