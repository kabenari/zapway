import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Credential, Model } from "@/api/queries";
import { provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const cred: Credential = {
  id: "cred_1",
  provider_id: "prov_1",
  label: "primary",
  weight: 2,
  enabled: true,
  key_version: 1,
  created_at: "2026-06-01T12:00:00Z",
  updated_at: "2026-06-01T12:00:00Z",
};
const model: Model = {
  id: "mod_1",
  provider_id: "prov_1",
  name: "llama3.2",
  slug: "ollama/llama3.2",
  upstream_id: "llama3.2",
  pricing_override: {},
  capabilities: [],
  enabled: true,
  created_at: "2026-06-01T12:00:00Z",
  updated_at: "2026-06-01T12:00:00Z",
};
const base = { providers: [provider()], credentials: [cred], models: [model] };

describe("ProviderDetailPage", () => {
  it("asks for every secret again when the host changes", async () => {
    const { user, fake } = await renderApp("/providers/prov_1", { state: base });
    await user.click(await screen.findByText("Settings", { selector: "summary" }));
    const form = screen.getByRole("form", { name: "Provider settings" });
    expect(within(form).queryByLabelText("API key")).not.toBeInTheDocument();
    const url = within(form).getByLabelText("Base URL");
    await user.clear(url);
    await user.type(url, "https://other.example.test/v1");
    await user.click(within(form).getByRole("button", { name: "Save settings" }));
    expect(fake.callsTo("PATCH", /^\/providers\/prov_1$/)).toHaveLength(0);
    await user.type(within(form).getByLabelText("API key"), "sk-test-again");
    await user.click(within(form).getByRole("button", { name: "Save settings" }));
    await waitFor(() => expect(fake.callsTo("PATCH", /^\/providers\/prov_1$/)).toHaveLength(1));
    expect(fake.callsTo("PATCH", /^\/providers\/prov_1$/)[0]?.body).toMatchObject({ credentials: [{ id: "cred_1", secret: "sk-test-again" }] });
  });

  it("has no secret column, and clears the secret after adding a credential", async () => {
    const { user, fake } = await renderApp("/providers/prov_1", { state: base });
    const table = await screen.findByRole("table", { name: "Credentials" });
    const headers = within(table).getAllByRole("columnheader").map((h) => h.textContent);
    expect(headers).toEqual(["Label", "Weight", "Enabled", "Key version", "Actions"]);
    expect(within(table).getByText("primary")).toBeInTheDocument();

    const secret = await screen.findByLabelText("API key");
    expect(secret).toHaveAttribute("type", "password");
    await user.type(secret, "sk-test-not-real");
    await user.click(screen.getByRole("button", { name: "Add credential" }));
    await waitFor(() => expect(fake.callsTo("POST", /credentials$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /credentials$/)[0]?.body).toEqual({ label: "default", secret: "sk-test-not-real", weight: 1 });
    await waitFor(() => expect(screen.getByLabelText("API key")).toHaveValue(""));
    expect(document.body.innerHTML).not.toContain("sk-test-not-real");
    expect(await within(table).findByText("default")).toBeInTheDocument();
  });

  it("omits a blank upstream id and shows the slug as <provider>/<name>", async () => {
    const { user, fake } = await renderApp("/providers/prov_1", { state: base });
    await screen.findByRole("table", { name: "Models" });
    await user.type(screen.getByLabelText("Model name"), "qwen2.5");
    await user.click(screen.getByRole("button", { name: "Add model" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/models$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/models$/)[0]?.body).toEqual({ provider_id: "prov_1", name: "qwen2.5" });
    expect(await screen.findByText("ollama/qwen2.5")).toBeInTheDocument();
    expect(screen.getByText("ollama/llama3.2")).toBeInTheDocument();
  });

  it("filters models by provider", async () => {
    const { fake } = await renderApp("/providers/prov_1", { state: base });
    await screen.findByRole("table", { name: "Models" });
    expect(fake.callsTo("GET", /^\/models$/).map((c) => c.query.get("provider_id"))).toContain("prov_1");
  });

  it("asks before deleting a model and a credential", async () => {
    const { user, fake } = await renderApp("/providers/prov_1", { state: base });
    await user.click(await screen.findByRole("button", { name: "Delete model llama3.2" }));
    expect(fake.callsTo("DELETE", /models/)).toHaveLength(0);
    await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(fake.callsTo("DELETE", /^\/models\/mod_1$/)).toHaveLength(1));

    await user.click(screen.getByRole("button", { name: "Delete credential primary" }));
    expect(fake.callsTo("DELETE", /credentials/)).toHaveLength(0);
    await user.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(fake.callsTo("DELETE", /credentials\/cred_1$/)).toHaveLength(1));
  });
});
