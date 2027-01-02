import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components, operations } from "./schema";

export type RequestTypes = components["schemas"]["RequestTypes"];
export type RequestTypesInput = components["schemas"]["RequestTypesInput"];
export type RequestTypeModel = components["schemas"]["RequestTypeModel"];
export type RequestTypeSummary = components["schemas"]["RequestTypeSummary"];
export type RequestTypeAccuracy = components["schemas"]["RequestTypeAccuracy"];
export type SummaryGroup = NonNullable<NonNullable<operations["getRequestTypeSummary"]["parameters"]["query"]>["group"]>;
export type EstimateParams = operations["estimateRequestTypes"]["parameters"]["query"];

export function useRequestTypes() {
  const api = useApi();
  return useQuery({ queryKey: ["request-types"], queryFn: async () => unwrap(await api.GET("/request-types/settings")) });
}

export function useSaveRequestTypes() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: RequestTypesInput) => unwrap(await api.PUT("/request-types/settings", { body })),
    onSuccess: (data) => {
      qc.setQueryData(["request-types"], data);
      return qc.invalidateQueries({ queryKey: ["request-type-summary"] });
    },
  });
}

export function useDecisionModels() {
  const api = useApi();
  return useQuery({ queryKey: ["request-type-models"], queryFn: async () => unwrap(await api.GET("/request-types/models")).data });
}

export function useLabelEstimate(query: EstimateParams | null) {
  const api = useApi();
  return useQuery({
    queryKey: ["request-type-estimate", query],
    enabled: query !== null,
    queryFn: async () => unwrap(await api.GET("/request-types/estimate", { params: { query: query as EstimateParams } })),
  });
}

export function useRequestTypeSummary(group: SummaryGroup, enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: ["request-type-summary", group],
    enabled,
    placeholderData: keepPreviousData,
    queryFn: async () => unwrap(await api.GET("/request-types/summary", { params: { query: { group } } })),
  });
}

export function useTryRequestType() {
  const api = useApi();
  return useMutation({ mutationFn: async (text: string) => unwrap(await api.POST("/request-types/try", { body: { text } })) });
}

export function useAccuracy() {
  const api = useApi();
  return useMutation({
    mutationFn: async (rows: { text: string; difficulty: string; kind: string }[]) =>
      unwrap(await api.POST("/request-types/accuracy", { body: rows.length ? { rows } : {} })),
  });
}
