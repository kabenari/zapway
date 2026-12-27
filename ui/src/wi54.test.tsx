import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

describe("provider budgets", () => {
  it("creates a budget limited to one provider", async () => {
    const { user, fake } = await renderApp("/policies", { state: { providers: [provider({ id: "prov_1", name: "Azure" })] } });
    await user.click(await screen.findByRole("button", { name: "New provider budget" }));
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
});
