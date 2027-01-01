import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { unwrap, unwrapVoid, useApi } from "./queries";
import type { components } from "./schema";

export type Benchmark = components["schemas"]["Benchmark"];
export type BenchmarkDetail = components["schemas"]["BenchmarkDetail"];
export type BenchmarkRequest = components["schemas"]["BenchmarkRequest"];
export type BenchmarkRule = components["schemas"]["BenchmarkRule"];

const live = (status: string | undefined) => status === "queued" || status === "running";

export function useBenchmarks() {
  const api = useApi();
  return useQuery({
    queryKey: ["benchmarks"],
    queryFn: async () => unwrap(await api.GET("/benchmarks")).data,
    refetchInterval: (q) => (q.state.data?.some((b) => live(b.status)) ? 3000 : false),
  });
}

export function useBenchmark(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["benchmarks", id],
    queryFn: async () => unwrap(await api.GET("/benchmarks/{id}", { params: { path: { id } } })),
    refetchInterval: (q) => (live(q.state.data?.status) ? 2000 : false),
  });
}

export function useEstimate() {
  const api = useApi();
  return useMutation({ mutationFn: async (body: BenchmarkRequest) => unwrap(await api.POST("/benchmarks/estimate", { body })) });
}

/** useBenchmarkWrite runs one change to a benchmark and reloads them. */
export function useBenchmarkWrite<V, R>(write: (api: ReturnType<typeof useApi>, v: V) => Promise<R>) {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: V) => write(api, v),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["benchmarks"] }),
  });
}

type Api = ReturnType<typeof useApi>;

export const createBenchmark = async (api: Api, body: components["schemas"]["BenchmarkCreate"]) =>
  unwrap(await api.POST("/benchmarks", { body }));

export const cancelBenchmark = async (api: Api, id: string) =>
  unwrapVoid(await api.POST("/benchmarks/{id}/cancel", { params: { path: { id } } }));

export const deleteBenchmark = async (api: Api, id: string) => unwrapVoid(await api.DELETE("/benchmarks/{id}", { params: { path: { id } } }));

export const exportBenchmark = async (api: Api, id: string) =>
  unwrap(await api.GET("/benchmarks/{id}/export", { params: { path: { id } }, parseAs: "blob" })) as unknown as Blob;
