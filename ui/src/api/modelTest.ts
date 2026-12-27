import { useMutation, useQuery } from "@tanstack/react-query";
import { toApiError, type ApiClient } from "./client";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type ModelTestResult = components["schemas"]["ModelTestResult"];
export type PlaygroundEmbed = components["schemas"]["PlaygroundEmbed"];
export type PlaygroundEmbedding = components["schemas"]["PlaygroundEmbedding"];

/** useModelCatalog lists every model with its id, slug and capabilities. */
export function useModelCatalog() {
  const api = useApi();
  return useQuery({
    queryKey: ["model-catalog"],
    queryFn: async () => unwrap(await api.GET("/models", { params: { query: { limit: 1000 } } })).data,
  });
}

/** useTestModel makes one small real call to a model. */
export function useTestModel() {
  const api = useApi();
  return useMutation({
    mutationFn: async (id: string) => unwrap(await api.POST("/models/{id}/test", { params: { path: { id } } })),
  });
}

/** runEmbedding runs one embeddings column; a rejection throws an ApiError. */
export async function runEmbedding(api: ApiClient, body: PlaygroundEmbed, signal: AbortSignal) {
  const r = await api.POST("/playground/embed", { body, signal });
  if (!r.data) throw toApiError(r.error, r.response);
  return r.data;
}
