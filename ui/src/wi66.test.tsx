import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderApp } from "@/test/render";

describe("model watch (WI-66)", () => {
  it("lists problems with a replacement and allows the public feed", async () => {
    const { user, fake } = await renderApp("/models", {
      state: {
        modelWatch: {
          enabled: true,
          feed: { enabled: false, fetched_at: null, error: "" },
          problems: [
            {
              kind: "removed", models: ["oa/gpt-4o"], upstream_id: "gpt-4o", region: "", shutdown_date: null, date_source: "",
              checked_at: new Date(Date.now() - 3 * 86400000).toISOString(),
              replacement: { upstream_id: "gpt-4o-2", source: "similar_name", input_per_mtok: null, output_per_mtok: null },
            },
          ],
          providers: [{ provider_id: "prov_1", provider: "az", supported: false, fetched_at: null, error: "" }],
        },
      },
    });
    const table = await screen.findByRole("table", { name: "Model problems" });
    expect(within(table).getByText("oa/gpt-4o")).toBeInTheDocument();
    expect(within(table).getByText("List 3 days old")).toBeInTheDocument();
    expect(within(table).getByText(/gpt-4o-2, price unknown/)).toBeInTheDocument();
    expect(screen.getByText("No model list to check for: az.")).toBeInTheDocument();
    // WI-77: the notice starts a benchmark with the old model and its replacement.
    const href = within(table).getByRole("link", { name: "Benchmark" }).getAttribute("href") ?? "";
    expect(new URL(href, "http://x").searchParams.get("models")).toBe("oa/gpt-4o,oa/gpt-4o-2");

    await user.click(screen.getByRole("button", { name: "Allow the public feed" }));
    expect(await screen.findByRole("button", { name: "Stop the public feed" })).toBeInTheDocument();
    expect(fake.callsTo("PUT", /model-watch\/feed$/)[0]?.body).toEqual({ enabled: true });
  });
});
