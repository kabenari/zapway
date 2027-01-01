import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Credential } from "@/api/queries";
import { provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const cred: Credential = {
  id: "cred_1",
  provider_id: "prov_1",
  label: "primary",
  weight: 1,
  enabled: true,
  key_version: 1,
  created_at: "2026-06-01T12:00:00Z",
  updated_at: "2026-06-01T12:00:00Z",
};
const base = { providers: [provider()], credentials: [cred] };

describe("provider limits", () => {
  it("shows usage against each limit", async () => {
    await renderApp("/providers/prov_1", {
      state: {
        ...base,
        providerLimits: {
          prov_1: { budget_usd: 20, budget_period: "monthly", spent_usd: 5 },
          cred_1: { rpm: 60, used_requests: 60, full: "rpm" },
        },
      },
    });
    const table = await screen.findByRole("table", { name: "Provider limits" });
    expect(within(table).getByText("$5.00 of $20.00 monthly")).toBeInTheDocument();
    const key = within(table).getByRole("row", { name: /Key primary/ });
    expect(within(key).getByText("60 of 60")).toBeInTheDocument();
    expect(within(key).getByText("Requests used up")).toBeInTheDocument();
  });

  it("saves the limits of one key", async () => {
    const { user, fake } = await renderApp("/providers/prov_1", { state: base });
    await user.click(await screen.findByRole("button", { name: "Edit limits of Key primary" }));
    const form = screen.getByRole("form", { name: "Limits" });
    await user.type(within(form).getByLabelText("Requests per minute"), "30");
    await user.type(within(form).getByLabelText("Budget (USD)"), "2.5");
    await user.click(within(form).getByRole("button", { name: "Save limits" }));
    await waitFor(() => expect(fake.callsTo("PUT", /\/credentials\/cred_1\/limits$/)).toHaveLength(1));
    expect(fake.callsTo("PUT", /limits$/)[0]?.body).toEqual({ rpm: 30, tpm: 0, budget_usd: 2.5, budget_period: "monthly" });
    expect(await screen.findByText("0 of 30")).toBeInTheDocument();
  });
});
