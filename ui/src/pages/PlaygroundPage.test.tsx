import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { readSse, type SseEvent } from "@/api/playground";
import type { Model } from "@/api/queries";
import { key, provider, textFrame, traceFrame } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const model = (name: string): Model => ({
  id: `mod_${name}`, provider_id: "prov_1", name, slug: `ollama/${name}`, upstream_id: name, pricing_override: {},
  capabilities: [], enabled: true, created_at: "2026-06-01T12:00:00Z", updated_at: "2026-06-01T12:00:00Z",
});
const config = { id: "cfg_1", name: "resilient", body: {}, version: 1, created_at: "", updated_at: "" };
const state = { providers: [provider()], models: [model("a"), model("b"), model("c")], keys: [key()], configs: [config] };

const column = (n: number) => within(screen.getByRole("region", { name: `Column ${n}` }));

/** controlled hands the test the stream of each run, keyed by model. */
function controlled() {
  const streams = new Map<string, { push: (s: string) => void; close: () => void; aborted: () => boolean }>();
  const wrapFetch = (inner: typeof fetch) =>
    (async (input: Request) => {
      if (!input.url.endsWith("/playground/run")) return inner(input);
      const { request } = (await input.clone().json()) as { request: { model: string } };
      if (request.model === "ollama/c") {
        return new Response(JSON.stringify({ error: { message: "Rate limit reached.", code: "rate_limited" } }), {
          status: 429, headers: { "Content-Type": "application/json" },
        });
      }
      let cancelled = false;
      const encoder = new TextEncoder();
      const body = new ReadableStream<Uint8Array>({
        start(c) {
          streams.set(request.model, { push: (s) => c.enqueue(encoder.encode(s)), close: () => c.close(), aborted: () => cancelled });
        },
        cancel() {
          cancelled = true;
        },
      });
      return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } });
    }) as typeof fetch;
  return { streams, wrapFetch };
}

describe("Playground", () => {
  it("streams columns independently with cost and latency (WI-25 done-when)", async () => {
    const { streams, wrapFetch } = controlled();
    const { user } = await renderApp("/playground", { state, wrapFetch });
    await screen.findByRole("option", { name: "ci (gw-abcd)" });
    await user.click(screen.getByRole("button", { name: "Add model" }));
    await user.click(screen.getByRole("button", { name: "Add model" }));
    expect(screen.queryByRole("button", { name: "Add model" })).not.toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText("Model for column 2"), "ollama/b");
    await user.selectOptions(screen.getByLabelText("Model for column 3"), "ollama/c");
    await user.type(screen.getByLabelText("Prompt"), "hello");
    await user.click(screen.getByRole("button", { name: "Run" }));

    await waitFor(() => expect(streams.size).toBe(2));
    // One column failing does not affect the others.
    expect(await column(3).findByRole("alert")).toHaveTextContent("Rate limit reached.");
    const a = streams.get("ollama/a")!;
    const b = streams.get("ollama/b")!;
    a.push(textFrame("alpha "));
    b.push(textFrame("beta "));
    expect(await column(1).findByText("alpha")).toBeInTheDocument();
    expect(await column(2).findByText("beta")).toBeInTheDocument();
    a.push(textFrame("done") + "data: [DONE]\n\n" + traceFrame("ollama/a"));
    a.close();
    expect(await column(1).findByText("$0.000412")).toBeInTheDocument();
    expect(column(1).getByText("1,430 ms")).toBeInTheDocument();
    expect(column(1).getByText("alpha done")).toBeInTheDocument();
    expect(column(2).queryByText("Latency")).not.toBeInTheDocument();

    b.push(traceFrame("ollama/b", { priced: false, cost_usd: "", latency_ms: 990 }));
    b.close();
    expect(await column(2).findByText("no price")).toBeInTheDocument();
    expect(column(2).getByText("990 ms")).toBeInTheDocument();
  });

  it("stops one column", async () => {
    const { streams, wrapFetch } = controlled();
    const { user } = await renderApp("/playground", { state, wrapFetch });
    await screen.findByRole("option", { name: "ci (gw-abcd)" });
    await user.type(screen.getByLabelText("Prompt"), "hello");
    await user.click(screen.getByRole("button", { name: "Run" }));
    await waitFor(() => expect(streams.size).toBe(1));
    await user.click(column(1).getByRole("button", { name: "Stop" }));
    expect(column(1).getByText("Stopped.")).toBeInTheDocument();
    await waitFor(() => expect(streams.get("ollama/a")!.aborted()).toBe(true));
    expect(screen.getByRole("button", { name: "Run" })).toBeEnabled();
    expect(column(1).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("sends the key, metadata and prompts, and offers snippets", async () => {
    const { user, fake } = await renderApp("/playground", { state });
    await screen.findByRole("option", { name: "ci (gw-abcd)" });
    await user.type(screen.getByLabelText("System prompt"), "be brief");
    await user.type(screen.getByLabelText("Prompt"), "hello");
    await user.type(screen.getByLabelText("Metadata (key=value per line)"), "env=dev");
    await user.click(screen.getByRole("button", { name: "Run" }));
    expect(await column(1).findByText("echo from ollama/a")).toBeInTheDocument();
    expect(fake.callsTo("POST", /playground\/run$/)[0]?.body).toEqual({
      key_id: "key_1",
      metadata: { env: "dev" },
      request: { model: "ollama/a", messages: [{ role: "system", content: "be brief" }, { role: "user", content: "hello" }] },
    });
    const snippet = column(1).getByLabelText("Snippet");
    expect(snippet).toHaveTextContent("https://gw.example.test/v1/chat/completions");
    expect(snippet).toHaveTextContent('the key "ci" (gw-abcd...)');
    await user.click(column(1).getByRole("tab", { name: "Python" }));
    expect(snippet).toHaveTextContent("from openai import OpenAI");
  });

  it("gives a config run one column, preselected from the Configs page", async () => {
    const { user, fake } = await renderApp("/configs", { state });
    await user.click(await screen.findByRole("link", { name: "Try resilient in playground" }));
    await screen.findByRole("option", { name: "resilient" });
    expect(screen.getByLabelText("Run as")).toHaveValue("config");
    expect(screen.queryByRole("button", { name: "Add model" })).not.toBeInTheDocument();
    await user.type(screen.getByLabelText("Prompt"), "hello");
    await user.click(screen.getByRole("button", { name: "Run" }));
    await waitFor(() => expect(fake.callsTo("POST", /playground\/run$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /playground\/run$/)[0]?.body).toMatchObject({ config_id: "cfg_1" });
    expect(fake.callsTo("POST", /playground\/run$/)[0]?.body).not.toHaveProperty("key_id");
    expect(column(1).getByLabelText("Snippet")).toHaveTextContent('Attach the config "resilient"');
  });

  it("gives a key with a config one column", async () => {
    await renderApp("/playground", { state: { ...state, keys: [key({ config_id: "cfg_1" })] } });
    await screen.findByText(/This key has a config/);
    expect(screen.queryByRole("button", { name: "Add model" })).not.toBeInTheDocument();
  });
});

describe("readSse", () => {
  it("joins frames split anywhere, including inside a character", async () => {
    const bytes = new TextEncoder().encode('data: {"a":"é"}\n\nevent: gw.trace\ndata: {}\n\n');
    const body = new ReadableStream<Uint8Array>({
      start(c) {
        for (const b of bytes) c.enqueue(new Uint8Array([b]));
        c.close();
      },
    });
    const events: SseEvent[] = [];
    await readSse(body, (e) => events.push(e));
    expect(events).toEqual([
      { event: "message", data: '{"a":"é"}' },
      { event: "gw.trace", data: "{}" },
    ]);
  });
});
