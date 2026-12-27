import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { key } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const server = {
  id: "mcp_1", slug: "docs", name: "docs", url: "https://mcp.example.com/mcp", auth_header: "Authorization",
  has_secret: true, enabled: true, created_at: "2026-06-01T12:00:00Z",
};

/** fakeMCP answers the MCP routes and records what was sent to them. */
function fakeMCP(sent: { path: string; body: unknown }[]) {
  return (inner: typeof fetch): typeof fetch =>
    async (input, init) => {
      const req = new Request(input as RequestInfo, init);
      const path = new URL(req.url).pathname.replace("/api/v1", "");
      if (!path.includes("mcp")) return inner(req);
      const body = req.method === "POST" || req.method === "PUT" ? await req.json() : null;
      sent.push({ path: `${req.method} ${path}`, body });
      if (path === "/mcp-servers") return req.method === "POST" ? json(server, 201) : json({ data: [server], next_after: null });
      if (path.startsWith("/keys/")) return json({ data: [{ id: "mcp_1", slug: "docs", name: "docs", enabled: true }] });
      if (path === "/playground/mcp/tools") return json({ data: [{ name: "search", description: "Finds pages", inputSchema: {} }] });
      if (path === "/playground/mcp/call") return json({ result: { content: [{ type: "text", text: "three pages" }] } });
      const messages = (body as { messages: { role: string }[] }).messages;
      const message =
        messages.at(-1)?.role === "tool"
          ? { role: "assistant", content: "There are three." }
          : { role: "assistant", content: null, tool_calls: [{ id: "call_1", type: "function", function: { name: "search", arguments: '{"q":"x"}' } }] };
      return json({ message, trace: {} });
    };
}

describe("MCP servers (WI-63)", () => {
  it("registers a server", async () => {
    const sent: { path: string; body: unknown }[] = [];
    const { user } = await renderApp("/mcp-servers", { wrapFetch: fakeMCP(sent) });
    await user.click(await screen.findByRole("button", { name: "Register server" }));
    const form = await screen.findByRole("form", { name: "Register server" });
    await user.type(within(form).getByLabelText("Short name"), "docs");
    await user.type(within(form).getByLabelText("Server URL"), "https://mcp.example.com/mcp");
    await user.type(within(form).getByLabelText(/^Credential, for example/), "Bearer t0ken");
    await user.click(within(form).getByRole("button", { name: "Register server" }));
    await waitFor(() => expect(sent.find((c) => c.path === "POST /mcp-servers")?.body).toMatchObject({ slug: "docs", secret: "Bearer t0ken" }));
  });

  it("runs a model's tool call only after a click", async () => {
    const sent: { path: string; body: unknown }[] = [];
    const { user } = await renderApp("/mcp-servers", { wrapFetch: fakeMCP(sent), state: { keys: [key()], models: [{ id: "mdl_1", slug: "ollama/m", name: "m", enabled: true } as never] } });
    await screen.findByRole("heading", { name: "Try tools" });
    await user.selectOptions(await screen.findByLabelText("Run as key"), "key_1");
    await waitFor(() => expect(screen.getByLabelText("Server")).toHaveTextContent("docs"));
    await user.selectOptions(screen.getByLabelText("Server"), "mcp_1");
    const ask = await screen.findByRole("form", { name: "Ask a model" });
    const model = within(ask).getByLabelText("Model");
    await waitFor(() => expect(within(model).getAllByRole("option").length).toBeGreaterThan(1));
    await user.selectOptions(model, within(model).getAllByRole("option")[1] as HTMLOptionElement);
    await user.type(within(ask).getByLabelText("Prompt"), "how many pages?");
    await user.click(within(ask).getByRole("button", { name: "Ask" }));
    const approve = await screen.findByRole("button", { name: "Run search" });
    expect(sent.some((c) => c.path === "POST /playground/mcp/call")).toBe(false);
    await user.click(approve);
    await waitFor(() => expect(screen.getByRole("list", { name: "Conversation" })).toHaveTextContent("There are three."));
    expect(sent.find((c) => c.path === "POST /playground/mcp/call")?.body).toMatchObject({ name: "search", arguments: { q: "x" } });
  });
});
