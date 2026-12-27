import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { ServiceAccount } from "@/api/serviceAccountQueries";
import { key, limitPolicy } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const NOW = "2026-06-01T12:00:00Z";

/** accountsFake answers the team and service account routes; everything else goes to the shared fake. */
function accountsFake() {
  const accounts: ServiceAccount[] = [];
  const keys: ReturnType<typeof key>[] = [];
  const calls: { method: string; path: string; body: unknown }[] = [];
  const json = (status: number, body: unknown) =>
    new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  const list = (data: unknown[]) => json(200, { data, next_after: null });
  const team = { id: "team_1", slug: "squad", name: "squad", created_at: NOW, updated_at: NOW };

  const wrap =
    (inner: typeof fetch): typeof fetch =>
    async (input, init) => {
      const req = input instanceof Request ? input : new Request(new URL(String(input), "http://gw.test"), init);
      const path = new URL(req.url).pathname.replace(/^\/api\/v1/, "");
      if (!/^\/(users|teams|keys|service-accounts)(\/|$)/.test(path)) return inner(req);
      const text = await req.clone().text();
      const body = (text ? JSON.parse(text) : {}) as Record<string, string>;
      calls.push({ method: req.method, path, body });

      if (path === "/teams/team_1") return json(200, team);
      if (path === "/users" || path === "/teams/team_1/members") return list([]);
      if (path === "/teams/team_1/budgets") return json(200, { data: [] });
      if (path === "/teams/team_1/policy") return json(200, {});
      if (path === "/service-accounts" && req.method === "POST") {
        const a = { id: "sa_1", team_id: body.team_id!, name: body.name!, disabled: false, created_by: "u", created_at: NOW, updated_at: NOW };
        accounts.push(a);
        return json(201, a);
      }
      if (path === "/service-accounts") return list(accounts);
      if (path === "/service-accounts/sa_1") {
        if (req.method === "PATCH") Object.assign(accounts[0]!, body);
        return json(200, accounts[0]);
      }
      if (path === "/service-accounts/sa_1/budgets") return json(200, { data: [] });
      if (path === "/service-accounts/sa_1/policy") return json(200, {});
      if (path === "/keys" && req.method === "POST") {
        const k = key({ id: "key_1", name: body.name!, user_id: null, team_id: "team_1", service_account_id: "sa_1" });
        keys.push(k);
        return json(201, { ...k, key: "gw-PLAINTEXT-ONLY-ONCE" });
      }
      if (path === "/keys") return list(keys);
      return json(404, { error: { code: "not_found", message: `no fake route for ${path}` } });
    };
  return { wrap, calls };
}

describe("service accounts (WI-56)", () => {
  it("creates an account on a team, gives it a key and disables it", async () => {
    const fake = accountsFake();
    const { user } = await renderApp("/teams/team_1", { wrapFetch: fake.wrap, state: { limitPolicies: [limitPolicy()] } });

    await user.click(await screen.findByRole("button", { name: "New service account" }));
    await user.type(await screen.findByLabelText("Service account name"), "ci");
    await user.click(screen.getByRole("button", { name: "Create service account" }));
    await user.click(await screen.findByRole("link", { name: "ci" }));

    await user.click(await screen.findByRole("button", { name: "Create key" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Name"), "one");
    await user.click(await screen.findByRole("radio", { name: "tier-1" }));
    await user.click(within(dialog).getByLabelText("No limit on expiry"));
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await user.click(await screen.findByRole("button", { name: /done|close/i }));

    const table = await screen.findByRole("table", { name: "Service account keys" });
    expect(within(table).getByText("ci (service account)")).toBeInTheDocument();
    expect(fake.calls.find((c) => c.method === "POST" && c.path === "/keys")?.body).toMatchObject({ service_account_id: "sa_1" });

    await user.click(screen.getByRole("link", { name: "Back to its team" }));
    await user.click(await screen.findByRole("button", { name: "Disable ci" }));
    await screen.findByRole("button", { name: "Enable ci" });
  });
});
