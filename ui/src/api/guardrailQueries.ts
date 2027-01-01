import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type Guardrail = components["schemas"]["NamedGuardrail"];
export type GuardrailTemplate = components["schemas"]["GuardrailTemplate"];
export type GuardrailTarget = components["schemas"]["GuardrailTargetInput"];
export type GuardrailCreate = components["schemas"]["GuardrailCreate"];
export type GuardrailPatch = components["schemas"]["GuardrailPatch"];
export type GuardrailTry = components["schemas"]["GuardrailTry"];
export type GuardrailCheck = components["schemas"]["GuardrailCheck"];
export type GuardrailKind = components["schemas"]["GuardrailKind"];
export type GuardrailKindField = GuardrailKind["fields"][number];

const ALL = 1000;

export function useGuardrails() {
  const api = useApi();
  return useQuery({
    queryKey: ["guardrails"],
    queryFn: async () => unwrap(await api.GET("/guardrails", { params: { query: { limit: ALL } } })).data,
  });
}

export function useGuardrailTemplates() {
  const api = useApi();
  return useQuery({
    queryKey: ["guardrail-templates"],
    staleTime: Infinity,
    queryFn: async () => unwrap(await api.GET("/guardrail-templates")).data,
  });
}

export function useGuardrailKinds() {
  const api = useApi();
  return useQuery({
    queryKey: ["guardrail-kinds"],
    staleTime: Infinity,
    queryFn: async () => unwrap(await api.GET("/guardrails/kinds")).data,
  });
}

export function useCreateGuardrail() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: GuardrailCreate) => unwrap(await api.POST("/guardrails", { body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["guardrails"] }),
  });
}

export function useUpdateGuardrail() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id: string; body: GuardrailPatch }) =>
      unwrap(await api.PATCH("/guardrails/{id}", { params: { path: { id: v.id } }, body: v.body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["guardrails"] }),
  });
}

export function useDeleteGuardrail() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/guardrails/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["guardrails"] }),
  });
}

/** useTryGuardrail sends sample text, so it keeps nothing. */
export function useTryGuardrail() {
  const api = useApi();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: GuardrailTry) => unwrap(await api.POST("/guardrails/try", { body })),
  });
}

export function useGuardrailHits(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["guardrails", id, "hits"],
    queryFn: async () => unwrap(await api.GET("/guardrails/{id}/hits", { params: { path: { id }, query: { days: 30 } } })).data,
  });
}

/** useKeyGuardrails lists the guardrails that reach a key. */
export function useKeyGuardrails(keyId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["guardrails", "key", keyId],
    queryFn: async () => unwrap(await api.GET("/keys/{id}/guardrails", { params: { path: { id: keyId } } })).data,
  });
}
