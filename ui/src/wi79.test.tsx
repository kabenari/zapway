import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderApp } from "@/test/render";

describe("your own checks", () => {
  it("records only at first, needs a failure setting and asks before switching on", async () => {
    const { user, fake } = await renderApp("/guardrails");
    const own = await screen.findByRole("list", { name: "Your own checks" });
    await user.click(await within(own).findByRole("button", { name: "Set up Your own web service" }));
    const form = await screen.findByRole("form", { name: "New guardrail" });
    expect(within(form).getByRole("radio", { name: "Record only (start here)" })).toBeChecked();
    expect(within(form).getByRole("radio", { name: "Block" })).not.toBeChecked();
    expect(within(form).getByRole("radio", { name: "Allow" })).not.toBeChecked();
    await user.type(within(form).getByLabelText("Address"), "https://hooks.example.com/check");
    await user.type(within(form).getByLabelText("Credential"), "Bearer t0p");
    expect(within(form).getByText("Text is sent to: hooks.example.com")).toBeInTheDocument();
    expect(within(form).getByRole("button", { name: "Try it (calls the real service)" })).toBeInTheDocument();
    await user.click(within(form).getByRole("button", { name: "Save guardrail" }));
    expect(within(form).getByRole("alert")).toHaveTextContent("Choose what happens when the check fails.");
    await user.click(within(form).getByRole("radio", { name: "Act on the verdict" }));
    expect(within(form).getByRole("checkbox", { name: "Hold a streamed reply back until it is checked" })).toBeChecked();
    await user.click(within(form).getByRole("radio", { name: "Block" }));
    await user.click(within(form).getByRole("button", { name: "Save guardrail" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/guardrails$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/guardrails$/)[0]?.body).toEqual({
      name: "Your own web service",
      template: "custom",
      targets: [],
      secrets: { secret: "Bearer t0p" },
      check: {
        kind: "webhook", on: "both", mode: "act", on_error: "block", timeout_ms: 5000, hold: true,
        allow_zero_retention: false, settings: { url: "https://hooks.example.com/check" },
      },
    });
    const table = await screen.findByRole("table", { name: "Guardrails" });
    await user.click(within(table).getByRole("switch", { name: "Switch on Your own web service" }));
    const confirm = await screen.findByRole("dialog");
    expect(confirm).toHaveTextContent("Text is sent to: hooks.example.com. Keys covered: Nowhere yet.");
    expect(fake.callsTo("PATCH", /^\/guardrails\//)).toHaveLength(0);
    await user.click(within(confirm).getByRole("button", { name: "Switch on" }));
    await waitFor(() => expect(fake.callsTo("PATCH", /^\/guardrails\//)[0]?.body).toEqual({ enabled: true }));
  });
});
