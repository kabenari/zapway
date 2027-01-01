import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { components } from "@/api/schema";
import { key } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const guardrail = (over: Partial<components["schemas"]["NamedGuardrail"]> = {}): components["schemas"]["NamedGuardrail"] => ({
  id: "grl_1",
  name: "Secrets",
  template: "secrets",
  rules: [{ type: "secrets", action: "audit" }],
  enabled: false,
  targets: [],
  hits_7d: 4,
  created_at: "2026-06-01T12:00:00Z",
  updated_at: "2026-06-01T12:00:00Z",
  ...over,
});

describe("guardrails", () => {
  it("offers ready-made ones as off and saves one recording only, tried first", async () => {
    const { user, fake } = await renderApp("/guardrails");
    const ready = await screen.findByRole("list", { name: "Ready-made guardrails" });
    expect(await within(ready).findByText("Off")).toBeInTheDocument();
    expect(within(ready).getByText("Does not catch: Passwords.")).toBeInTheDocument();
    await user.click(within(ready).getByRole("button", { name: "Set up Keys and secrets" }));
    const form = await screen.findByRole("form", { name: "New guardrail" });
    expect(within(form).getByRole("radio", { name: "Record only" })).toBeChecked();
    await user.click(within(form).getByRole("checkbox", { name: "The whole organisation" }));
    await user.type(within(form).getByLabelText("Sample text"), "a key b");
    await user.click(within(form).getByRole("button", { name: "Try it" }));
    expect(await within(form).findByText("a [REDACTED_SECRET] b")).toBeInTheDocument();
    await user.click(within(form).getByRole("button", { name: "Save guardrail" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/guardrails$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/guardrails$/)[0]?.body).toEqual({
      name: "Keys and secrets",
      template: "secrets",
      rules: [{ type: "secrets", action: "audit" }],
      targets: [{ scope: "org", scope_id: "" }],
    });
    expect(await screen.findByRole("table", { name: "Guardrails" })).toBeInTheDocument();
  });

  it("switches one on, shows its hits and deletes it", async () => {
    const { user, fake } = await renderApp("/guardrails", { state: { guardrails: [guardrail()] } });
    const table = await screen.findByRole("table", { name: "Guardrails" });
    expect(within(table).getByText("Nowhere yet")).toBeInTheDocument();
    await user.click(within(table).getByRole("switch", { name: "Switch on Secrets" }));
    await waitFor(() => expect(fake.callsTo("PATCH", /^\/guardrails\/grl_1$/)[0]?.body).toEqual({ enabled: true }));
    await user.click(within(table).getByRole("button", { name: "Secrets" }));
    expect(await screen.findByRole("table", { name: "Requests it matched, last 30 days, as a table" })).toHaveTextContent("6 (1 blocked, 2 hidden, 3 recorded)");
    const form = screen.getByRole("form", { name: "Edit Secrets" });
    expect(form).toHaveTextContent("Does not catch: Passwords.");
    await user.click(within(form).getByRole("radio", { name: "Block" }));
    await user.click(within(form).getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(fake.callsTo("PATCH", /^\/guardrails\/grl_1$/)[1]?.body).toEqual({ name: "Secrets", targets: [], rules: [{ type: "secrets", action: "block" }] }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await user.click(screen.getByRole("button", { name: "Delete Secrets" }));
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(fake.callsTo("DELETE", /^\/guardrails\/grl_1$/)).toHaveLength(1));
  });

  it("are listed on a key with where they are set", async () => {
    await renderApp("/keys/key_1", { state: { keys: [key()], guardrails: [guardrail({ enabled: true })] } });
    const list = await screen.findByRole("list", { name: "Guardrails" });
    expect(list).toHaveTextContent("Secrets");
    expect(list).toHaveTextContent("Set on the organisation Acme");
  });
});
