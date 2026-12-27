import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const member = { ...adminUser, id: "usr_member", email: "owner@example.com", role: "member" as const };

const skill = (status: string) => ({
  id: "skl_1",
  name: "triage",
  owner_id: member.id,
  versions: [
    {
      number: 1, author_id: member.id, status, note: "", description: "Sorts errors.", allowed_tools: ["usage.read"],
      skill_md: "---\nname: triage\ndescription: Sorts errors.\n---\n", created_at: "2026-06-01T12:00:00Z",
      files: [{ path: "SKILL.md", size: 50, not_run: false }, { path: "scripts/run.sh", size: 9, not_run: true }],
    },
  ],
});

function fakeSkills(sent: string[]) {
  let status = "draft";
  return (inner: typeof fetch): typeof fetch =>
    async (input, init) => {
      const req = new Request(input as RequestInfo, init);
      const path = new URL(req.url).pathname.replace("/api/v1", "");
      if (!path.startsWith("/skill")) return inner(req);
      sent.push(`${req.method} ${path}`);
      if (path === "/skills" && req.method === "GET") {
        return json({ data: [{ id: "skl_1", name: "triage", owner_id: member.id, description: "Sorts errors.", approved_version: 0, latest_version: 1, latest_status: status }] });
      }
      if (path.endsWith("/submit")) status = "pending";
      return json(skill(status));
    };
}

describe("skills (WI-67)", () => {
  it("lets a member open their draft and ask for approval, not approve it", async () => {
    const sent: string[] = [];
    const { user } = await renderApp("/skills", { wrapFetch: fakeSkills(sent), state: { user: member } });
    await user.click(await screen.findByRole("button", { name: "triage" }));
    const detail = await screen.findByRole("region", { name: "triage" });
    expect(within(detail).getByRole("list", { name: "Files" })).toHaveTextContent("not run");
    await user.click(within(detail).getByRole("button", { name: "Ask for approval" }));
    await waitFor(() => expect(sent).toContain("POST /skills/skl_1/versions/1/submit"));
    await waitFor(() => expect(within(detail).queryByRole("button", { name: "Ask for approval" })).not.toBeInTheDocument());
    expect(within(detail).queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
  });
});
