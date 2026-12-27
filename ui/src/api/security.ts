import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type Finding = components["schemas"]["SecurityFinding"];
export type FindingFilter = "open" | "resolved" | "dismissed" | "all";

export function useFindings(status: FindingFilter) {
  const api = useApi();
  return useQuery({
    queryKey: ["security-findings", status],
    queryFn: async () => unwrap(await api.GET("/security/findings", { params: { query: { status } } })),
  });
}

/** useSetFindingStatus dismisses a finding or opens it again. */
export function useSetFindingStatus() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ id, status }: { id: string; status: "open" | "dismissed" }) =>
      unwrap(await api.PATCH("/security/findings/{id}", { params: { path: { id } }, body: { status } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["security-findings"] }),
  });
}

export function useAdvisories() {
  const api = useApi();
  return useQuery({ queryKey: ["security-advisories"], queryFn: async () => unwrap(await api.GET("/security/advisories")) });
}

/** useAllowAdvisories allows or stops the advisory downloads. */
export function useAllowAdvisories() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (enabled: boolean) => unwrap(await api.PUT("/security/advisories", { body: { enabled } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["security-advisories"] }),
  });
}
