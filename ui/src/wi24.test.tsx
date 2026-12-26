import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { ProviderManifest } from "@/api/queries";
import { key, openaiCompat, provider } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const bedrockLike: ProviderManifest = {
  id: "bedrock",
  name: "AWS Bedrock",
  base_url_required: false,
  capabilities: ["chat"],
  auth_modes: [
    {
      id: "access_key",
      name: "Access key",
      fields: [
        { name: "region", label: "AWS region", type: "string", required: true, secret: false },
        { name: "access_key_id", label: "Access key ID", type: "string", required: true, secret: true },
        { name: "secret_access_key", label: "Secret access key", type: "string", required: true, secret: true },
        { name: "session_token", label: "Session token", type: "string", required: false, secret: true },
        { name: "max_out", label: "Max output", type: "int", required: false, secret: false },
        { name: "stream_usage", label: "Stream usage", type: "bool", required: false, secret: false, default: "true" },
      ],
    },
    { id: "iam_role", name: "IAM role", fields: [{ name: "region", label: "AWS region", type: "string", required: true, secret: false }] },
  ],
};

describe("add a provider end to end (WI-24 done-when)", () => {
  it("creates it, tests the connection and imports models", async () => {
    const { user, fake } = await renderApp("/providers", { state: { upstream: ["llama3.2", "qwen2.5"] } });
    await user.click(await screen.findByRole("button", { name: "Add provider" }));
    const dialog = await screen.findByRole("dialog");
    await within(dialog).findByRole("option", { name: openaiCompat.name });
    await user.type(within(dialog).getByLabelText("Slug"), "lab");
    await user.type(within(dialog).getByLabelText("Base URL"), "http://localhost:1/v1");
    await user.type(within(dialog).getByLabelText("API key"), "sk-test-not-real");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));

    await user.click(await screen.findByRole("button", { name: "Test connection" }));
    expect(await screen.findByText("Connection succeeded.")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Discover models" }));
    await user.click(await screen.findByRole("button", { name: "Select all shown" }));
    await user.click(screen.getByRole("button", { name: "Import 2 selected" }));
    const table = await screen.findByRole("table", { name: "Models" });
    expect(within(table).getByText("lab/llama3.2")).toBeInTheDocument();
    expect(within(table).getByText("lab/qwen2.5")).toBeInTheDocument();
    expect(fake.callsTo("POST", /credentials$/)).toHaveLength(1);
    expect(document.body.innerHTML).not.toContain("sk-test-not-real");
  });

  it("renders a manifest's fields: typed settings and one JSON credential", async () => {
    const { user, fake } = await renderApp("/providers", { state: { types: [bedrockLike] } });
    await user.click(await screen.findByRole("button", { name: "Add provider" }));
    const dialog = await screen.findByRole("dialog");
    await within(dialog).findByRole("option", { name: "AWS Bedrock" });
    await user.type(within(dialog).getByLabelText("Slug"), "br");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent("Enter AWS region.");

    await user.type(within(dialog).getByLabelText("AWS region"), "us-east-1");
    await user.type(within(dialog).getByLabelText("Access key ID"), "AKIDEXAMPLE");
    await user.type(within(dialog).getByLabelText("Secret access key"), "not-real");
    await user.type(within(dialog).getByLabelText("Max output"), "100");
    await user.click(within(dialog).getByLabelText("Stream usage"));
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(fake.callsTo("POST", /credentials$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/providers$/)[0]?.body).toMatchObject({
      settings: { auth_mode: "access_key", region: "us-east-1", max_out: 100, stream_usage: false },
    });
    const secret = (fake.callsTo("POST", /credentials$/)[0]?.body as { secret: string }).secret;
    expect(JSON.parse(secret)).toEqual({ access_key_id: "AKIDEXAMPLE", secret_access_key: "not-real" });
  });
});

describe("ConfigsPage", () => {
  it("the builder writes the JSON that is saved, and an alias points at it", async () => {
    const { user, fake } = await renderApp("/configs", { state: { providers: [provider()] } });
    await user.click(await screen.findByRole("button", { name: "New config" }));
    await user.type(screen.getByLabelText("Name"), "team");
    await user.type(screen.getByLabelText("Root.1 model"), "a/one");
    await user.click(screen.getByRole("button", { name: "Add target to Root" }));
    await user.type(screen.getByLabelText("Root.2 model"), "b/two");
    await user.selectOptions(screen.getByLabelText("Root strategy"), "loadbalance");
    await user.type(screen.getByLabelText("Root.1 weight"), "3");
    await user.click(screen.getByRole("button", { name: "Save config" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/configs$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/configs$/)[0]?.body).toEqual({
      name: "team",
      body: { strategy: { mode: "loadbalance" }, targets: [{ model: "a/one", weight: 3 }, { model: "b/two" }] },
    });

    await user.type(await screen.findByLabelText("Alias name"), "team-default");
    await user.click(screen.getByRole("button", { name: "Add alias" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/aliases$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/aliases$/)[0]?.body).toMatchObject({ name: "team-default" });
  });

  it("keeps fields the builder does not know, and reports bad JSON", async () => {
    const { user, fake } = await renderApp("/configs");
    await user.click(await screen.findByRole("button", { name: "New config" }));
    await user.click(screen.getByRole("tab", { name: "JSON" }));
    const json = screen.getByLabelText("Config JSON");
    fireEvent.change(json, { target: { value: "{" } });
    await user.type(screen.getByLabelText("Name"), "x");
    await user.click(screen.getByRole("button", { name: "Save config" }));
    expect(screen.getByRole("alert")).toHaveTextContent("not valid JSON");

    const body = { model: "a/b", cache: { mode: "exact" }, conditions: [{ if: {}, then: { model: "c/d" } }] };
    fireEvent.change(json, { target: { value: JSON.stringify(body) } });
    await user.click(screen.getByRole("tab", { name: "Builder" }));
    await user.type(screen.getByLabelText("Root retries"), "2");
    await user.click(screen.getByRole("button", { name: "Save config" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/configs$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/configs$/)[0]?.body).toEqual({ name: "x", body: { ...body, retry: { attempts: 2 } } });
  });
});

describe("key settings", () => {
  it("saves config, lists, limits and budgets, keeping other policy fields", async () => {
    const { user, fake } = await renderApp("/keys", {
      state: {
        keys: [key()],
        policy: { required_metadata: ["team"] },
        configs: [{ id: "cfg_1", name: "team", body: {}, version: 1, created_at: "2026-06-01T12:00:00Z", updated_at: "2026-06-01T12:00:00Z" }],
      },
    });
    await user.click(await screen.findByRole("button", { name: "Settings for ci" }));
    await user.selectOptions(await screen.findByLabelText("Routing config"), "cfg_1");
    await user.type(screen.getByLabelText("Allowed models"), "openai/*{enter}team-default");
    await user.type(screen.getByLabelText("Requests per minute"), "60");
    await user.click(screen.getByLabelText("No limit on tokens per minute"));
    await user.type(screen.getByLabelText("Budget, monthly (USD)"), "25");
    await user.type(screen.getByLabelText("Denied models"), "openai/o1");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(fake.callsTo("PATCH", /^\/keys\/key_1$/)[0]?.body).toEqual({ config_id: "cfg_1" });
    expect(fake.callsTo("PUT", /limits$/)[0]?.body).toEqual({
      allowed_models: ["openai/*", "team-default"],
      rate_limits: { rpm: 60, tpm: 0 },
      budgets: [{ period: "monthly", limit_usd: 25 }],
    });
    expect(fake.callsTo("PUT", /policy$/)[0]?.body).toEqual({
      required_metadata: ["team"],
      allow: ["openai/*", "team-default"],
      rate_limits: { rpm: 60, tpm: 0 },
      deny: ["openai/o1"],
    });
  });
});
