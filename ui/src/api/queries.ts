import {
  infiniteQueryOptions,
  queryOptions,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { createContext, useContext } from "react";
import { type ApiClient, toApiError } from "./client";
import type { components } from "./schema";

export type User = components["schemas"]["User"];
export type Provider = components["schemas"]["Provider"];
export type ProviderManifest = components["schemas"]["ProviderManifest"];
export type ProviderCreate = components["schemas"]["ProviderCreate"];
export type ProviderPatch = components["schemas"]["ProviderPatch"];
export type Credential = components["schemas"]["Credential"];
export type CredentialCreate = components["schemas"]["CredentialCreate"];
export type CredentialPatch = components["schemas"]["CredentialPatch"];
export type Model = components["schemas"]["Model"];
export type ModelCreate = components["schemas"]["ModelCreate"];
export type Key = components["schemas"]["Key"];
export type KeyCreated = components["schemas"]["KeyCreated"];
export type KeyCreate = components["schemas"]["KeyCreate"];
export type KeyPatch = components["schemas"]["KeyPatch"];

/** ApiContext hands the typed client to hooks. */
export const ApiContext = createContext<ApiClient | null>(null);

/** useApi returns the client from the nearest ApiContext. */
export function useApi(): ApiClient {
  const api = useContext(ApiContext);
  if (!api) throw new Error("useApi outside ApiContext");
  return api;
}

interface Result<T> {
  data?: T;
  error?: unknown;
  response: Response;
}

export function unwrap<T>(r: Result<T>): T {
  if (!r.response.ok || r.error !== undefined) throw toApiError(r.error, r.response);
  return r.data as T;
}

export function unwrapVoid(r: Result<unknown>): void {
  if (!r.response.ok || r.error !== undefined) throw toApiError(r.error, r.response);
}

const PAGE = 50;

export const meQuery = (api: ApiClient) =>
  queryOptions({
    queryKey: ["me"],
    staleTime: 30_000,
    queryFn: async () => unwrap(await api.GET("/auth/me")),
  });

export const providerTypesQuery = (api: ApiClient) =>
  queryOptions({
    queryKey: ["provider-types"],
    staleTime: 60_000,
    queryFn: async () => unwrap(await api.GET("/provider-types")).data,
  });

const providersQuery = (api: ApiClient) =>
  infiniteQueryOptions({
    queryKey: ["providers"],
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) =>
      unwrap(await api.GET("/providers", { params: { query: { limit: PAGE, after: pageParam } } })),
    getNextPageParam: (last) => last.next_after ?? undefined,
  });

const credentialsQuery = (api: ApiClient, providerId: string) =>
  infiniteQueryOptions({
    queryKey: ["credentials", providerId],
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) =>
      unwrap(
        await api.GET("/providers/{id}/credentials", {
          params: { path: { id: providerId }, query: { limit: PAGE, after: pageParam } },
        }),
      ),
    getNextPageParam: (last) => last.next_after ?? undefined,
  });

const modelsQuery = (api: ApiClient, providerId: string) =>
  infiniteQueryOptions({
    queryKey: ["models", providerId],
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) =>
      unwrap(
        await api.GET("/models", {
          params: { query: { provider_id: providerId, limit: PAGE, after: pageParam } },
        }),
      ),
    getNextPageParam: (last) => last.next_after ?? undefined,
  });

const keysQuery = (api: ApiClient) =>
  infiniteQueryOptions({
    queryKey: ["keys"],
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) =>
      unwrap(await api.GET("/keys", { params: { query: { limit: PAGE, after: pageParam } } })),
    getNextPageParam: (last) => last.next_after ?? undefined,
  });

export const useMe = () => useQuery(meQuery(useApi()));
export const useProviderTypes = () => useQuery(providerTypesQuery(useApi()));
export const useProviders = () => useInfiniteQuery(providersQuery(useApi()));
export const useKeys = () => useInfiniteQuery(keysQuery(useApi()));
export const useCredentials = (providerId: string) => useInfiniteQuery(credentialsQuery(useApi(), providerId));
export const useModels = (providerId: string) => useInfiniteQuery(modelsQuery(useApi(), providerId));

export const useProvider = (id: string) => {
  const api = useApi();
  return useQuery({
    queryKey: ["provider", id],
    queryFn: async () => unwrap(await api.GET("/providers/{id}", { params: { path: { id } } })),
  });
};

/** useLogin returns only the user: the token in the response body is dropped, the browser uses the HttpOnly cookie. */
export function useLogin() {
  const api = useApi();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: { email: string; password: string; code?: string }): Promise<User> =>
      unwrap(await api.POST("/auth/login", { body })).user,
  });
}

/** useChangePassword keeps nothing: gcTime 0 drops the request variables (the passwords) with the observer. */
export function useChangePassword() {
  const api = useApi();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: { current_password: string; new_password: string }) =>
      unwrapVoid(await api.POST("/auth/password", { body })),
  });
}

export function useLogout() {
  const api = useApi();
  return useMutation({ mutationFn: async () => unwrapVoid(await api.POST("/auth/logout")) });
}

export function useCreateProvider() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: ProviderCreate) => unwrap(await api.POST("/providers", { body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["providers"] }),
  });
}

export function useUpdateProvider() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id: string; body: ProviderPatch }) =>
      unwrap(await api.PATCH("/providers/{id}", { params: { path: { id: v.id } }, body: v.body })),
    onSuccess: (_d, v) =>
      Promise.all([qc.invalidateQueries({ queryKey: ["providers"] }), qc.invalidateQueries({ queryKey: ["provider", v.id] })]),
  });
}

export function useDeleteProvider() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/providers/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["providers"] }),
  });
}

/** useCreateCredential keeps nothing: gcTime 0 drops the request variables (the secret) with the observer. */
export function useCreateCredential() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    gcTime: 0,
    mutationFn: async (v: { providerId: string; body: CredentialCreate }) =>
      unwrap(await api.POST("/providers/{id}/credentials", { params: { path: { id: v.providerId } }, body: v.body })),
    onSuccess: (_d, v) => qc.invalidateQueries({ queryKey: ["credentials", v.providerId] }),
  });
}

export function useUpdateCredential() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { providerId: string; id: string; body: CredentialPatch }) =>
      unwrap(
        await api.PATCH("/providers/{id}/credentials/{cred_id}", {
          params: { path: { id: v.providerId, cred_id: v.id } },
          body: v.body,
        }),
      ),
    onSuccess: (_d, v) => qc.invalidateQueries({ queryKey: ["credentials", v.providerId] }),
  });
}

export function useDeleteCredential() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { providerId: string; id: string }) =>
      unwrapVoid(
        await api.DELETE("/providers/{id}/credentials/{cred_id}", { params: { path: { id: v.providerId, cred_id: v.id } } }),
      ),
    onSuccess: (_d, v) => qc.invalidateQueries({ queryKey: ["credentials", v.providerId] }),
  });
}

export function useCreateModel() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (body: ModelCreate) => unwrap(await api.POST("/models", { body })),
    onSuccess: (_d, v) =>
      Promise.all([qc.invalidateQueries({ queryKey: ["models", v.provider_id] }), qc.invalidateQueries({ queryKey: ["model-slugs"] })]),
  });
}

export function useDeleteModel() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { providerId: string; id: string }) =>
      unwrapVoid(await api.DELETE("/models/{id}", { params: { path: { id: v.id } } })),
    onSuccess: (_d, v) =>
      Promise.all([qc.invalidateQueries({ queryKey: ["models", v.providerId] }), qc.invalidateQueries({ queryKey: ["model-slugs"] })]),
  });
}

/** useCreateKey returns the plaintext key once. gcTime 0 and reset() keep it out of the mutation cache. */
export function useCreateKey() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    gcTime: 0,
    mutationFn: async (body: KeyCreate): Promise<KeyCreated> => unwrap(await api.POST("/keys", { body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["keys"] }),
  });
}

export function useUpdateKey() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id: string; body: KeyPatch }) =>
      unwrap(await api.PATCH("/keys/{id}", { params: { path: { id: v.id } }, body: v.body })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["keys"] }),
  });
}

export function useDeleteKey() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/keys/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["keys"] }),
  });
}
