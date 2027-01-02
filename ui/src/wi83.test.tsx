import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderApp } from "@/test/render";

const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

describe("WI-83", () => {
  it("shows each check with its fix and what was left out", async () => {
    const report = {
      ran_at: "2026-06-01T12:00:00Z",
      passed: 0,
      failed: 1,
      checks: [{ id: "two_step_login", title: "Admins use two-step login", status: "fail", detail: "one has none", fix: "turn it on" }],
      not_checked: ["your network"],
    };
    const { user } = await renderApp("/security", {
      wrapFetch: (inner) =>
        (async (...a: Parameters<typeof fetch>) =>
          new URL((a[0] as Request).url).pathname.endsWith("/security/self-test") ? json(report) : inner(...a)) as typeof fetch,
    });
    await user.click(await screen.findByRole("button", { name: "Run self-test" }));
    const list = await screen.findByRole("list", { name: "Self-test results" });
    await waitFor(() => expect(within(list).getByText("Fix: turn it on")).toBeInTheDocument());
    expect(screen.getByText("your network")).toBeInTheDocument();
  });
});
