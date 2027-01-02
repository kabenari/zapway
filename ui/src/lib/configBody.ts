/** A routing config node as stored. Unknown fields (conditions, delays) are kept as they are. */
export interface ConfigNode {
  model?: string;
  weight?: number;
  strategy?: { mode?: string; on_status_codes?: number[]; saver?: { at_percent?: number; model?: string } };
  targets?: ConfigNode[];
  retry?: { attempts?: number; backoff?: string; [k: string]: unknown };
  request_timeout_ms?: number;
  total_timeout_ms?: number;
  conditions?: unknown[];
  [k: string]: unknown;
}

/** parseBody returns the object form of the JSON text, or why it is not one. */
export function parseBody(text: string): { body?: ConfigNode; problem?: string } {
  try {
    const v: unknown = JSON.parse(text);
    if (typeof v !== "object" || v === null || Array.isArray(v)) return { problem: "The body must be a JSON object." };
    return { body: v as ConfigNode };
  } catch {
    return { problem: "The body is not valid JSON." };
  }
}

/** set returns a copy of node with key set, or removed when value is undefined. */
export function set<K extends keyof ConfigNode>(node: ConfigNode, key: K, value: ConfigNode[K] | undefined): ConfigNode {
  const next = { ...node };
  if (value === undefined) delete next[key];
  else next[key] = value;
  return next;
}

/** toGroup turns a model node into a fallback group holding it. */
export function toGroup({ model, ...rest }: ConfigNode): ConfigNode {
  return { ...rest, strategy: { mode: "fallback" }, targets: [{ model: model ?? "" }] };
}

/** toModel turns a group back into its first model. */
export function toModel({ targets, strategy, ...rest }: ConfigNode): ConfigNode {
  void strategy;
  return { ...rest, model: targets?.find((t) => t.model)?.model ?? "" };
}

export const number = (v: string): number | undefined => {
  const n = Number(v);
  return v.trim() === "" || !Number.isFinite(n) ? undefined : n;
};
