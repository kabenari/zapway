import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type Tool = components["schemas"]["Tool"];
export type ToolWrite = components["schemas"]["ToolWrite"];

export function useTools() {
  const api = useApi();
  return useQuery({ queryKey: ["tools"], queryFn: async () => unwrap(await api.GET("/tools")).data });
}

export function useToolServers() {
  const api = useApi();
  return useQuery({ queryKey: ["tool-servers"], queryFn: async () => unwrap(await api.GET("/tool-servers")).data });
}

function useToolChange<V>(write: (api: ReturnType<typeof useApi>, v: V) => Promise<unknown>) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({ mutationFn: (v: V) => write(api, v), onSuccess: () => qc.invalidateQueries({ queryKey: ["tools"] }) });
}

export const useProposeTool = () => useToolChange<ToolWrite>(async (api, body) => unwrap(await api.POST("/tools", { body })));

export const useDeleteTool = () =>
  useToolChange<string>(async (api, id) => unwrapVoid(await api.DELETE("/tools/{id}", { params: { path: { id } } })));

export const useDecideTool = () =>
  useToolChange<{ tool: Tool; approve: boolean }>(async (api, v) => {
    const init = { params: { path: { id: v.tool.id } }, body: { revision: v.tool.revision } };
    return unwrap(await (v.approve ? api.POST("/tools/{id}/approve", init) : api.POST("/tools/{id}/reject", init)));
  });
