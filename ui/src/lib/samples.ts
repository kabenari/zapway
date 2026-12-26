/** ModelKind is how a model is called: it picks the samples and the endpoint. */
export type ModelKind = "chat" | "embeddings";

/** modelKind matches the admin API's rule (internal/admin/modeltest.go). */
export function modelKind(upstreamId: string, capabilities: string[] = []): ModelKind {
  const embeds = capabilities.includes("embeddings");
  if (embeds && !capabilities.includes("chat")) return "embeddings";
  if (capabilities.length === 0 && upstreamId.toLowerCase().includes("embed")) return "embeddings";
  return "chat";
}

export interface Sample {
  label: string;
  /** system is the system prompt, "" for none. Embedding samples have none. */
  system: string;
  prompt: string;
}

export const samples: Record<ModelKind, Sample[]> = {
  chat: [
    { label: "Say hello", system: "", prompt: "Say hello in one short sentence." },
    {
      label: "Summarize",
      system: "You summarize text in one sentence.",
      prompt:
        "An AI gateway sits between applications and model providers. It holds the provider credentials, gives each team its own keys, applies rate limits and budgets, and records what every request cost.",
    },
    {
      label: "Extract JSON",
      system: "Reply with JSON only, with no other text.",
      prompt: 'Extract name, city and date: "Asha is flying to Lisbon on 3 March."',
    },
    { label: "Explain code", system: "", prompt: "Explain what this does: const unique = [...new Set(values)];" },
  ],
  embeddings: [
    { label: "Short sentence", system: "", prompt: "The quick brown fox jumps over the lazy dog." },
    { label: "Search query", system: "", prompt: "How do I rotate an API key?" },
  ],
};
