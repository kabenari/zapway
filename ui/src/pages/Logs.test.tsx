import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { LogEntry } from "@/api/logs";
import { key } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const entry: LogEntry = {
  trace_id: "0123456789abcdef",
  time: "2026-06-01T00:00:00Z",
  surface: "chat_completions",
  key_id: "key_1",
  user_id: "",
  team_id: "",
  provider: "mock",
  model: "gpt-test",
  stream: false,
  status: 200,
  outcome: "ok",
  error_kind: "",
  input_tokens: 3,
  output_tokens: 1,
  cost_usd: 0.5,
  latency_ms: 120,
  ttfb_ms: 0,
  attempts: 1,
  fallbacks: 0,
  tags: {},
};

const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

/** render answers the log routes in front of the fake admin API. */
function render(path: string, data: LogEntry[], sink = true) {
  return renderApp(path, {
    wrapFetch: (inner) =>
      (async (input: Request) => {
        const url = new URL(input.url);
        if (url.pathname === "/api/v1/logs") return json({ data, next_after: null, sink_configured: sink });
        if (url.pathname === `/api/v1/logs/${entry.trace_id}`) {
          return json({ ...entry, request: '{"prompt":"<b>hi</b>"}', response: "data: pong" });
        }
        return inner(input);
      }) as typeof fetch,
  });
}

describe("LogsPage", () => {
  it("lists logged requests and shows the bodies of one as text", async () => {
    const { user } = await render("/logs", [entry]);
    await user.click(await screen.findByRole("button", { name: `Open ${entry.trace_id}` }));
    const dialog = await screen.findByRole("dialog");
    expect(await within(dialog).findByLabelText("Request")).toHaveTextContent('"prompt": "<b>hi</b>"');
    expect(within(dialog).getByLabelText("Response")).toHaveTextContent("data: pong");
    expect(dialog.querySelector("b")).toBeNull();
  });

  it("says how to turn tracing on when nothing is logged", async () => {
    await render("/logs", []);
    expect(await screen.findByText("Nothing has been logged.")).toBeInTheDocument();
    expect(screen.getByText(/logged only when tracing is on/)).toBeInTheDocument();
  });

  it("says the log database is missing", async () => {
    await render("/logs", [], false);
    expect(await screen.findByText(/no log database/)).toBeInTheDocument();
  });

  it("saves request logging and zero retention in the key settings", async () => {
    const limits = { allow: ["*"], rate_limits: { rpm: 0, tpm: 0 }, unlimited_budget: true };
    const { user, fake } = await renderApp("/keys", { state: { keys: [key({ name: "k1" })], policy: limits } });
    await user.click(await screen.findByRole("button", { name: "Settings for k1" }));
    await user.selectOptions(await screen.findByLabelText("Request logging"), "on");
    await user.click(screen.getByLabelText(/Zero retention/));
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(fake.state.policy).toEqual({ ...limits, tracing: true, zero_retention: true });
  });
});
