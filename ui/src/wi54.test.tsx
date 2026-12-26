import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { key, provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

describe("shared budgets", () => {
  it("creates a budget limited to one provider", async () => {
    const { user, fake } = await renderApp("/budgets", { state: { providers: [provider({ id: "prov_1", name: "Azure" })] } });
    await user.type(await screen.findByLabelText("Budget name"), "azure cap");
    await screen.findByRole("option", { name: "Azure only" });
    await user.selectOptions(screen.getByLabelText("Counts calls to"), "prov_1");
    await user.type(screen.getByLabelText("Limit, monthly (USD)"), "25");
    await user.click(screen.getByRole("button", { name: "Create budget" }));
    const card = await screen.findByRole("form", { name: "azure cap" });
    expect(card).toHaveTextContent("Counts calls to Azure only. Used by 0 keys.");
    expect(fake.callsTo("POST", /^\/shared-budgets$/)[0]?.body).toEqual({
      name: "azure cap",
      provider_id: "prov_1",
      budgets: [{ period: "monthly", limit_usd: 25 }],
    });
  });

  it("attaches a shared budget to a new key in place of its own", async () => {
    const budget = {
      id: "sbud_1",
      name: "squad",
      provider_id: null,
      budgets: [],
      key_count: 0,
      created_at: "2026-06-01T12:00:00Z",
      updated_at: "2026-06-01T12:00:00Z",
    };
    const { user, fake } = await renderApp("/keys", { state: { keys: [key()], sharedBudgets: [budget] } });
    await user.click(await screen.findByRole("button", { name: "Create key" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Name"), "ci");
    await user.click(within(dialog).getByLabelText("No limit on expiry"));
    await user.click(within(dialog).getByLabelText("No limit on models"));
    await user.click(within(dialog).getByLabelText("No limit on requests per minute"));
    await user.click(within(dialog).getByLabelText("No limit on tokens per minute"));
    await user.click(await within(dialog).findByLabelText("squad"));
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await screen.findByRole("button", { name: /copy/i });
    expect(fake.callsTo("POST", /^\/keys$/)[0]?.body).toMatchObject({ budget_ids: ["sbud_1"] });
    expect(fake.callsTo("POST", /^\/keys$/)[0]?.body).not.toHaveProperty("budgets");
  });
});
