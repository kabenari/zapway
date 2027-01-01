import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const member = { ...adminUser, id: "usr_member", email: "owner@example.com", role: "member" as const };
const dataset = (version: number) => ({
  id: "ds_1", team_id: "team_1", name: "support", created_by: member.id, created_at: "2026-06-01T12:00:00Z",
  versions: Array.from({ length: version }, (_, i) => ({ number: i + 1, author_id: member.id, row_count: 1, bytes: 4, created_at: "2026-06-01T12:00:00Z" })),
});

describe("datasets (WI-76)", () => {
  it("lets a member add a row by hand as the next version", async () => {
    const sent: unknown[] = [];
    let version = 1;
    const wrapFetch = (inner: typeof fetch): typeof fetch => async (input, init) => {
      const req = new Request(input as RequestInfo, init);
      const path = new URL(req.url).pathname.replace("/api/v1", "");
      if (path === "/teams") return json({ data: [{ id: "team_1", name: "Core", slug: "core" }], next_after: null });
      if (!path.startsWith("/datasets")) return inner(req);
      if (req.method === "POST") {
        sent.push(await req.json());
        version = 2;
        return json(dataset(version), 201);
      }
      if (path === "/datasets") return json({ data: [dataset(version)] });
      return json({ dataset_id: "ds_1", version: 1, rows: [{ prompt: "hi" }] });
    };
    const { user } = await renderApp("/datasets", { wrapFetch, state: { user: member } });
    await user.click(await screen.findByRole("button", { name: "support" }));
    const detail = await screen.findByRole("region", { name: "support" });
    await user.click(await within(detail).findByRole("button", { name: "Add row" }));
    await user.type(within(detail).getByLabelText("Prompt 2"), "bye");
    await user.click(within(detail).getByRole("button", { name: "Save as version 2" }));
    await waitFor(() => expect(sent).toEqual([{ format: "rows", rows: [{ prompt: "hi" }, { prompt: "bye" }], base_version: 1 }]));
  });
});
