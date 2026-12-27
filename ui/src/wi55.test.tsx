import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Account, Team, TeamMember } from "@/api/teamQueries";
import type { Budget, KeyPolicy } from "@/api/wi24Queries";
import { adminUser, key, limitPolicy } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const NOW = "2026-06-01T12:00:00Z";
const PASSWORD = "a long example password";

/** teamsFake answers the user, team and team-key routes; everything else goes to the shared fake. */
function teamsFake() {
  const users: Account[] = [
    { ...adminUser, disabled: false, last_login_at: null, created_at: NOW, updated_at: NOW },
  ];
  const teams: Team[] = [];
  const members: TeamMember[] = [];
  const keys: ReturnType<typeof key>[] = [];
  const budgets: Budget[] = [];
  const state: { policy: KeyPolicy } = { policy: {} };
  const calls: { method: string; path: string; body: unknown }[] = [];
  const json = (status: number, body: unknown) =>
    new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
  const list = (data: unknown[]) => json(200, { data, next_after: null });

  const wrap =
    (inner: typeof fetch): typeof fetch =>
    async (input, init) => {
      const req = input instanceof Request ? input : new Request(new URL(String(input), "http://gw.test"), init);
      const url = new URL(req.url);
      const path = url.pathname.replace(/^\/api\/v1/, "");
      if (!/^\/(users|teams|keys|org)(\/|$)/.test(path)) return inner(req);
      const text = await req.clone().text();
      const body = (text ? JSON.parse(text) : {}) as Record<string, string>;
      calls.push({ method: req.method, path, body });

      if (path === "/users" && req.method === "POST") {
        const u: Account = { ...users[0]!, id: "usr_2", email: body.email!, name: body.name!, role: body.role as Account["role"] };
        users.push(u);
        return json(201, u);
      }
      if (path === "/users") return list(users);
      if (path === "/teams" && req.method === "POST") {
        const t = { id: "team_1", slug: body.slug!, name: body.name ?? body.slug!, created_at: NOW, updated_at: NOW };
        teams.push(t);
        return json(201, t);
      }
      if (path === "/teams") return list(teams);
      if (path === "/teams/team_1") return json(200, teams[0]);
      if (path === "/teams/team_1/members") {
        if (req.method === "GET") return list(members);
        const u = users.find((x) => x.id === body.user_id)!;
        const m = { user_id: u.id, email: u.email, name: u.name, created_at: NOW };
        members.push(m);
        return json(201, m);
      }
      if (path === "/teams/team_1/budgets") return json(200, { data: budgets });
      if (path === "/teams/team_1/budgets/monthly") {
        const b: Budget = { period: "monthly", limit_usd: Number(body.limit_usd), spent_usd: 0, reset_at: null };
        budgets.splice(0, budgets.length, b);
        return json(200, b);
      }
      if (path === "/org/budgets") return json(200, { data: [] });
      if (path.endsWith("/policy")) {
        if (req.method === "PUT") state.policy = body as KeyPolicy;
        return json(200, state.policy);
      }
      if (path === "/keys" && req.method === "POST") {
        const k = key({ id: `key_${keys.length + 1}`, name: body.name!, user_id: null, team_id: body.team_id ?? null });
        keys.push(k);
        return json(201, { ...k, key: "gw-PLAINTEXT-ONLY-ONCE" });
      }
      if (path === "/keys") return list(keys.filter((k) => k.team_id === url.searchParams.get("team_id")));
      return json(404, { error: { code: "not_found", message: `no fake route for ${path}` } });
    };
  return { wrap, calls, state };
}

describe("teams and users (WI-55 done-when)", () => {
  it("creates a user and a team, adds the member, gives the team two keys and a budget", async () => {
    const fake = teamsFake();
    const { user, app } = await renderApp("/users", { wrapFetch: fake.wrap, state: { limitPolicies: [limitPolicy()] } });

    await user.click(await screen.findByRole("button", { name: "Create user" }));
    let dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByLabelText("Email"), "dev@example.com");
    await user.type(within(dialog).getByLabelText("Name"), "Dev");
    await user.type(within(dialog).getByLabelText("Password"), "short");
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent("12 to 256");
    expect(within(dialog).getByLabelText("Password")).toHaveAttribute("type", "password");
    await user.clear(within(dialog).getByLabelText("Password"));
    await user.type(within(dialog).getByLabelText("Password"), PASSWORD);
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await screen.findByRole("cell", { name: "dev@example.com" });
    expect(document.body.innerHTML).not.toContain(PASSWORD);
    await waitFor(() =>
      expect(JSON.stringify(app.queryClient.getMutationCache().getAll().map((m) => m.state.variables))).not.toContain(PASSWORD),
    );
    // No way to disable or delete yourself here.
    expect(screen.queryByRole("button", { name: `Delete ${adminUser.email}` })).not.toBeInTheDocument();

    await user.click(screen.getByRole("link", { name: "Teams" }));
    await user.click((await screen.findAllByRole("button", { name: /^Create (your first )?team$/ }))[0] as HTMLElement);
    await user.type(await screen.findByLabelText("Team slug"), "squad");
    await user.click(screen.getByRole("button", { name: "Create team" }));
    await user.click(await screen.findByRole("link", { name: "squad" }));

    await screen.findByRole("option", { name: "dev@example.com" });
    await user.selectOptions(screen.getByLabelText("User"), "usr_2");
    await user.click(screen.getByRole("button", { name: "Add member" }));
    const members = await screen.findByRole("table", { name: "Members" });
    expect(within(members).getByText("dev@example.com")).toBeInTheDocument();

    for (const name of ["one", "two"]) {
      await user.click(screen.getByRole("button", { name: "Create key" }));
      dialog = await screen.findByRole("dialog");
      await user.type(within(dialog).getByLabelText("Name"), name);
      await user.click(await screen.findByRole("radio", { name: "tier-1" }));
      await user.click(within(dialog).getByLabelText("No limit on expiry"));
      await user.click(within(dialog).getByRole("button", { name: "Create" }));
      await user.click(await screen.findByRole("button", { name: /done|close/i }));
    }
    const keys = await screen.findByRole("table", { name: "Team keys" });
    expect(within(keys).getByText("one")).toBeInTheDocument();
    expect(within(keys).getByText("two")).toBeInTheDocument();
    const created = fake.calls.filter((c) => c.method === "POST" && c.path === "/keys");
    expect(created.map((c) => (c.body as { team_id: string }).team_id)).toEqual(["team_1", "team_1"]);

    await user.type(screen.getByLabelText("Budget, monthly (USD)"), "25");
    await user.click(screen.getByRole("button", { name: "Save budgets" }));
    await screen.findByText("Spent $0.0000");
    expect(fake.calls.find((c) => c.method === "PUT" && c.path === "/teams/team_1/budgets/monthly")?.body).toEqual({ limit_usd: 25 });
  });

  it("saving a team policy keeps the fields the form does not show", async () => {
    const fake = teamsFake();
    fake.state.policy = { required_metadata: ["app"], rate_limits: { max_parallel: 3 } };
    const { user } = await renderApp("/teams", { wrapFetch: fake.wrap });
    await user.type(await screen.findByLabelText("Denied models"), "openai/*");
    await user.type(screen.getByLabelText("Requests per minute, per key"), "60");
    await user.click(screen.getByRole("button", { name: "Save policy" }));
    await waitFor(() =>
      expect(fake.calls.find((c) => c.method === "PUT" && c.path === "/org/policy")?.body).toEqual({
        required_metadata: ["app"],
        deny: ["openai/*"],
        rate_limits: { max_parallel: 3, rpm: 60 },
      }),
    );
  });
});
