import { useQuery } from "@tanstack/react-query";
import { type ApiClient, toApiError } from "./client";
import { unwrap, useApi } from "./queries";
import type { components } from "./schema";

export type PlaygroundRun = components["schemas"]["PlaygroundRun"];
export type PlaygroundChat = components["schemas"]["PlaygroundChat"];
export type PlaygroundTrace = components["schemas"]["PlaygroundTrace"];

const ALL = 1000;

export function usePlaygroundInfo() {
  const api = useApi();
  return useQuery({ queryKey: ["playground-info"], queryFn: async () => unwrap(await api.GET("/playground/info")) });
}

/** usePlaygroundKeys lists every key, for the "Run as" picker. */
export function usePlaygroundKeys() {
  const api = useApi();
  return useQuery({
    queryKey: ["keys", "all"],
    queryFn: async () => unwrap(await api.GET("/keys", { params: { query: { limit: ALL } } })).data,
  });
}

/** usePlaygroundSlugs lists the slugs of enabled models. */
export function usePlaygroundSlugs() {
  const api = useApi();
  return useQuery({
    queryKey: ["model-slugs", "enabled"],
    queryFn: async () =>
      unwrap(await api.GET("/models", { params: { query: { limit: ALL } } }))
        .data.filter((m) => m.enabled)
        .map((m) => m.slug),
  });
}

/** SseEvent is one server-sent event. */
export interface SseEvent {
  event: string;
  data: string;
}

/** readSse calls onEvent for each event of body, however its bytes are split. */
export async function readSse(body: ReadableStream<Uint8Array>, onEvent: (e: SseEvent) => void, signal?: AbortSignal) {
  const reader = body.getReader();
  const stop = () => void reader.cancel().catch(() => undefined);
  signal?.addEventListener("abort", stop);
  const decoder = new TextDecoder();
  let buffer = "";
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return;
      buffer += decoder.decode(value, { stream: true });
      const frames = buffer.split("\n\n");
      buffer = frames.pop() ?? "";
      for (const frame of frames) {
        let event = "message";
        const data: string[] = [];
        for (const line of frame.split("\n")) {
          if (line.startsWith("event:")) event = line.slice(6).trim();
          else if (line.startsWith("data:")) data.push(line.slice(5).replace(/^ /, ""));
        }
        if (data.length > 0) onEvent({ event, data: data.join("\n") });
      }
    }
  } finally {
    signal?.removeEventListener("abort", stop);
  }
}

/** PlaygroundHandlers receives a run's stream. */
export interface PlaygroundHandlers {
  onText: (text: string) => void;
  onError: (message: string) => void;
  onTrace: (trace: PlaygroundTrace) => void;
}

interface Chunk {
  choices?: { delta?: { content?: string | null } }[];
  error?: { message?: string };
}

/**
 * runPlayground runs one column. A rejection before the first byte throws an
 * ApiError; a failure after it arrives through onError.
 */
export async function runPlayground(api: ApiClient, body: PlaygroundRun, signal: AbortSignal, h: PlaygroundHandlers) {
  const r = await api.POST("/playground/run", { body, signal, parseAs: "stream" });
  if (!r.response.ok || !r.data) throw toApiError(r.error, r.response);
  await readSse(
    r.data,
    ({ event, data }) => {
      if (data === "[DONE]") return;
      const parsed: unknown = JSON.parse(data);
      if (event === "gw.trace") return h.onTrace(parsed as PlaygroundTrace);
      const chunk = parsed as Chunk;
      if (chunk.error) return h.onError(chunk.error.message ?? "The stream failed.");
      const text = chunk.choices?.[0]?.delta?.content;
      if (text) h.onText(text);
    },
    signal,
  );
}
