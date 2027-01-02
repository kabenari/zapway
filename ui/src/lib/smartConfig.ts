import type { Config } from "@/api/wi24Queries";

/** A target of a smart config, weakest first. */
export interface SmartTarget {
  name: string;
  model?: string;
  tools?: boolean;
  images?: boolean;
  max_input_tokens?: number;
  [k: string]: unknown;
}

export interface SmartSettings {
  decision: { model: string; backup?: string; receivers: string[]; time_limit_ms?: number; min_confidence?: number };
  share: number;
  default: string;
  answers: { difficulty: { value: string; description: string }[]; kinds: { value: string; description: string }[] };
  table: Record<string, Record<string, string>>;
}

/** The smart part of a config: its root, or else its first condition that is smart. */
export interface SmartNode {
  strategy: { mode: "smart"; smart: SmartSettings };
  targets: SmartTarget[];
}

interface AnyNode {
  strategy?: { mode?: string };
  conditions?: { then?: AnyNode }[];
}

export function smartNode(body: unknown): SmartNode | null {
  const root = body as AnyNode | null;
  const nodes = [root, ...(root?.conditions?.map((c) => c.then) ?? [])];
  return (nodes.find((n) => n?.strategy?.mode === "smart") as SmartNode | undefined) ?? null;
}

export function smartConfigs(configs: Config[]): Config[] {
  return configs.filter((c) => smartNode(c.body) !== null);
}

/** Why a request went where it did, in plain words. */
export const reasons: Record<string, string> = {
  labelled: "Read by the decision model",
  off_share: "Not in the share",
  held: "Tool step, kept its model",
  private: "Private, not read",
  zero_retention: "Key keeps no data",
  not_allowed: "Key may not use the decision model",
  skipped: "Decision model is down",
  busy: "Too busy to read it",
  slow: "Decision model too slow",
  failed: "Decision model failed",
  unsure: "Decision model unsure",
  no_entry: "No table entry",
};
