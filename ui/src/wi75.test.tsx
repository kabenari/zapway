import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { key, limitPolicy, provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

describe("list filters", () => {
  it("narrow the loaded rows and say how many are shown", async () => {
    const { user } = await renderApp("/keys", { state: { keys: [key({ id: "key_1", name: "web-app" }), key({ id: "key_2", name: "batch" })] } });
    const table = await screen.findByRole("table", { name: "Keys" });
    const box = screen.getByRole("searchbox", { name: "Filter keys" });
    await user.type(box, "WEB");
    expect(within(table).getAllByRole("row")).toHaveLength(2);
    expect(screen.getByText("1 of 2 shown")).toBeInTheDocument();
    await user.clear(box);
    expect(within(table).getAllByRole("row")).toHaveLength(3);
  });

  it.each([
    ["/providers", "Filter providers", { providers: [provider()] }],
    ["/policies", "Filter policies", { limitPolicies: [limitPolicy()] }],
    ["/users", "Filter users", {}],
  ])("%s has one when there is something to filter", async (path, name, state) => {
    await renderApp(path, {
      state,
      wrapFetch: (inner) =>
        (async (input: Request) =>
          new URL(input.url).pathname === "/api/v1/users"
            ? new Response(JSON.stringify({ data: [{ id: "usr_1", email: "a@b.test", name: "A", role: "admin", disabled: false, created_at: "2026-06-01T00:00:00Z" }] }), {
                headers: { "Content-Type": "application/json" },
              })
            : inner(input)) as typeof fetch,
    });
    expect(await screen.findByRole("searchbox", { name })).toBeInTheDocument();
  });
});

describe("playground streaming", () => {
  it("shows a reply as it arrives and stops it", async () => {
    let send: (chunk: string) => void = () => {};
    let aborted = false;
    const { user } = await renderApp("/playground", {
      state: { keys: [key()], providers: [provider()], models: [model] },
      wrapFetch: (inner) =>
        (async (input: Request) => {
          if (new URL(input.url).pathname !== "/api/v1/playground/run") return inner(input);
          input.signal.addEventListener("abort", () => (aborted = true));
          const body = new ReadableStream<Uint8Array>({
            start(c) {
              send = (text) => c.enqueue(new TextEncoder().encode(`data: ${JSON.stringify({ choices: [{ delta: { content: text } }] })}\n\n`));
            },
          });
          return new Response(body, { headers: { "Content-Type": "text/event-stream" } });
        }) as typeof fetch,
    });
    await screen.findByRole("option", { name: "ollama/llama3.2" });
    await user.type(screen.getByLabelText("Prompt"), "hello");
    await user.click(screen.getByRole("button", { name: "Run" }));
    const out = screen.getByLabelText("Output of column 1");
    expect(await screen.findByText("Waiting for the model…")).toBeInTheDocument();
    send("one ");
    await waitFor(() => expect(out).toHaveTextContent("one"));
    expect(out).toHaveAttribute("aria-busy", "true");
    send("two");
    await waitFor(() => expect(out).toHaveTextContent("one two"));
    await user.click(screen.getByRole("button", { name: "Stop" }));
    expect(await screen.findByText("Stopped.")).toBeInTheDocument();
    expect(out).toHaveAttribute("aria-busy", "false");
    expect(out).toHaveTextContent("one two");
    expect(aborted).toBe(true);
  });
});

const model = {
  id: "mdl_1", provider_id: "prov_1", name: "llama3.2", slug: "ollama/llama3.2", upstream_id: "llama3.2", pricing_override: {},
  capabilities: [], enabled: true, created_at: "2026-06-01T12:00:00Z", updated_at: "2026-06-01T12:00:00Z",
};
