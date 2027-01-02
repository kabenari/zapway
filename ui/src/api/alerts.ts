import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type AlertChannel = components["schemas"]["AlertChannel"];
export type ChannelChange = components["schemas"]["AlertChannelChange"];
export type ChannelCreate = components["schemas"]["AlertChannelCreate"];
export type ChannelType = ChannelCreate["type"];
export type AlertKind = ChannelCreate["kinds"][number];
export type Delivery = components["schemas"]["AlertDelivery"];
export type DeliveryStatus = "" | Delivery["status"];

export function useAlertChannels() {
  const api = useApi();
  return useQuery({ queryKey: ["alert-channels"], queryFn: async () => unwrap(await api.GET("/alert-channels")).data });
}

/** useSaveChannel adds a channel, or changes the one with the given id. */
export function useSaveChannel() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (v: { id: string; change: ChannelChange } | { create: ChannelCreate }) =>
      "create" in v
        ? unwrap(await api.POST("/alert-channels", { body: v.create }))
        : unwrap(await api.PATCH("/alert-channels/{id}", { params: { path: { id: v.id } }, body: v.change })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["alert-channels"] }),
  });
}

export function useDeleteChannel() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => unwrapVoid(await api.DELETE("/alert-channels/{id}", { params: { path: { id } } })),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["alert-channels"] }),
  });
}

export function useTestChannel() {
  const api = useApi();
  return useMutation({
    mutationFn: async (id: string) => unwrap(await api.POST("/alert-channels/{id}/test", { params: { path: { id } } })),
  });
}

export function useNewSigningSecret() {
  const api = useApi();
  return useMutation({
    mutationFn: async (id: string) =>
      unwrap(await api.POST("/alert-channels/{id}/signing-secret", { params: { path: { id } } })),
  });
}

export function useAlertHistory(status: DeliveryStatus) {
  const api = useApi();
  return useInfiniteQuery({
    queryKey: ["alert-history", status],
    initialPageParam: undefined as string | undefined,
    queryFn: async ({ pageParam }) =>
      unwrap(await api.GET("/alert-history", { params: { query: { status: status || undefined, cursor: pageParam } } })),
    getNextPageParam: (last) => last.next_after ?? undefined,
  });
}
