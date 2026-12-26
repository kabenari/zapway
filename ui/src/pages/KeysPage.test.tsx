import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { key, limitPolicy } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const PLAINTEXT = "gw-PLAINTEXT-ONLY-ONCE";

describe("KeysPage", () => {
  it("shows Active, Disabled and Expired", async () => {
    await renderApp("/keys", {
      state: {
        keys: [
          key({ id: "k1", name: "live" }),
          key({ id: "k2", name: "off", disabled: true }),
          key({ id: "k3", name: "old", expires_at: "2020-01-01T00:00:00Z" }),
          key({ id: "k4", name: "theirs", user_id: "usr_other" }),
        ],
      },
    });
    const table = await screen.findByRole("table", { name: "Keys" });
    const row = (name: string) => within(table).getByText(name).closest("tr") as HTMLElement;
    expect(within(row("live")).getByText("Active")).toBeInTheDocument();
    expect(within(row("off")).getByText("Disabled")).toBeInTheDocument();
    expect(within(row("old")).getByText("Expired")).toBeInTheDocument();
    expect(within(row("live")).getByText("you")).toBeInTheDocument();
    expect(within(row("theirs")).getByText("usr_other")).toBeInTheDocument();
    expect(within(row("live")).getByText("gw-abcd")).toBeInTheDocument();
  });

  it("requires a name", async () => {
    const { user, fake } = await renderApp("/keys");
    await user.click(await screen.findByRole("button", { name: "Create key" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Enter a name.");
    expect(fake.callsTo("POST", /^\/keys$/)).toHaveLength(0);
  });

  it("creates a key by picking a policy alone", async () => {
    const { user, fake } = await renderApp("/keys", { state: { limitPolicies: [limitPolicy()] } });
    await user.click(await screen.findByRole("button", { name: "Create key" }));
    const dialog = await screen.findByRole("dialog");
    for (const gone of ["Requests per minute", "Tokens per minute", "Allowed models", "Budget, monthly (USD)", "Request logging"]) {
      expect(within(dialog).queryByLabelText(gone)).not.toBeInTheDocument();
    }
    const create = () => user.click(within(dialog).getByRole("button", { name: "Create" }));
    await user.type(within(dialog).getByLabelText("Name"), "ci");
    await create();
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Pick a policy.");
    await within(dialog).findByRole("option", { name: "tier-1" });
    await user.selectOptions(within(dialog).getByLabelText("Policy"), "lpol_1");
    await create();
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Expiry: pick a date");
    await user.click(within(dialog).getByLabelText("No limit on expiry"));
    await create();
    await waitFor(() => expect(fake.callsTo("POST", /^\/keys$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/keys$/)[0]?.body).toEqual({ name: "ci", policy_id: "lpol_1", expires_at: null });
  });

  it("gives a key without limits a policy from its settings", async () => {
    const { user, fake } = await renderApp("/keys", { state: { keys: [key({ has_limits: false })], limitPolicies: [limitPolicy()] } });
    expect(await screen.findByText("No limits: refused")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Settings for ci" }));
    const dialog = await screen.findByRole("dialog");
    await within(dialog).findByRole("option", { name: "tier-1" });
    await user.selectOptions(within(dialog).getByLabelText("Policy"), "lpol_1");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(fake.callsTo("PATCH", /^\/keys\/key_1$/)[0]?.body).toEqual({ policy_id: "lpol_1" });
    expect(fake.callsTo("PUT", /keys/)).toHaveLength(0);
  });

  it("shows the plaintext once, copies it, then forgets it", async () => {
    const { user, fake, app } = await renderApp("/keys", { state: { limitPolicies: [limitPolicy()] } });
    const write = vi.spyOn(navigator.clipboard, "writeText");
    await user.click(await screen.findByRole("button", { name: "Create key" }));
    await user.type(await screen.findByLabelText("Name"), "ci");
    await user.type(screen.getByLabelText("Expires"), "2099-01-02T03:04");
    await screen.findByRole("option", { name: "tier-1" });
    await user.selectOptions(screen.getByLabelText("Policy"), "lpol_1");
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Create" }));

    expect(await screen.findByLabelText("New key")).toHaveTextContent(PLAINTEXT);
    expect(screen.getByText(/It will not be shown again/)).toBeInTheDocument();
    const body = fake.callsTo("POST", /^\/keys$/)[0]?.body as { name: string; expires_at: string };
    expect(body.name).toBe("ci");
    expect(body.expires_at).toMatch(/^2099-01-0\dT\d\d:\d\d:00\.000Z$/);

    await user.click(screen.getByRole("button", { name: "Copy" }));
    expect(write).toHaveBeenCalledWith(PLAINTEXT);

    await user.click(screen.getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByLabelText("New key")).not.toBeInTheDocument());
    expect(document.body.textContent).not.toContain(PLAINTEXT);
    const cached = JSON.stringify({
      q: app.queryClient.getQueryCache().getAll().map((q) => q.state.data),
      m: app.queryClient.getMutationCache().getAll().map((m) => m.state.data),
    });
    expect(cached).not.toContain(PLAINTEXT);
    // The new key is listed by its display prefix only.
    expect(await screen.findByText("gw-newk")).toBeInTheDocument();
  });

  it("disable sends disabled: true", async () => {
    const { user, fake } = await renderApp("/keys", { state: { keys: [key()] } });
    await user.click(await screen.findByRole("button", { name: "Disable ci" }));
    await waitFor(() => expect(fake.callsTo("PATCH", /^\/keys\/key_1$/)).toHaveLength(1));
    expect(fake.callsTo("PATCH", /^\/keys\/key_1$/)[0]?.body).toEqual({ disabled: true });
    expect(await screen.findByRole("button", { name: "Enable ci" })).toBeInTheDocument();
  });

  it("delete asks for confirmation", async () => {
    const { user, fake } = await renderApp("/keys", { state: { keys: [key()] } });
    await user.click(await screen.findByRole("button", { name: "Delete ci" }));
    const dialog = await screen.findByRole("dialog");
    expect(fake.callsTo("DELETE", /keys/)).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(fake.callsTo("DELETE", /^\/keys\/key_1$/)).toHaveLength(1));
    expect(await screen.findByText(/No keys yet/)).toBeInTheDocument();
  });
});
