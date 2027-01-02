import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderApp } from "@/test/render";

describe("WI-82", () => {
  it("stops model traffic only after the word is typed", async () => {
    const { user, fake } = await renderApp("/security");
    await user.click(await screen.findByRole("button", { name: "Stop all model traffic" }));
    const dialog = await screen.findByRole("dialog");
    const confirm = within(dialog).getByRole("button", { name: "Stop traffic" });
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByLabelText("Type STOP to confirm"), "STOP");
    await user.click(confirm);
    await waitFor(() => expect(fake.callsTo("POST", /^\/traffic\/stop$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/traffic\/stop$/)[0]?.body).toEqual({ confirm: "STOP" });
  });

  it("shows why a key was paused and resumes it", async () => {
    const key = { key_id: "key_1", key_name: "ci", exempt: false, paused_at: "2026-06-01T12:00:00Z", would_pause_at: null, reason: "it looked stolen" };
    const { user, fake } = await renderApp("/security", {
      wrapFetch: (inner) =>
        (async (...a: Parameters<typeof fetch>) =>
          new URL((a[0] as Request).url).pathname.endsWith("/protection")
            ? new Response(JSON.stringify({ mode: "on", available: true, stopped_at: null, keys: [key] }), {
                headers: { "Content-Type": "application/json" },
              })
            : inner(...a)) as typeof fetch,
    });
    const list = await screen.findByRole("list", { name: "Keys auto-protect acted on" });
    expect(await within(list).findByText("it looked stolen")).toBeInTheDocument();
    await user.click(within(list).getByRole("button", { name: "Resume ci" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/keys\/key_1\/resume$/)).toHaveLength(1));
  });
});
