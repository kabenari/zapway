import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type SkillRun = components["schemas"]["SkillRun"];
export type SkillRunCreate = components["schemas"]["SkillRunCreate"];

export const unfinished = (r: SkillRun) => r.status === "queued" || r.status === "running";

/** useSkillRuns is a skill's history, read again every second while a run is going. */
export function useSkillRuns(skillId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["skill-runs", skillId],
    queryFn: async () => unwrap(await api.GET("/skill-runs", { params: { query: { skill_id: skillId } } })).data,
    refetchInterval: (q) => (q.state.data?.some(unfinished) ? 1000 : false),
  });
}

export function useSkillRun(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["skill-run", id],
    enabled: id !== "",
    queryFn: async () => unwrap(await api.GET("/skill-runs/{id}", { params: { path: { id } } })),
    refetchInterval: (q) => (q.state.data && unfinished(q.state.data.run) ? 1000 : false),
  });
}

function useRunChange<V, R>(write: (api: ReturnType<typeof useApi>, v: V) => Promise<R>) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: V) => write(api, v),
    onSuccess: () => Promise.all([qc.invalidateQueries({ queryKey: ["skill-runs"] }), qc.invalidateQueries({ queryKey: ["skill-run"] })]),
  });
}

export const useStartRun = () => useRunChange(async (api, body: SkillRunCreate) => unwrap(await api.POST("/skill-runs", { body })));

export const useCancelRun = () =>
  useRunChange(async (api, id: string) => unwrapVoid(await api.POST("/skill-runs/{id}/cancel", { params: { path: { id } } })));

export const useDeleteRun = () =>
  useRunChange(async (api, id: string) => unwrapVoid(await api.DELETE("/skill-runs/{id}", { params: { path: { id } } })));
