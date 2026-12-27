import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type MCPServer = components["schemas"]["MCPServer"];
export type MCPServerCreate = components["schemas"]["MCPServerCreate"];
export type MCPTool = components["schemas"]["MCPTool"];

const ALL = 1000;

export function useMCPServers() {
  const api = useApi();
  return useQuery({
    queryKey: ["mcp-servers"],
    queryFn: async () => unwrap(await api.GET("/mcp-servers", { params: { query: { limit: ALL } } })).data,
  });
}

/** useCreateMCPServer may carry a credential, so it keeps nothing. */
export function useCreateMCPServer() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: MCPServerCreate) => unwrap(await api.POST("/mcp-servers", { body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["mcp-servers"] }),
  });
}

export function useSetMCPServerEnabled() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id: string; enabled: boolean }) =>
      unwrap(await api.PATCH("/mcp-servers/{id}", { params: { path: { id: v.id } }, body: { enabled: v.enabled } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["mcp-servers"] }),
  });
}

export function useDeleteMCPServer() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/mcp-servers/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries(),
  });
}

/** useKeyMCPServers lists the servers a key may use. */
export function useKeyMCPServers(keyId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["key-mcp-servers", keyId],
    enabled: keyId !== "",
    queryFn: async () => unwrap(await api.GET("/keys/{id}/mcp-servers", { params: { path: { id: keyId } } })).data,
  });
}

export function useSetKeyMCPServers(keyId: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (ids: string[]) =>
      unwrap(await api.PUT("/keys/{id}/mcp-servers", { params: { path: { id: keyId } }, body: { server_ids: ids } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["key-mcp-servers", keyId] }),
  });
}

export function useMCPTools(keyId: string, serverId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["mcp-tools", keyId, serverId],
    enabled: keyId !== "" && serverId !== "",
    retry: false,
    queryFn: async () =>
      unwrap(await api.GET("/playground/mcp/tools", { params: { query: { key_id: keyId, server_id: serverId } } })).data,
  });
}
