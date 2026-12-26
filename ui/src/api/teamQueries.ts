import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";
import type { Budget, KeyPolicy, Period } from "./wi24Queries";

export type Account = components["schemas"]["UserAccount"];
export type Team = components["schemas"]["Team"];
export type TeamMember = components["schemas"]["TeamMember"];
export type UserCreate = components["schemas"]["UserCreate"];
export type UserPatch = components["schemas"]["UserPatch"];

const ALL = 1000;

export function useUsers() {
  const api = useApi();
  return useQuery({
    queryKey: ["users"],
    queryFn: async () => unwrap(await api.GET("/users", { params: { query: { limit: ALL } } })).data,
  });
}

/** useCreateUser keeps nothing: gcTime 0 drops the request variables (the password) with the observer. */
export function useCreateUser() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: UserCreate) => unwrap(await api.POST("/users", { body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["users"] }),
  });
}

/** useUpdateUser may carry a new password, so it keeps nothing either. */
export function useUpdateUser() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    gcTime: 0,
    mutationFn: async (v: { id: string; body: UserPatch }) =>
      unwrap(await api.PATCH("/users/{id}", { params: { path: { id: v.id } }, body: v.body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["users"] }),
  });
}

export function useDeleteUser() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/users/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["users"] }),
  });
}

export function useTeams() {
  const api = useApi();
  return useQuery({
    queryKey: ["teams"],
    queryFn: async () => unwrap(await api.GET("/teams", { params: { query: { limit: ALL } } })).data,
  });
}

export function useTeam(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["teams", id],
    queryFn: async () => unwrap(await api.GET("/teams/{id}", { params: { path: { id } } })),
  });
}

export function useSaveTeam() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id?: string; slug: string; name: string }) => {
      const body = { slug: v.slug, ...(v.name ? { name: v.name } : {}) };
      return v.id
        ? unwrap(await api.PATCH("/teams/{id}", { params: { path: { id: v.id } }, body }))
        : unwrap(await api.POST("/teams", { body }));
    },
    onSuccess: () => qc.invalidateQueries({ queryKey: ["teams"] }),
  });
}

export function useDeleteTeam() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/teams/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["teams"], exact: true }),
  });
}

export function useMembers(teamId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["members", teamId],
    queryFn: async () =>
      unwrap(await api.GET("/teams/{id}/members", { params: { path: { id: teamId }, query: { limit: ALL } } })).data,
  });
}

export function useAddMember(teamId: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (user_id: string) =>
      unwrap(await api.POST("/teams/{id}/members", { params: { path: { id: teamId } }, body: { user_id } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["members", teamId] }),
  });
}

export function useRemoveMember(teamId: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (userId: string) =>
      unwrapVoid(await api.DELETE("/teams/{id}/members/{user_id}", { params: { path: { id: teamId, user_id: userId } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["members", teamId] }),
  });
}

/** useTeamKeys sits under ["keys"], so every key mutation refreshes it. */
export function useTeamKeys(teamId: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["keys", "team", teamId],
    queryFn: async () => unwrap(await api.GET("/keys", { params: { query: { team_id: teamId, limit: ALL } } })).data,
  });
}

/** A budget or policy scope: a service account, else a team, else the organisation. */
export function useScopeBudgets(teamId?: string, accountId?: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["budgets", accountId ?? teamId ?? "org"],
    queryFn: async (): Promise<Budget[]> => {
      if (accountId !== undefined) {
        return unwrap(await api.GET("/service-accounts/{id}/budgets", { params: { path: { id: accountId } } })).data;
      }
      return teamId === undefined
        ? unwrap(await api.GET("/org/budgets")).data
        : unwrap(await api.GET("/teams/{id}/budgets", { params: { path: { id: teamId } } })).data;
    },
  });
}

/** BudgetChange sets one period's limit, or removes it when limit is null. */
export interface BudgetChange {
  period: Period;
  limit: number | null;
}

export function useSaveScopeBudgets(teamId?: string, accountId?: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (changes: BudgetChange[]) => {
      for (const { period, limit } of changes) {
        if (accountId !== undefined) {
          const params = { path: { id: accountId, period } };
          if (limit === null) unwrapVoid(await api.DELETE("/service-accounts/{id}/budgets/{period}", { params }));
          else unwrap(await api.PUT("/service-accounts/{id}/budgets/{period}", { params, body: { limit_usd: limit } }));
        } else if (teamId === undefined) {
          const params = { path: { period } };
          if (limit === null) unwrapVoid(await api.DELETE("/org/budgets/{period}", { params }));
          else unwrap(await api.PUT("/org/budgets/{period}", { params, body: { limit_usd: limit } }));
        } else {
          const params = { path: { id: teamId, period } };
          if (limit === null) unwrapVoid(await api.DELETE("/teams/{id}/budgets/{period}", { params }));
          else unwrap(await api.PUT("/teams/{id}/budgets/{period}", { params, body: { limit_usd: limit } }));
        }
      }
    },
    onSettled: () => qc.invalidateQueries({ queryKey: ["budgets", accountId ?? teamId ?? "org"] }),
  });
}

export function useScopePolicy(teamId?: string, accountId?: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["scope-policy", accountId ?? teamId ?? "org"],
    gcTime: 0,
    queryFn: async (): Promise<KeyPolicy> => {
      if (accountId !== undefined) {
        return unwrap(await api.GET("/service-accounts/{id}/policy", { params: { path: { id: accountId } } }));
      }
      return teamId === undefined
        ? unwrap(await api.GET("/org/policy"))
        : unwrap(await api.GET("/teams/{id}/policy", { params: { path: { id: teamId } } }));
    },
  });
}

export function useSaveScopePolicy(teamId?: string, accountId?: string) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: KeyPolicy) => {
      if (accountId !== undefined) {
        return unwrap(await api.PUT("/service-accounts/{id}/policy", { params: { path: { id: accountId } }, body }));
      }
      return teamId === undefined
        ? unwrap(await api.PUT("/org/policy", { body }))
        : unwrap(await api.PUT("/teams/{id}/policy", { params: { path: { id: teamId } }, body }));
    },
    onSuccess: () => qc.invalidateQueries({ queryKey: ["scope-policy", accountId ?? teamId ?? "org"] }),
  });
}
