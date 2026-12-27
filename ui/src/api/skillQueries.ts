import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type Skill = components["schemas"]["Skill"];
export type SkillVersion = components["schemas"]["SkillVersion"];
export type SkillSummary = components["schemas"]["SkillList"]["data"][number];

export function useSkills() {
  const api = useApi();
  return useQuery({ queryKey: ["skills"], queryFn: async () => unwrap(await api.GET("/skills")).data });
}

export function useSkill(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["skills", id],
    enabled: id !== "",
    queryFn: async () => unwrap(await api.GET("/skills/{id}", { params: { path: { id } } })),
  });
}

/** useSkillWrite runs one change to the library and reloads it. */
export function useSkillWrite<V>(write: (api: ReturnType<typeof useApi>, v: V) => Promise<Skill | void>) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: V) => write(api, v),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["skills"] }),
  });
}

type Api = ReturnType<typeof useApi>;
type Ref = { id: string; version: number };

export const createSkill = async (api: Api, skill_md: string) => unwrap(await api.POST("/skills", { body: { skill_md } }));

export const importSkill = async (api: Api, archive: string) => unwrap(await api.POST("/skill-imports", { body: { archive } }));

export const editSkill = async (api: Api, v: { id: string; skill_md: string }) =>
  unwrap(await api.POST("/skills/{id}/versions", { params: { path: { id: v.id } }, body: { skill_md: v.skill_md } }));

export const deleteSkill = async (api: Api, id: string) => unwrapVoid(await api.DELETE("/skills/{id}", { params: { path: { id } } }));

export const submitVersion = async (api: Api, path: Ref) =>
  unwrap(await api.POST("/skills/{id}/versions/{version}/submit", { params: { path } }));

export const approveVersion = async (api: Api, path: Ref) =>
  unwrap(await api.POST("/skills/{id}/versions/{version}/approve", { params: { path } }));

export const rejectVersion = async (api: Api, v: Ref & { note: string }) =>
  unwrap(await api.POST("/skills/{id}/versions/{version}/reject", { params: { path: { id: v.id, version: v.version } }, body: { note: v.note } }));
