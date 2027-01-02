import { screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const pages = [
  ["Overview", "/overview"],
  ["Analytics", "/analytics"],
  ["Logs", "/logs"],
  ["Audit", "/audit"],
  ["Providers", "/providers"],
  ["Models", "/models"],
  ["Configs", "/configs"],
  ["Smart routing", "/smart-routing"],
  ["Keys", "/keys"],
  ["Policies", "/policies"],
  ["Teams", "/teams"],
  ["Users", "/users"],
  ["Playground", "/playground"],
] as const;

const nav = () => screen.findByRole("navigation", { name: "Main" });

function phone() {
  vi.stubGlobal("matchMedia", () => ({ matches: true, addEventListener: () => {}, removeEventListener: () => {} }));
}

afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("sidebar", () => {
  it("reaches every page and marks only the current one", async () => {
    const { user, app } = await renderApp("/keys");
    for (const [label, path] of pages) {
      await user.click(within(await nav()).getByRole("link", { name: label }));
      await waitFor(() => expect(app.router.state.location.pathname).toBe(path));
      await waitFor(() => {
        const current = within(screen.getByRole("navigation", { name: "Main" }))
          .getAllByRole("link")
          .filter((l) => l.hasAttribute("aria-current"));
        expect(current.map((l) => l.textContent)).toEqual([label]);
      });
    }
  });

  it("names its groups for screen readers", async () => {
    await renderApp("/keys");
    const main = await nav();
    for (const group of ["Monitor", "Models", "Access", "Tools"]) {
      expect(within(main).getByRole("list", { name: group })).toBeInTheDocument();
    }
  });

  it("keeps Teams highlighted on a service account page", async () => {
    await renderApp("/service-accounts/sa_1");
    expect(within(await nav()).getByRole("link", { name: "Teams" })).toHaveAttribute("aria-current");
  });

  it("opens a page from the keyboard", async () => {
    const { user, app } = await renderApp("/keys");
    within(await nav()).getByRole("link", { name: "Policies" }).focus();
    await user.keyboard("{Enter}");
    await waitFor(() => expect(app.router.state.location.pathname).toBe("/policies"));
  });

  it("collapses, remembers it and expands again", async () => {
    const first = await renderApp("/keys");
    await first.user.click(await screen.findByRole("button", { name: "Collapse sidebar" }));
    // Collapsed, the links stay as icons with their names; the account block is hidden.
    expect(within(await nav()).getByRole("link", { name: "Keys" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Sign out" })).not.toBeInTheDocument();
    first.unmount();

    const { user } = await renderApp("/keys");
    const expand = await screen.findByRole("button", { name: "Expand sidebar" });
    expect(expand).toHaveAttribute("aria-expanded", "false");
    await user.click(expand);
    expect(await nav()).toBeInTheDocument();
  });

  it("on a phone, sits behind a Menu button that closes on Escape and on navigation", async () => {
    phone();
    const { user, app } = await renderApp("/keys");
    const menu = await screen.findByRole("button", { name: "Menu" });
    expect(screen.queryByRole("navigation", { name: "Main" })).not.toBeInTheDocument();

    await user.click(menu);
    expect(screen.getByText(adminUser.email)).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(menu).toHaveFocus());

    await user.click(menu);
    await user.click(within(await nav()).getByRole("link", { name: "Logs" }));
    await waitFor(() => expect(app.router.state.location.pathname).toBe("/logs"));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });
});
