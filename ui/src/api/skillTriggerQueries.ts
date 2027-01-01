import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type SkillTrigger = components["schemas"]["SkillTrigger"];
export type SkillTriggerCreate = components["schemas"]["SkillTriggerCreate"];

export function useSkillTriggers(keyId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["skill-triggers", keyId],
    queryFn: async () => unwrap(await api.GET("/keys/{id}/skill-triggers", { params: { path: { id: keyId } } })),
  });
}

function useTriggerChange<V>(write: (api: ReturnType<typeof useApi>, v: V) => Promise<unknown>) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({ mutationFn: (v: V) => write(api, v), onSuccess: () => qc.invalidateQueries({ queryKey: ["skill-triggers"] }) });
}

export const useAttachSkill = (keyId: string) =>
  useTriggerChange<SkillTriggerCreate>(async (api, body) =>
    unwrap(await api.POST("/keys/{id}/skill-triggers", { params: { path: { id: keyId } }, body })),
  );

export const useDetachSkill = (keyId: string) =>
  useTriggerChange<string>(async (api, triggerId) =>
    unwrapVoid(await api.DELETE("/keys/{id}/skill-triggers/{trigger_id}", { params: { path: { id: keyId, trigger_id: triggerId } } })),
  );

export const useAllowSkills = (keyId: string) =>
  useTriggerChange<boolean | null>(async (api, allowed) =>
    unwrapVoid(await api.PUT("/keys/{id}/skills-allowed", { params: { path: { id: keyId } }, body: { allowed } })),
  );
