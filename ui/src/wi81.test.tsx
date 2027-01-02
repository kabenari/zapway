import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ADMIN_PASSWORD, adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

describe("WI-81", () => {
  it("asks for the second step only after the password is accepted", async () => {
    const { user, fake, app } = await renderApp("/login", { loggedIn: false });
    fake.fail("POST", /^\/auth\/login$/, 401, "second_factor_required", "enter the code");
    await user.type(await screen.findByLabelText("Email"), adminUser.email);
    await user.type(screen.getByLabelText("Password"), ADMIN_PASSWORD);
    expect(screen.queryByLabelText(/Code from your authenticator/)).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    await user.type(await screen.findByLabelText(/Code from your authenticator/), "123456");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Sign in" }));
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeInTheDocument();
    expect(app.router.state.location.pathname).toBe("/overview");
    expect(fake.calls.filter((c) => c.path === "/auth/login").at(-1)?.body).toMatchObject({ code: "123456" });
  });

  it("holds a user at the setup screen while two-step login is required, and shows the codes once", async () => {
    const { user } = await renderApp("/keys", { state: { user: { ...adminUser, two_step_required: true } } });
    expect(await screen.findByRole("heading", { name: "Set up two-step login" })).toBeInTheDocument();
    await user.type(screen.getByLabelText("Password"), ADMIN_PASSWORD);
    await user.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByLabelText("Authenticator key")).toHaveTextContent("JBSWY3DPEHPK3PXP");
    await user.type(screen.getByLabelText("Code"), "123456");
    await user.click(screen.getByRole("button", { name: "Turn on" }));
    expect(await screen.findByRole("list", { name: "Recovery codes" })).toHaveTextContent("aaaa-bbbb");
  });

  it("sends the token from the link's fragment with the new password", async () => {
    const { user, fake } = await renderApp("/reset-password#token=abc123", { loggedIn: false });
    await user.type(await screen.findByLabelText("New password"), "an entirely new long phrase");
    await user.type(screen.getByLabelText("Repeat new password"), "an entirely new long phrase");
    await user.click(screen.getByRole("button", { name: "Set password" }));
    expect(await screen.findByRole("status")).toHaveTextContent("Password changed");
    expect(fake.calls.at(-1)?.body).toEqual({ token: "abc123", password: "an entirely new long phrase" });
  });
});
