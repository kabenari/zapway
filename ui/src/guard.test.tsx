import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser, key } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

describe("login guard", () => {
  it("redirects a 401 from getMe to /login?redirect=<path>", async () => {
    const { app } = await renderApp("/keys", { loggedIn: false });
    await waitFor(() => expect(app.router.state.location.pathname).toBe("/login"));
    expect(app.router.state.location.search).toEqual({ redirect: "/keys" });
    expect(await screen.findByRole("heading", { name: /sign in/i })).toBeInTheDocument();
  });

  it("shows RoleNotice to a viewer instead of the pages", async () => {
    await renderApp("/keys", { state: { user: { ...adminUser, role: "viewer" } } });
    expect(await screen.findByText(/cannot manage the gateway yet/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Sign out" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Keys" })).not.toBeInTheDocument();
  });

  it("shows the shell to an admin", async () => {
    await renderApp("/keys");
    expect(await screen.findByRole("navigation", { name: "Main" })).toBeInTheDocument();
    expect(screen.getByText(adminUser.email)).toBeInTheDocument();
  });

  it("sign out calls logout, clears the cache and lands on /login", async () => {
    const { user, app, fake } = await renderApp("/keys");
    await user.click(await screen.findByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(app.router.state.location.pathname).toBe("/login"));
    expect(fake.callsTo("POST", /^\/auth\/logout$/)).toHaveLength(1);
    expect(fake.state.session).toBe(false);
    // The login page's own public question, which is about no user, may be there.
    const cached = app.queryClient.getQueryCache().getAll().filter((q) => q.queryKey[0] !== "auth-options");
    expect(cached.filter((q) => q.state.data !== undefined)).toHaveLength(0);
  });

  it("a 401 from any later call returns to /login", async () => {
    const { user, app, fake } = await renderApp("/keys", { state: { keys: [key()] } });
    await screen.findByRole("table", { name: "Keys" });
    fake.state.session = false; // expiry, restart or a disabled user
    await user.click(screen.getByRole("button", { name: "Disable ci" }));
    await waitFor(() => expect(app.router.state.location.pathname).toBe("/login"));
    expect(app.router.state.location.search).toEqual({ redirect: "/keys" });
  });
});
