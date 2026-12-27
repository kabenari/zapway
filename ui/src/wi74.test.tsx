import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { UsageStats } from "@/api/analytics";
import { key } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const totals: UsageStats = {
  requests: 12, errors: 3, input_tokens: 100, output_tokens: 50, cached_tokens: 7, cost_nanousd: 4_000_000_000,
  latency_avg_ms: 100, latency_p95_ms: 310, limit_rejections: 1,
};
const NOW = Date.parse("2026-06-01T12:00:00Z");
const request = (ago: number, extra: object = {}) => ({
  time: new Date(NOW - ago).toISOString(), trace_id: `t${ago}`, key_id: "key_1", provider: "lab", model: "m", status: 200,
  outcome: "success", error_kind: "", stream: false, input_tokens: 1, output_tokens: 1, cached_tokens: 0, cost_nanousd: 1,
  latency_ms: 5, tags: {}, ...extra,
});

interface Live {
  rows: object[];
  fail?: boolean;
}

function render(path: string, live: Live) {
  const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", Date: new Date(NOW).toUTCString() } });
  return renderApp(path, {
    state: { keys: [key({ id: "key_1", name: "web-app" })] },
    wrapFetch: (inner) =>
      (async (input: Request) => {
        const url = new URL(input.url);
        if (url.pathname === "/api/v1/analytics/requests") {
          return live.fail ? json({ error: { code: "x", message: "database is busy" } }, 500) : json({ data: live.rows });
        }
        if (url.pathname === "/api/v1/analytics/usage") {
          const series = [{ time: "2026-06-01T00:00:00Z", stats: totals }];
          return json({ from: "", to: "", totals, groups: [], series, truncated: false, tag_keys: [] });
        }
        return inner(input);
      }) as typeof fetch,
  });
}

const map = () => screen.findByRole("region", { name: "Live traffic" });

afterEach(() => vi.unstubAllGlobals());

describe("live traffic map", () => {
  it("draws only the recent requests the API returns", async () => {
    await render("/overview", {
      rows: [request(1000), request(2000, { status: 502 }), request(120_000, { key_id: "key_gone" }), request(600_000)],
    });
    const table = await within(await map()).findByRole("table", { name: "Live traffic by route", hidden: true });
    await waitFor(() => expect(table).toHaveTextContent("web-app"));
    const rows = within(table).getAllByRole("row", { hidden: true }).slice(1).map((r) => r.textContent);
    expect(rows).toEqual(["web-applab21", "key_gonelab10"]);
    // Only the route used in the last minute moves; the one from two minutes ago does not.
    expect(within(await map()).getAllByTestId("dot")).toHaveLength(2);
  });

  it("says when there is no traffic", async () => {
    await render("/overview", { rows: [request(600_000)] });
    expect(await within(await map()).findByText("No requests in the last 5 minutes.")).toBeInTheDocument();
    expect(within(await map()).queryByTestId("dot")).not.toBeInTheDocument();
  });

  it("does not move for people who ask for less motion", async () => {
    vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));
    await render("/overview", { rows: [request(1000)] });
    await within(await map()).findByRole("table", { name: "Live traffic by route", hidden: true });
    expect(within(await map()).queryByTestId("dot")).not.toBeInTheDocument();
  });

  it("says when data is late and stops moving", async () => {
    const live: Live = { rows: [request(1000)] };
    await render("/overview", live);
    await within(await map()).findAllByTestId("dot");
    live.fail = true;
    expect(await within(await map()).findByText(/Data is late/, {}, { timeout: 8000 })).toBeInTheDocument();
    expect(within(await map()).queryByTestId("dot")).not.toBeInTheDocument();
  }, 12_000);
});

describe("chart cards", () => {
  it.each(["/overview", "/analytics"])("%s shows the API's totals under each chart and a table of its values", async (path) => {
    await render(path, { rows: [] });
    const lists = await screen.findAllByRole("list", { name: /Totals under/ });
    for (const list of lists) {
      for (const text of ["Total cost $4.00", "Total requests 12", "Total errors 3", "Total tokens 150", "p95 latency 310 ms"]) {
        expect(list).toHaveTextContent(text);
      }
    }
    expect(screen.getAllByRole("table", { name: /over time \(UTC\), as a table/ }).length).toBe(lists.length);
  });
});
