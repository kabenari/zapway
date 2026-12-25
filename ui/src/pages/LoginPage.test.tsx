import { dehydrate } from "@tanstack/react-query";
import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ADMIN_PASSWORD, adminUser, SESSION_TOKEN } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

async function fillAndSubmit(user: Awaited<ReturnType<typeof renderApp>>["user"], email: string, password: string) {
  await user.type(await screen.findByLabelText("Email"), email);
  await user.type(screen.getByLabelText("Password"), password);
  await user.click(screen.getByRole("button", { name: "Sign in" }));
}

describe("LoginPage", () => {
  it("lands on /overview after a successful login", async () => {
    const { user, app } = await renderApp("/login", { loggedIn: false });
    await fillAndSubmit(user, adminUser.email, ADMIN_PASSWORD);
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
    expect(app.router.state.location.pathname).toBe("/overview");
  });

  it("TestLoginDoesNotKeepToken: the token and password are in no cache or storage", async () => {
    const { user, app } = await renderApp("/login", { loggedIn: false });
    await fillAndSubmit(user, adminUser.email, ADMIN_PASSWORD);
    await screen.findByRole("heading", { name: "Overview" });
    const everything = JSON.stringify({
      queries: dehydrate(app.queryClient, { shouldDehydrateMutation: () => true }),
      cache: app.queryClient.getQueryCache().getAll().map((q) => q.state.data),
      mutations: app.queryClient.getMutationCache().getAll().map((m) => [m.state.data, m.state.variables]),
      local: { ...localStorage },
      session: { ...sessionStorage },
    });
    expect(everything).not.toContain("zws_");
    expect(everything).not.toContain(SESSION_TOKEN);
    expect(everything).not.toContain(ADMIN_PASSWORD);
    expect(document.cookie).toBe("");
  });

  it("shows the server message on 401", async () => {
    const { user } = await renderApp("/login", { loggedIn: false });
    await fillAndSubmit(user, adminUser.email, "wrong");
    expect(await screen.findByRole("alert")).toHaveTextContent("Invalid email or password.");
  });

  it("shows the retry time on 429", async () => {
    const { user, fake } = await renderApp("/login", { loggedIn: false });
    fake.fail("POST", /^\/auth\/login$/, 429, "rate_limited", "Too many failed logins.", { "Retry-After": "30" });
    await fillAndSubmit(user, adminUser.email, "x");
    expect(await screen.findByRole("alert")).toHaveTextContent("Too many attempts. Try again in 30 s");
  });

  it("disables the submit button while pending", async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((r) => (release = r));
    const { user } = await renderApp("/login", {
      loggedIn: false,
      wrapFetch: (inner) =>
        (async (...a: Parameters<typeof fetch>) => {
          if (new URL((a[0] as Request).url).pathname.endsWith("/auth/login")) await gate;
          return inner(...a);
        }) as typeof fetch,
    });
    await fillAndSubmit(user, adminUser.email, ADMIN_PASSWORD);
    await waitFor(() => expect(screen.getByRole("button", { name: "Sign in" })).toBeDisabled());
    release();
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
  });

  it("blocks empty fields inline without calling the API", async () => {
    const { user, fake } = await renderApp("/login", { loggedIn: false });
    await user.click(await screen.findByRole("button", { name: "Sign in" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Enter your email and password.");
    expect(fake.callsTo("POST", /login/)).toHaveLength(0);
  });

  it.each([
    ["an in-app path is honoured", "/keys", "/keys"],
    ["a protocol-relative URL is refused", "//evil.example", "/overview"],
    ["an absolute URL is refused", "https://evil.example", "/overview"],
    ["a backslash path is refused", "/\\evil", "/overview"],
  ])("redirect: %s", async (_name, redirect, want) => {
    const { user, app } = await renderApp(`/login?redirect=${encodeURIComponent(redirect)}`, { loggedIn: false });
    await fillAndSubmit(user, adminUser.email, ADMIN_PASSWORD);
    await waitFor(() => expect(app.router.state.location.pathname).toBe(want));
    expect(await screen.findByRole("navigation", { name: "Main" })).toBeInTheDocument();
  });
});
