import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const tool = (over: Record<string, unknown>) => ({
  id: "tool_1", name: "lookup", kind: "web", description: "Looks a thing up.", input_schema: "{}", status: "pending", method: "GET",
  url: "https://tools.example.com/x", auth_header: "Authorization", has_secret: true, mcp_server_id: "", mcp_tool: "", note: "",
  proposed_by: "usr_member", revision: 3, updated_at: null, ...over,
});

function fakeTools(sent: { call: string; body: string }[]) {
  return (inner: typeof fetch): typeof fetch =>
    async (input, init) => {
      const req = new Request(input as RequestInfo, init);
      const path = new URL(req.url).pathname.replace("/api/v1", "");
      if (!path.startsWith("/tool")) return inner(req);
      sent.push({ call: `${req.method} ${path}`, body: await req.clone().text() });
      if (path === "/tool-servers") return json({ data: [] });
      if (req.method !== "GET") return json(tool({}), req.method === "POST" && path === "/tools" ? 201 : 200);
      return json({ data: [tool({ id: "usage_summary", name: "usage_summary", kind: "builtin", status: "approved" }), tool({})] });
    };
}

describe("skill tools (WI-68)", () => {
  it("lets an administrator approve the revision they see", async () => {
    const sent: { call: string; body: string }[] = [];
    const { user } = await renderApp("/skill-tools", { wrapFetch: fakeTools(sent), state: { user: adminUser } });
    await user.click(await screen.findByRole("button", { name: "Approve lookup" }));
    await waitFor(() => expect(sent).toContainEqual({ call: "POST /tools/tool_1/approve", body: '{"revision":3}' }));
    expect(screen.queryByRole("button", { name: "Delete usage_summary" })).not.toBeInTheDocument();
  });

  it("lets a member propose, not approve", async () => {
    const sent: { call: string; body: string }[] = [];
    const member = { ...adminUser, id: "usr_member", role: "member" as const };
    const { user } = await renderApp("/skill-tools", { wrapFetch: fakeTools(sent), state: { user: member } });
    await screen.findByRole("table", { name: "Tools" });
    expect(await screen.findByRole("button", { name: "Delete lookup" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Approve lookup" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Propose a tool" }));
    const form = await screen.findByRole("form", { name: "Propose a tool" });
    await user.type(within(form).getByLabelText("Name, as a skill lists it"), "find");
    await user.click(within(form).getByRole("button", { name: "Send for approval" }));
    await waitFor(() => expect(sent.map((s) => s.call)).toContain("POST /tools"));
  });
});
