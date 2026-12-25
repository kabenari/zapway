import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { openaiCompat, provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

type Ctx = Awaited<ReturnType<typeof renderApp>>;

async function openDialog(user: Ctx["user"]) {
  await user.click(await screen.findByRole("button", { name: "Add provider" }));
  const dialog = await screen.findByRole("dialog");
  await within(dialog).findByRole("option", { name: "OpenAI-compatible" });
  return dialog;
}

describe("ProvidersPage", () => {
  it("lists providers", async () => {
    await renderApp("/providers", { state: { providers: [provider()] } });
    const table = await screen.findByRole("table", { name: "Providers" });
    expect(within(table).getByText("ollama")).toBeInTheDocument();
    expect(within(table).getByText("openai-compatible")).toBeInTheDocument();
  });

  it("shows an empty state", async () => {
    await renderApp("/providers");
    expect(await screen.findByText(/No providers yet/)).toBeInTheDocument();
  });

  it("Load more sends after", async () => {
    const { user, fake } = await renderApp("/providers", {
      state: { providers: [provider(), provider({ id: "prov_2", slug: "second" })], pageSize: 1 },
    });
    await screen.findByText("ollama");
    expect(screen.queryByText("second")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Load more" }));
    expect(await screen.findByText("second")).toBeInTheDocument();
    expect(fake.callsTo("GET", /^\/providers$/).map((c) => c.query.get("after"))).toEqual([null, "prov_1"]);
  });

  it("creates a provider, then its credential, and clears the secret", async () => {
    const { user, fake } = await renderApp("/providers");
    const dialog = await openDialog(user);
    const secret = within(dialog).getByLabelText("API key");
    expect(secret).toHaveAttribute("type", "password");
    expect(secret).toHaveAttribute("autocomplete", "off");
    await user.type(within(dialog).getByLabelText("Slug"), "my-ollama");
    await user.type(within(dialog).getByLabelText("Name (optional)"), "My Ollama");
    await user.type(within(dialog).getByLabelText("Base URL"), "http://localhost:11434/v1");
    await user.type(secret, "sk-test-not-real");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));

    await waitFor(() => expect(fake.callsTo("POST", /credentials$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/providers$/)[0]?.body).toEqual({
      slug: "my-ollama",
      type: "openai-compatible",
      name: "My Ollama",
      base_url: "http://localhost:11434/v1",
      settings: { auth_mode: "api_key" },
    });
    expect(fake.callsTo("POST", /credentials$/)[0]?.body).toEqual({ label: "default", secret: "sk-test-not-real" });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    // The new provider's page opens, where it is tested and given models.
    expect(await screen.findByRole("heading", { name: "my-ollama" })).toBeInTheDocument();
    await user.click(within(screen.getByRole("navigation", { name: "Main" })).getByRole("link", { name: "Providers" }));
    expect(await screen.findByRole("link", { name: "my-ollama" })).toBeInTheDocument();
    // Reopening shows an empty form: nothing survived the dialog.
    const again = await openDialog(user);
    expect(within(again).getByLabelText("API key")).toHaveValue("");
    expect(document.body.innerHTML).not.toContain("sk-test-not-real");
  });

  it("requires base_url when the manifest says so", async () => {
    const { user, fake } = await renderApp("/providers");
    const dialog = await openDialog(user);
    await user.type(within(dialog).getByLabelText("Slug"), "x");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent("needs a base URL");
    expect(fake.callsTo("POST", /^\/providers$/)).toHaveLength(0);
  });

  it("posts no credential for a mode with no secret field", async () => {
    const none = { ...openaiCompat, auth_modes: [{ id: "none", name: "None", fields: [] }] };
    const { user, fake } = await renderApp("/providers", { state: { types: [none] } });
    const dialog = await openDialog(user);
    expect(within(dialog).queryByLabelText("API key")).not.toBeInTheDocument();
    await user.type(within(dialog).getByLabelText("Slug"), "local");
    await user.type(within(dialog).getByLabelText("Base URL"), "http://localhost:1/v1");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/providers$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/providers$/)[0]?.body).toMatchObject({ settings: { auth_mode: "none" } });
    expect(fake.callsTo("POST", /credentials$/)).toHaveLength(0);
  });

  it("keeps the provider and shows the message when the credential fails", async () => {
    const { user, fake } = await renderApp("/providers");
    fake.fail("POST", /^\/providers\/[^/]+\/credentials$/, 409, "master_key_not_configured", "GW_MASTER_KEY is not set.");
    const dialog = await openDialog(user);
    await user.type(within(dialog).getByLabelText("Slug"), "keep-me");
    await user.type(within(dialog).getByLabelText("Base URL"), "http://localhost:1/v1");
    await user.type(within(dialog).getByLabelText("API key"), "sk-test-not-real");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    expect(await within(dialog).findByText(/GW_MASTER_KEY is not set/)).toBeInTheDocument();
    expect(within(dialog).getByRole("link", { name: "Open provider" })).toBeInTheDocument();
    expect(within(dialog).getByLabelText("API key")).toHaveValue("");
    expect(fake.state.providers.map((p) => p.slug)).toEqual(["keep-me"]);
  });

  it("shows a slug conflict inline", async () => {
    const { user } = await renderApp("/providers", { state: { providers: [provider()] } });
    const dialog = await openDialog(user);
    await user.type(within(dialog).getByLabelText("Slug"), "ollama");
    await user.type(within(dialog).getByLabelText("Base URL"), "http://localhost:1/v1");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    expect(await within(dialog).findByRole("alert")).toHaveTextContent("already exists");
  });

  it("the toggle sends enabled: false", async () => {
    const { user, fake } = await renderApp("/providers", { state: { providers: [provider()] } });
    await user.click(await screen.findByRole("button", { name: "Disable ollama" }));
    await waitFor(() => expect(fake.callsTo("PATCH", /^\/providers\/prov_1$/)).toHaveLength(1));
    expect(fake.callsTo("PATCH", /^\/providers\/prov_1$/)[0]?.body).toEqual({ enabled: false });
    expect(await screen.findByRole("button", { name: "Enable ollama" })).toBeInTheDocument();
  });

  it("delete needs confirmation", async () => {
    const { user, fake } = await renderApp("/providers", { state: { providers: [provider()] } });
    await user.click(await screen.findByRole("button", { name: "Delete ollama" }));
    const dialog = await screen.findByRole("dialog");
    expect(fake.callsTo("DELETE", /providers/)).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(fake.callsTo("DELETE", /providers/)).toHaveLength(0);

    await user.click(screen.getByRole("button", { name: "Delete ollama" }));
    await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(fake.callsTo("DELETE", /^\/providers\/prov_1$/)).toHaveLength(1));
    expect(await screen.findByText(/No providers yet/)).toBeInTheDocument();
  });
});
