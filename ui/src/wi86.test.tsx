import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { LogEntry } from "@/api/logs";
import { provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const base = { providers: [provider()] };
const section = () => screen.findByRole("region", { name: "Commitment or credit" });

describe("provider commitment", () => {
  it("shows the estimate, its warnings and what is counted", async () => {
    await renderApp("/providers/prov_1", {
      state: {
        ...base,
        commitments: {
          prov_1: {
            kind: "credit", amount_usd: 100, used_before_usd: 0, used_usd: 95, per_day_usd: 5,
            starts_at: "2026-01-01T00:00:00Z", ends_at: "2027-01-01T00:00:00Z", warnings: ["nearly_used"],
          },
        },
      },
    });
    const card = await section();
    expect(await within(card).findByText("Credit of $100.00, 2026-01-01 to 2026-12-31")).toBeInTheDocument();
    expect(within(card).getByText(/Used \(estimate\): \$95\.00/)).toBeInTheDocument();
    expect(within(card).getByText("90% or more of the credit is used.")).toBeInTheDocument();
    expect(within(card).getByText("Only calls through this gateway are counted.")).toBeInTheDocument();
  });

  it("adds one, with the last day included, and removes it", async () => {
    const { user, fake } = await renderApp("/providers/prov_1", { state: base });
    await user.click(await screen.findByRole("button", { name: "Add commitment" }));
    const form = screen.getByRole("form", { name: "Commitment" });
    await user.type(within(form).getByLabelText("Amount (USD)"), "500");
    await user.type(within(form).getByLabelText("First day"), "2026-01-01");
    await user.type(within(form).getByLabelText("Last day"), "2026-03-31");
    await user.click(within(form).getByRole("button", { name: "Save commitment" }));
    await waitFor(() => expect(fake.callsTo("PUT", /\/commitment$/)).toHaveLength(1));
    expect(fake.callsTo("PUT", /\/commitment$/)[0]?.body).toEqual({
      kind: "commitment", amount_usd: 500, used_before_usd: 0,
      starts_at: "2026-01-01T00:00:00Z", ends_at: "2026-04-01T00:00:00.000Z",
    });
    await user.click(await screen.findByRole("button", { name: "Remove commitment" }));
    await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: /Delete|Confirm|Remove/ }));
    expect(await screen.findByText("None set.")).toBeInTheDocument();
  });
});

describe("headroom config", () => {
  it("offers the strategy with weights and a saver model", async () => {
    const { user, fake } = await renderApp("/configs", { state: base });
    await user.click(await screen.findByRole("button", { name: /New config/ }));
    await user.type(screen.getByLabelText("Name"), "h");
    await user.selectOptions(screen.getByLabelText("Root type"), "group");
    await user.selectOptions(screen.getByLabelText("Root strategy"), "headroom");
    await user.type(screen.getByLabelText("Root.1 model"), "a/one");
    await user.type(screen.getByLabelText("Root.1 weight"), "2");
    await user.type(screen.getByLabelText("Root saver model"), "a/small");
    await user.click(screen.getByRole("button", { name: /Save|Create/ }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/configs$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/configs$/)[0]?.body).toEqual({
      name: "h",
      body: { strategy: { mode: "headroom", saver: { model: "a/small", at_percent: 80 } }, targets: [{ model: "a/one", weight: 2 }] },
    });
  });
});

describe("log detail", () => {
  it("says why the model was picked in plain words", async () => {
    const entry: LogEntry = {
      trace_id: "0123456789abcdef", time: "2026-06-01T00:00:00Z", surface: "chat_completions", key_id: "", user_id: "",
      team_id: "", provider: "mock", model: "m", stream: false, status: 200, outcome: "ok", error_kind: "", input_tokens: 1,
      output_tokens: 1, cost_usd: 0, latency_ms: 1, ttfb_ms: 0, attempts: 1, fallbacks: 0, route_reason: "commitment", tags: {},
    };
    const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
    const { user } = await renderApp("/logs", {
      wrapFetch: (inner) =>
        (async (input: Request) => {
          const path = new URL(input.url).pathname;
          if (path === "/api/v1/logs") return json({ data: [entry], next_after: null, sink_configured: true });
          if (path === `/api/v1/logs/${entry.trace_id}`) return json({ ...entry, request: "", response: "" });
          return inner(input);
        }) as typeof fetch,
    });
    await user.click(await screen.findByRole("button", { name: `Open ${entry.trace_id}` }));
    expect(await screen.findByText("Provider with committed money")).toBeInTheDocument();
  });
});
