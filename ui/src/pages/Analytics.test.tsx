import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { UsageReport, UsageStats } from "@/api/analytics";
import { renderApp } from "@/test/render";

const stats = (cost: number, requests: number, errors = 0): UsageStats => ({
  requests,
  errors,
  input_tokens: 10,
  output_tokens: 20,
  cached_tokens: 0,
  cost_nanousd: cost,
  latency_avg_ms: 100,
  latency_p95_ms: 240,
  limit_rejections: 0,
});

const report = (groups: UsageReport["groups"]): UsageReport => ({
  from: "2026-06-01T00:00:00Z",
  to: "2026-06-02T00:00:00Z",
  totals: stats(3_000_000_000, 8, 2),
  groups,
  truncated: false,
  series: [{ time: "2026-06-01T00:00:00Z", stats: stats(3_000_000_000, 8, 2) }],
  tag_keys: ["env"],
});

/** render answers the analytics routes in front of the fake admin API and records their queries. */
async function render(path: string) {
  const queries: URLSearchParams[] = [];
  const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  const view = await renderApp(path, {
    wrapFetch: (inner) =>
      (async (input: Request) => {
        const url = new URL(input.url);
        if (url.pathname === "/api/v1/analytics/budgets") {
          return json({
            data: [{ scope_type: "org", scope_id: "org_1", label: "Organization", period: "monthly", limit_nanousd: 10_000_000_000, spent_nanousd: 2_500_000_000, reset_at: null }],
          });
        }
        if (url.pathname !== "/api/v1/analytics/usage") return inner(input);
        queries.push(url.searchParams);
        const dim = url.searchParams.get("group_by");
        const groups = dim
          ? [{ dimensions: [{ name: dim, value: `${dim}-a`, label: `${dim} A` }], stats: stats(3_000_000_000, 8, 2), series: [] }]
          : [];
        return json(report(groups));
      }) as typeof fetch,
  });
  return { ...view, queries };
}

describe("OverviewPage", () => {
  it("is the home page and shows spend, errors, latency, top spenders and budgets", async () => {
    const { app } = await render("/");
    expect(app.router.state.location.pathname).toBe("/overview");
    expect(await screen.findByText("25.0%", { selector: "dd" })).toBeInTheDocument();
    expect(screen.getAllByText("$3.00", { selector: "dd" })).toHaveLength(2);
    expect(screen.getByText("240 ms", { selector: "dd" })).toBeInTheDocument();
    expect(await screen.findByText("model A")).toBeInTheDocument();
    expect(await screen.findByText("team A")).toBeInTheDocument();
    expect(await screen.findByText("key A")).toBeInTheDocument();
    expect(await screen.findByText(/\$2\.50 of \$10\.00 · 25\.0%/)).toBeInTheDocument();
  });
});

describe("AnalyticsPage", () => {
  it("groups, filters from a row and links the matching CSV", async () => {
    const { user, queries } = await render("/analytics");
    const table = await screen.findByRole("table", { name: "Usage" });
    expect(queries.at(-1)?.get("group_by")).toBe("model");

    await user.click(within(table).getByRole("button", { name: "Filter by model model A" }));
    await waitFor(() => expect(queries.at(-1)?.getAll("filter")).toEqual(["model:model-a"]));

    await user.selectOptions(screen.getByLabelText("Group by"), "team");
    await screen.findByRole("button", { name: "Filter by team team A" });
    const href = screen.getByRole("link", { name: "Export CSV" }).getAttribute("href") ?? "";
    const csv = new URL(href, "http://gw.test");
    expect(csv.pathname).toBe("/api/v1/analytics/usage.csv");
    expect(csv.searchParams.get("group_by")).toBe("team");
    expect(csv.searchParams.getAll("filter")).toEqual(["model:model-a"]);
  });

  it("asks for a tag key before grouping by tag", async () => {
    const { user, queries } = await render("/analytics");
    await screen.findByRole("table", { name: "Usage" });
    await user.selectOptions(screen.getByLabelText("Group by"), "tag");
    expect(await screen.findByText("Choose a tag key to group by.")).toBeInTheDocument();
    await user.selectOptions(await screen.findByLabelText("Tag key"), "env");
    await waitFor(() => expect(queries.at(-1)?.get("tag_key")).toBe("env"));
    expect(queries.at(-1)?.get("group_by")).toBe("tag");
    expect(queries.every((q) => q.get("group_by") !== "tag" || q.has("tag_key"))).toBe(true);
  });
});
