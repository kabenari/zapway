import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AuditEvent } from "@/api/audit";
import { renderApp } from "@/test/render";

const event = (over: Partial<AuditEvent>): AuditEvent => ({
  id: "aud_1",
  time: "2026-06-01T00:00:00Z",
  actor_type: "user",
  actor_id: "usr_admin",
  action: "key.create",
  resource_type: "key",
  resource_id: "key_1",
  ip: "192.0.2.1",
  detail: { actor_email: "boss@example.com", changes: { name: "ci" } },
  ...over,
});

const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

describe("AuditPage", () => {
  it("lists events, pages them and filters by action", async () => {
    const calls: URLSearchParams[] = [];
    const { user } = await renderApp("/audit", {
      wrapFetch: (inner) =>
        (async (input: Request) => {
          const url = new URL(input.url);
          if (url.pathname !== "/api/v1/audit") return inner(input);
          calls.push(url.searchParams);
          if (url.searchParams.get("after")) {
            return json({ data: [event({ id: "aud_2", action: "user.login", detail: { outcome: "failed" } })], next_after: null });
          }
          return json({ data: [event({})], next_after: "1.aud_1" });
        }) as typeof fetch,
    });
    expect(await screen.findByText("boss@example.com")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Load more" }));
    expect(await screen.findByText("failed")).toBeInTheDocument();

    await user.type(screen.getByLabelText("Action"), "key.create");
    await user.click(screen.getByRole("button", { name: "Search" }));
    await waitFor(() => expect(calls.some((c) => c.get("action") === "key.create")).toBe(true));
  });
});
