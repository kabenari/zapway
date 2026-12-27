import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser, key, limitPolicy, provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const model = {
  id: "mdl_1", provider_id: "prov_1", name: "llama3.2", slug: "ollama/llama3.2", upstream_id: "llama3.2",
  pricing_override: {}, capabilities: [], enabled: true, created_at: "2026-06-01T12:00:00Z", updated_at: "2026-06-01T12:00:00Z",
};
const guide = () => screen.findByRole("region", { name: "Setup guide" });

describe("setup guide", () => {
  it.each([
    ["an empty gateway", {}, 0, "Add a provider"],
    ["a provider", { providers: [provider()] }, 1, "Pick models"],
    ["a model, no policy", { providers: [provider()], models: [model] }, 2, "Create a policy"],
    ["a policy", { providers: [provider()], models: [model], limitPolicies: [limitPolicy()] }, 2, "Create a key"],
    ["a key", { providers: [provider()], models: [model], limitPolicies: [limitPolicy()], keys: [key()] }, 3, "Open the playground"],
  ] as const)("is ticked from the gateway's state: %s", async (_, state, done, next) => {
    await renderApp("/overview", { state: structuredClone(state) as never });
    const g = await guide();
    expect(within(g).getByRole("heading")).toHaveTextContent(`${done} of 4 done`);
    expect(within(g).getByRole("link", { name: next })).toBeInTheDocument();
    expect(within(g).getAllByRole("link")).toHaveLength(1);
  });

  it("goes once a request has succeeded", async () => {
    await renderApp("/overview", { state: { providers: [provider()], models: [model], keys: [key()], succeeded: 1 } });
    await screen.findByRole("heading", { name: "Overview" });
    await waitFor(() => expect(screen.queryByRole("region", { name: "Setup guide" })).not.toBeInTheDocument());
    expect(screen.queryByRole("button", { name: "Show setup guide" })).not.toBeInTheDocument();
  });

  it("can be dismissed and brought back, and repeats the next step where it sends you", async () => {
    const { user } = await renderApp("/overview");
    await user.click(within(await guide()).getByRole("button", { name: "Hide guide" }));
    expect(screen.queryByRole("region", { name: "Setup guide" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Show setup guide" }));
    await user.click(within(await guide()).getByRole("link", { name: "Add a provider" }));
    expect(await screen.findByText(/Setup step 1 of 4/)).toBeInTheDocument();
    expect(localStorage.length).toBe(0);
  });
});

const paths = [
  "/overview", "/analytics", "/logs", "/audit", "/security", "/providers", "/models", "/configs", "/keys",
  "/policies", "/teams", "/users", "/playground", "/mcp-servers", "/skills",
];

describe("pages", () => {
  it.each(paths)("%s says what it is for and has at most one main button", async (path) => {
    await renderApp(path);
    const h1 = await screen.findByRole("heading", { level: 1 });
    expect(h1.nextElementSibling?.textContent?.length).toBeGreaterThan(20);
    await new Promise((r) => setTimeout(r, 20));
    expect(document.querySelectorAll("main .bg-primary").length).toBeLessThanOrEqual(1);
  });

  it.each([
    ["/providers", "Add your first provider"],
    ["/keys", "Create your first key"],
    ["/policies", "Create your first policy"],
    ["/models", "Add a provider and its models"],
    ["/configs", "Write your first config"],
    ["/teams", "Create your first team"],
    ["/mcp-servers", "Register your first server"],
    ["/skills", "Write your first skill"],
  ])("%s offers the next action when empty", async (path, action) => {
    await renderApp(path);
    expect((await screen.findAllByText(action)).length).toBeGreaterThan(0);
  });

  it("offers a member only what a member may do", async () => {
    await renderApp("/keys", { state: { user: { ...adminUser, role: "member" } } });
    expect(await screen.findByRole("link", { name: "Browse skills" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /create/i })).not.toBeInTheDocument();
    expect(screen.queryByText(/Setup step/)).not.toBeInTheDocument();
  });
});

describe("side panel", () => {
  it("works by keyboard and keeps typed text on an error", async () => {
    const { user, fake } = await renderApp("/teams");
    const open = await screen.findByRole("button", { name: "Create team" });
    open.focus();
    await user.keyboard("{Enter}");
    const panel = await screen.findByRole("dialog", { name: "Create team" });
    await waitFor(() => expect(panel).toContainElement(document.activeElement as HTMLElement));
    await user.type(within(panel).getByLabelText("Team slug"), "squad");
    fake.fail("POST", /^\/teams$/, 409, "conflict", "a team with this slug exists");
    await user.keyboard("{Enter}");
    expect(await within(panel).findByRole("alert")).toHaveTextContent("exists");
    expect(within(panel).getByLabelText("Team slug")).toHaveValue("squad");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(open).toHaveFocus());
  });
});
