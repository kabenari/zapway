import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Model } from "@/api/queries";
import { modelKind } from "@/lib/samples";
import { key, provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const model = (name: string): Model => ({
  id: `mod_${name}`, provider_id: "prov_1", name, slug: `ollama/${name}`, upstream_id: name, pricing_override: {},
  capabilities: [], enabled: true, created_at: "2026-06-01T12:00:00Z", updated_at: "2026-06-01T12:00:00Z",
});

describe("model test (WI-57)", () => {
  it("shows the reply, latency and cost, or the provider's error", async () => {
    const state = { providers: [provider()], models: [model("good"), model("wrong-id")] };
    const { user } = await renderApp("/providers/prov_1", { state });
    await user.click(await screen.findByRole("button", { name: "Test ollama/good" }));
    expect(await screen.findByText("Reply: hello there")).toBeInTheDocument();
    expect(screen.getByText("42 ms · $0.000009")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Test ollama/wrong-id" }));
    expect(await screen.findByText("Provider said: The model does not exist")).toBeInTheDocument();
  });

  it("offers a test right after a model is added", async () => {
    const { user } = await renderApp("/providers/prov_1", { state: { providers: [provider()] } });
    await user.type(await screen.findByLabelText("Model name"), "new");
    await user.click(screen.getByRole("button", { name: "Add model" }));
    expect(await screen.findByText("Added ollama/new. Test it now:")).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Test ollama/new" }).length).toBeGreaterThan(0);
  });
});

describe("playground samples (WI-57)", () => {
  const snippet = () => within(screen.getByRole("region", { name: "Column 1" })).getByLabelText("Snippet").textContent;

  it("runs a sample in one click and shows the matching curl", async () => {
    const state = { providers: [provider()], models: [model("a"), model("text-embed")], keys: [key()] };
    const { user, fake } = await renderApp("/playground", { state });
    await screen.findByRole("option", { name: "ci (gw-abcd)" });
    await user.click(await screen.findByRole("button", { name: "Say hello" }));
    expect(await screen.findByText("echo from ollama/a")).toBeInTheDocument();
    expect(screen.getByLabelText("Prompt")).toHaveValue("Say hello in one short sentence.");
    expect(snippet()).toContain("/v1/chat/completions");
    expect(snippet()).toContain("Say hello in one short sentence.");
    expect(screen.getByText("Copy as code").closest("details")).toHaveAttribute("open");

    await user.selectOptions(screen.getByLabelText("Model for column 1"), "ollama/text-embed");
    await user.click(await screen.findByRole("button", { name: "Search query" }));
    expect(await screen.findByText(/A vector of 1536 dimensions/)).toBeInTheDocument();
    await waitFor(() => expect(snippet()).toContain("/v1/embeddings"));
    expect(fake.callsTo("POST", /^\/playground\/embed$/)[0]?.body).toMatchObject({
      key_id: "key_1", model: "ollama/text-embed", input: "How do I rotate an API key?",
    });
  });

  it("picks the kind from capabilities, then the name", () => {
    expect(modelKind("text-embedding-3-small")).toBe("embeddings");
    expect(modelKind("x", ["embeddings"])).toBe("embeddings");
    expect(modelKind("embed-x", ["chat"])).toBe("chat");
    expect(modelKind("gpt-5.6")).toBe("chat");
  });
});
