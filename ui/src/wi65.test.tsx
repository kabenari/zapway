import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser, key, limitPolicy } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const member = { ...adminUser, id: "usr_member", email: "owner@example.com", role: "member" as const };

describe("policies (WI-65)", () => {
  it("asks before an edit changes keys", async () => {
    const { user, fake } = await renderApp("/policies", { state: { limitPolicies: [limitPolicy({ key_count: 3 })] } });
    await user.click(await screen.findByRole("button", { name: "Edit tier-1" }));
    const form = screen.getByRole("form", { name: "Edit tier-1" });
    await user.clear(within(form).getByLabelText("Requests per minute"));
    await user.type(within(form).getByLabelText("Requests per minute"), "10");
    await user.click(within(form).getByRole("button", { name: "Save policy" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("This changes the limits of 3 keys.");
    expect(fake.callsTo("PUT", /limit-policies/)).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(fake.callsTo("PUT", /limit-policies/)).toHaveLength(1));
    expect(fake.callsTo("PUT", /limit-policies/)[0]?.body).toMatchObject({ rate_limits: { rpm: 10, tpm: 0 } });
  });

  it("creates a shared policy", async () => {
    const { user, fake } = await renderApp("/policies");
    await user.click(await screen.findByRole("button", { name: "New policy" }));
    const form = await screen.findByRole("form", { name: "New policy" });
    await user.type(within(form).getByLabelText("Policy name"), "tier-2");
    await user.selectOptions(within(form).getByLabelText("Budget counts"), "shared");
    await user.click(within(form).getByLabelText("No limit on models"));
    await user.click(within(form).getByLabelText("No limit on requests per minute"));
    await user.click(within(form).getByLabelText("No limit on tokens per minute"));
    await user.type(within(form).getByLabelText("Budget, monthly (USD)"), "50");
    await user.click(within(form).getByRole("button", { name: "Create policy" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/limit-policies$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/limit-policies$/)[0]?.body).toMatchObject({
      name: "tier-2",
      budget_mode: "shared",
      budgets: [{ period: "monthly", limit_usd: 50 }],
    });
  });

  it("gives a member their key page, where they can ask but not change", async () => {
    const { user, fake, app } = await renderApp("/overview", {
      state: {
        user: member,
        keys: [key({ user_id: member.id, policy_id: "lpol_1" })],
        limitPolicies: [limitPolicy({ key_count: null }), limitPolicy({ id: "lpol_2", name: "tier-2", key_count: null })],
      },
    });
    await waitFor(() => expect(app.router.state.location.pathname).toBe("/keys"));
    expect(screen.queryByRole("button", { name: "Create key" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Policies" })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("link", { name: "ci" }));
    const budgets = await screen.findByRole("table", { name: "Budgets" });
    expect(budgets).toHaveTextContent("$30.0000");
    expect(screen.queryByRole("button", { name: /Settings for/ })).not.toBeInTheDocument();

    const form = screen.getByRole("form", { name: "Ask for another policy" });
    await within(form).findByRole("option", { name: "tier-2" });
    await user.selectOptions(within(form).getByLabelText("Policy"), "lpol_2");
    await user.type(within(form).getByLabelText("Reason"), "load test");
    await user.click(within(form).getByRole("button", { name: "Send request" }));
    const list = await screen.findByRole("list", { name: "Policy requests" });
    expect(list).toHaveTextContent("asks for tier-2 on ci: load test (pending)");
    expect(within(list).queryByRole("button")).not.toBeInTheDocument();
    expect(fake.callsTo("PATCH", /keys/)).toHaveLength(0);
    expect(fake.callsTo("GET", /^\/keys\/key_1\/usage$/).length).toBeGreaterThan(0);
  });

  it("lets an admin approve a request", async () => {
    const request = {
      id: "preq_1", key_id: "key_1", key_name: "ci", policy_id: "lpol_1", policy_name: "tier-1", requested_by: member.id,
      requester: member.email, reason: "more", status: "pending" as const, decided_by: "", note: "",
      created_at: "2026-06-01T12:00:00Z", decided_at: null,
    };
    const { user, fake } = await renderApp("/policies", { state: { policyRequests: [request] } });
    await user.click(await screen.findByRole("button", { name: "Approve ci" }));
    await waitFor(() => expect(fake.callsTo("POST", /approve$/)).toHaveLength(1));
  });
});
