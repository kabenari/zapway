import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

describe("skills on a key (WI-70)", () => {
  it("shows what runs when, why not, and sets whether the key may use skills", async () => {
    const sent: { call: string; body: string }[] = [];
    const trigger = {
      id: "strg_1", skill_id: "skill_1", skill_name: "triage", model: "p/m", kind: "calls", every_calls: 1000, every_minutes: 0, finding: "",
      input: "x", max_cost_usd: 0.5, min_gap_minutes: 5, notify: true, org_wide: false, created_by: "usr_1", calls: 12,
      next_at: null, last_run_at: null, last_run_id: "", note: "the skill has no approved version",
    };
    const wrapFetch =
      (inner: typeof fetch): typeof fetch =>
      async (input, init) => {
        const req = new Request(input as RequestInfo, init);
        const path = new URL(req.url).pathname.replace("/api/v1", "");
        if (path === "/keys/key_1/skill-triggers") return json({ data: [trigger], blocked: "", skills_allowed: null });
        if (path === "/keys/key_1/skills-allowed") {
          sent.push({ call: req.method, body: await req.text() });
          return new Response(null, { status: 204 });
        }
        if (path === "/keys/key_1") return json({ id: "key_1", name: "app", prefix: "gw-x", disabled: false, expires_at: null });
        return inner(req);
      };
    const { user } = await renderApp("/keys/key_1", { wrapFetch, state: { user: adminUser } });
    const table = await screen.findByRole("table", { name: "Attached skills" });
    expect(table).toHaveTextContent("every 1,000 calls (12 counted)");
    expect(table).toHaveTextContent("no approved version");
    const section = screen.getByRole("region", { name: "Skills" });
    expect(within(section).getByRole("button", { name: "Attach a skill" })).toBeInTheDocument();
    await user.selectOptions(within(section).getByLabelText("May this key use skills?"), "true");
    await waitFor(() => expect(sent).toEqual([{ call: "PUT", body: '{"allowed":true}' }]));
  });
});
