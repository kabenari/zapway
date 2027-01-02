import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { alertChannel } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

describe("alerts page", () => {
  it("adds a webhook channel and shows its signing secret once", async () => {
    const { fake, user } = await renderApp("/alerts");
    await user.click(await screen.findByRole("button", { name: "Add channel" }));
    const form = await screen.findByRole("form", { name: "New channel" });
    await user.click(within(form).getByRole("button", { name: /^Webhook/ }));
    await user.type(within(form).getByLabelText("Name"), "hook");
    await user.type(within(form).getByLabelText("Web address"), "https://example.com/x");
    await user.click(within(form).getByLabelText("Provider down"));
    await user.click(within(form).getByRole("button", { name: "Add channel" }));
    expect(await screen.findByLabelText("Secret value")).toHaveTextContent("whsec_fake_once");
    expect(fake.callsTo("POST", /^\/alert-channels$/)[0]?.body).toEqual({
      type: "webhook", name: "hook", url: "https://example.com/x", kinds: ["provider_down"], team_ids: [],
    });
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(screen.queryByText("whsec_fake_once")).not.toBeInTheDocument();
  });

  it("offers PagerDuty only alerts that end", async () => {
    const { user } = await renderApp("/alerts");
    await user.click(await screen.findByRole("button", { name: "Add channel" }));
    await user.click(screen.getByRole("button", { name: /^PagerDuty/ }));
    expect(screen.getByLabelText("Provider down")).toBeInTheDocument();
    expect(screen.queryByLabelText("Skill run finished")).not.toBeInTheDocument();
  });

  it("shows the real test answer, and never a stored secret when editing", async () => {
    const { fake, user } = await renderApp("/alerts", {
      state: { alertChannels: [alertChannel(), alertChannel({ id: "env:slack", name: "slack", server: true, secrets_set: [] })] },
    });
    await user.click(await screen.findByRole("button", { name: "Test ops" }));
    expect(await screen.findByText("Test failed: answered with status 404")).toBeInTheDocument();
    const server = screen.getByText("Set on the server").closest("tr") as HTMLElement;
    expect(within(server).queryByRole("button")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Edit ops" }));
    const form = await screen.findByRole("form", { name: "Edit channel" });
    expect(within(form).getByLabelText("Web address")).toHaveValue("");
    expect(within(form).getByLabelText("Web address")).toHaveAttribute("placeholder", "Stored. Type to replace.");
    await user.click(within(form).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(fake.callsTo("PATCH", /^\/alert-channels\/alch_1$/)).toHaveLength(1));
    expect(fake.callsTo("PATCH", /^\/alert-channels/)[0]?.body).not.toHaveProperty("url");
  });

  it("asks before making a new signing secret, then shows it once", async () => {
    const { fake, user } = await renderApp("/alerts", { state: { alertChannels: [alertChannel({ type: "webhook" })] } });
    await user.click(await screen.findByRole("button", { name: "New signing secret for ops" }));
    const dialog = await screen.findByRole("dialog", { name: "Make a new signing secret for ops?" });
    expect(fake.callsTo("POST", /signing-secret$/)).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Make new secret" }));
    expect(await screen.findByLabelText("Secret value")).toHaveTextContent("whsec_fake_new");
    expect(fake.callsTo("POST", /^\/alert-channels\/alch_1\/signing-secret$/)).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Done" }));
    expect(screen.queryByText("whsec_fake_new")).not.toBeInTheDocument();
  });

  it("asks before deleting", async () => {
    const { fake, user } = await renderApp("/alerts", { state: { alertChannels: [alertChannel()] } });
    await user.click(await screen.findByRole("button", { name: "Delete ops" }));
    expect(fake.callsTo("DELETE", /^\/alert-channels/)).toHaveLength(0);
    await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(fake.callsTo("DELETE", /^\/alert-channels\/alch_1$/)).toHaveLength(1));
  });

  it("lists deliveries with attempts, next try and reason", async () => {
    const { user } = await renderApp("/alerts", {
      state: {
        alertHistory: [{
          id: "aldl_1", event_id: "alev_1", kind: "provider_down", title: "Provider down", phase: "fired", channel_id: "alch_1",
          channel_name: "ops", channel_type: "slack", status: "pending", attempts: 3, next_at: "2026-06-01T12:05:00Z",
          error: "answered with status 500", created_at: "2026-06-01T12:00:00Z", sent_at: null,
        }],
      },
    });
    await user.click(await screen.findByRole("button", { name: "History" }));
    const row = (await screen.findByText("answered with status 500")).closest("tr") as HTMLElement;
    expect(row).toHaveTextContent("pending");
    expect(row).toHaveTextContent("3");
  });
});

describe("settings page", () => {
  it("locks what the server sets and saves the rest", async () => {
    const { fake, user } = await renderApp("/settings");
    expect(await screen.findByRole("switch", { name: "Model watch" })).toBeDisabled();
    await user.click(screen.getByRole("switch", { name: "Security checks" }));
    await waitFor(() => expect(fake.callsTo("PUT", /^\/settings$/)[0]?.body).toEqual({ security_checks: false }));
    expect(within(screen.getByRole("list", { name: "Server settings" })).getByText("GW_MASTER_KEY")).toBeInTheDocument();
  });

  it("names what a shorter retention deletes before saving it", async () => {
    const { fake, user } = await renderApp("/settings");
    const days = await screen.findByLabelText("Days");
    await user.clear(days);
    await user.type(days, "3");
    await user.click(screen.getByRole("button", { name: "Save" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("This deletes 2 days of request logs, 40 requests.");
    expect(fake.callsTo("PUT", /^\/settings$/)).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Delete and save" }));
    await waitFor(() => expect(fake.callsTo("PUT", /^\/settings$/)[0]?.body).toEqual({ log_retention_days: 3, confirm_delete: true }));
  });
});
