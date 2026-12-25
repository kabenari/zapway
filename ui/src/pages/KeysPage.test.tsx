import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { key } from "@/test/fakeApi";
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

  it("shows the plaintext once, copies it, then forgets it", async () => {
    const { user, fake, app } = await renderApp("/keys");
    const write = vi.spyOn(navigator.clipboard, "writeText");
    await user.click(await screen.findByRole("button", { name: "Create key" }));
    await user.type(await screen.findByLabelText("Name"), "ci");
    await user.type(screen.getByLabelText("Expires (optional)"), "2099-01-02T03:04");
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
