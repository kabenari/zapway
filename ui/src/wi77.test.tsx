import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const member = { ...adminUser, id: "usr_member", email: "owner@example.com", role: "member" as const };

const run = {
  id: "bench_1", team_id: "team_1", dataset_id: "ds_1", dataset_name: "support", dataset_version: 2, key_id: "key_1",
  created_by: "someone_else", created_at: "2026-06-01T12:00:00Z", status: "partial", stop_reason: "cost_cap",
  models: ["p/a", "p/b"], scorer: "judge", cost_cap_usd: 1, estimate_usd: 0.5,
  settings: { models: ["p/a", "p/b"], max_output_tokens: 100, scorer: "judge", judge_model: "p/j" },
  calls_done: 1, calls_total: 2,
  report: {
    compared_rows: 0, winner: "", verdict: "no clear winner", cost_usd: 0.00002, judge_cost_usd: 0.00001, unconfirmed_usd: 0,
    models: ["p/a", "p/b"].map((model, i) => ({
      model, current: i === 0, answered: 1 - i, errors: 0, interrupted: 0, quality: null, cost_usd: 0.00001,
      latency_avg_ms: 5, latency_p95_ms: 5, prompt_tokens: 10, completion_tokens: 5,
    })),
    rows: [{ prompt: "say pong", expected: "", cells: [
      { status: "done", answer: "pong", score: 0.5, error_code: "", cost_usd: 0.00001, latency_ms: 5 },
      { status: "pending", answer: "", score: null, error_code: "", cost_usd: 0, latency_ms: 0 },
    ] }],
  },
};

const fake = (inner: typeof fetch): typeof fetch => async (input, init) => {
  const req = new Request(input as RequestInfo, init);
  const path = new URL(req.url).pathname.replace("/api/v1", "");
  if (path === "/benchmarks/bench_1") return json(run);
  return inner(req);
};

describe("benchmarks (WI-77)", () => {
  it("shows a member a shared report with its stop reason, judge and no clear winner", async () => {
    await renderApp("/benchmarks/bench_1", { wrapFetch: fake, state: { user: member } });
    expect(await screen.findByText("No clear winner")).toBeInTheDocument();
    await waitFor(() => expect(screen.getByRole("table", { name: "Models compared" })).toHaveTextContent("(current)"));
    expect(screen.getByText(/version 2\. Scored by AI judge \(p\/j\)/)).toBeInTheDocument();
    expect(screen.getByText(/reached its cost cap/)).toBeInTheDocument();
    // Someone else's run: nothing to delete, and nothing anywhere to switch a model.
    expect(screen.queryByRole("button", { name: "Delete" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /switch|apply|use this model/i })).not.toBeInTheDocument();
  });
});
