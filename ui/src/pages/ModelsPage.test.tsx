import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Model } from "@/api/queries";
import { renderApp } from "@/test/render";

const model = (id: string, slug: string): Model => ({
  id, provider_id: "prov_1", name: slug.split("/")[1] ?? slug, slug, upstream_id: slug, pricing_override: {}, capabilities: [], enabled: true,
  created_at: "2026-06-01T12:00:00Z", updated_at: "2026-06-01T12:00:00Z",
});

describe("model deployments (WI-53)", () => {
  it("creates a name over two deployments, then deletes it", async () => {
    const { user, fake } = await renderApp("/models", { state: { models: [model("m1", "azure/gpt"), model("m2", "openai/gpt")] } });
    await user.click(await screen.findByRole("button", { name: "New model" }));
    await user.type(screen.getByLabelText("Model name"), "gpt-5.6");
    await screen.findByRole("option", { name: "azure/gpt" });
    await user.selectOptions(screen.getByLabelText("Deployment 1"), "azure/gpt");
    await user.type(screen.getByLabelText("Weight 1"), "3");
    await user.click(screen.getByRole("button", { name: "Add deployment" }));
    await user.selectOptions(screen.getByLabelText("Deployment 2"), "openai/gpt");
    await user.click(screen.getByRole("button", { name: "Save model" }));

    const table = await screen.findByRole("table", { name: "Models" });
    expect(within(table).getByText("azure/gpt (weight 3), openai/gpt")).toBeInTheDocument();
    expect(fake.callsTo("POST", /model-deployments$/)[0]?.body).toEqual({
      name: "gpt-5.6",
      deployments: [{ model: "azure/gpt", weight: 3 }, { model: "openai/gpt" }],
    });

    await user.click(screen.getByRole("button", { name: "Delete gpt-5.6" }));
    await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: /delete|confirm/i }));
    await waitFor(() => expect(screen.getByText("No models yet.")).toBeInTheDocument());
  });
});
