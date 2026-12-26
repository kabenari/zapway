import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ADMIN_PASSWORD, adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

async function fill(user: Awaited<ReturnType<typeof renderApp>>["user"], current: string, next: string, repeat = next) {
  await user.click(await screen.findByRole("button", { name: "Change password" }));
  await user.type(screen.getByLabelText("Current password"), current);
  await user.type(screen.getByLabelText("New password"), next);
  await user.type(screen.getByLabelText("Repeat new password"), repeat);
  await user.click(screen.getByRole("button", { name: "Save" }));
}

describe("change password", () => {
  it("sends both passwords and stays signed in", async () => {
    const { user, fake } = await renderApp("/keys");
    await fill(user, ADMIN_PASSWORD, "another very long password");
    expect(await screen.findByText(/password changed/i)).toBeInTheDocument();
    expect(fake.calls.find((c) => c.path === "/auth/password")?.body).toEqual({
      current_password: ADMIN_PASSWORD,
      new_password: "another very long password",
    });
    expect(fake.state.session).toBe(true);
  });

  it("is offered to a viewer and shows a wrong current password", async () => {
    const { user } = await renderApp("/keys", { state: { user: { ...adminUser, role: "viewer" } } });
    await fill(user, "wrong", "another very long password");
    expect(await screen.findByRole("alert")).toHaveTextContent("current password is incorrect");
  });

  it("does not send mismatched passwords", async () => {
    const { user, fake } = await renderApp("/keys");
    await fill(user, ADMIN_PASSWORD, "another very long password", "something else entirely");
    expect(await screen.findByRole("alert")).toHaveTextContent("do not match");
    expect(fake.calls.some((c) => c.path === "/auth/password")).toBe(false);
  });
});
