import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const version = { number: 1, author_id: "usr_1", status: "approved", note: "", description: "d", allowed_tools: [], files: [], skill_md: "x", created_at: "2027-01-01T00:00:00Z" };
const skill = { id: "skill_1", name: "triage", description: "d", owner_id: "usr_1", latest_version: 1, latest_status: "approved", approved_version: 1 };
const run = {
  id: "srun_1", skill_id: "skill_1", skill_name: "triage", version: 1, key_id: "key_1", model: "p/m", created_by: "usr_1", source: "manual",
  trigger_id: "", status: "stopped", stop_reason: "cost_cap", cached: false, tools_used: ["usage_summary"], cost_usd: 0.25, max_cost_usd: 0.5,
  prompt_tokens: 10, completion_tokens: 5, created_at: "2027-01-01T00:00:00Z", finished_at: null,
};

describe("skill runs (WI-69)", () => {
  it("shows the history, and a run's steps and why it stopped", async () => {
    const wrapFetch =
      (inner: typeof fetch): typeof fetch =>
      async (input, init) => {
        const req = new Request(input as RequestInfo, init);
        const path = new URL(req.url).pathname.replace("/api/v1", "");
        if (path === "/skills") return json({ data: [skill] });
        if (path === "/skills/skill_1") return json({ ...skill, versions: [version] });
        if (path === "/skill-runs") return json({ data: [run] });
        if (path === "/skill-runs/srun_1") {
          const step = { seq: 1, kind: "tool", name: "usage_summary", status: "done", text: "", arguments: "{}", result: "{}", cost_usd: 0, tokens: 0 };
          return json({ run, input: "in", output: "", steps: [step] });
        }
        return inner(req);
      };
    const { user } = await renderApp("/skills", { wrapFetch, state: { user: adminUser } });
    await user.click(await screen.findByRole("button", { name: "triage" }));
    const history = await screen.findByRole("table", { name: "Run history" });
    expect(within(history).getByText("usage_summary")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Run skill" })).toBeDisabled();
    await user.click(within(history).getAllByRole("button")[0]!);
    const view = await screen.findByRole("region", { name: "Run" });
    await waitFor(() => expect(within(view).getByRole("status")).toHaveTextContent("could pass its cost limit"));
    expect(within(view).getByRole("list", { name: "Steps" })).toHaveTextContent("usage_summary");
  });
});
