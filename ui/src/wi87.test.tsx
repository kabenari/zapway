import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { key, requestTypes } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const on = () =>
  requestTypes({ configured: true, enabled: true, model: "dec/m", pay_key_id: "key_1", key_ids: ["key_1"], receivers: ["dec"] });

describe("smart routing page", () => {
  it("shows an example with a text version, a pause button and a still picture for reduced motion", async () => {
    const { user } = await renderApp("/smart-routing");
    expect(await screen.findByText("Send easy requests to cheaper models and hard ones to stronger models.")).toBeInTheDocument();
    const figure = screen.getByRole("figure");
    expect(within(figure).getByText("Example")).toBeInTheDocument();
    expect(within(figure).getByText(/example money/)).toBeInTheDocument();
    expect(within(figure).getAllByRole("listitem")).toHaveLength(5);
    expect(within(figure).getByText(/goes straight to your default model/)).toBeInTheDocument();
    const picture = within(figure).getByRole("img");
    expect(picture).toHaveAttribute("data-paused", "false");
    await user.click(within(figure).getByRole("button", { name: "Pause" }));
    expect(picture).toHaveAttribute("data-paused", "true");
    expect(within(figure).getByRole("button", { name: "Play" })).toBeInTheDocument();
    // Every routing animation is switched on only for readers who accept motion.
    const styles = readFileSync("src/styles.css", "utf8");
    const moving = styles.indexOf("@media (prefers-reduced-motion: no-preference)");
    expect(moving).toBeGreaterThan(0);
    expect(styles.indexOf("animation-name: routing-")).toBeGreaterThan(moving);
    expect(screen.getByText("Watch only. Nothing about your calls changes.")).toBeInTheDocument();
  });

  it("sets up in three steps and names the receiver before switching on", async () => {
    const { fake, user } = await renderApp("/smart-routing", { state: { keys: [key()] } });
    await user.click(await screen.findByRole("button", { name: "See my request types" }));
    const form = await screen.findByRole("form", { name: "Set up request types" });
    await within(within(form).getByLabelText("Decision model")).findByRole("option", { name: "dec/m" });
    await user.selectOptions(within(form).getByLabelText("Decision model"), "dec/m");
    expect(within(form).getByText(/Request text is sent to Decider Inc\./)).toBeInTheDocument();
    await user.click(within(within(form).getByRole("group", { name: "Keys" })).getByLabelText("ci"));
    expect(within(form).getByText("not known yet")).toBeInTheDocument();
    await user.selectOptions(within(form).getByLabelText("Key that pays for labels"), "key_1");
    await user.click(within(form).getByRole("button", { name: "Switch on" }));
    const dialog = await screen.findByRole("dialog", { name: "Send request text to Decider Inc?" });
    expect(fake.callsTo("PUT", /^\/request-types\/settings$/)).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Switch on" }));
    await waitFor(() => expect(fake.callsTo("PUT", /^\/request-types\/settings$/)).toHaveLength(1));
    expect(fake.callsTo("PUT", /request-types/)[0]?.body).toMatchObject({
      enabled: true, model: "dec/m", pay_key_id: "key_1", key_ids: ["key_1"], share: 10, daily_cap_usd: 1, confirm_receiver: ["dec"],
    });
    expect(await screen.findByText("Watching your request types")).toBeInTheDocument();
  });

  it("says the try box pays, and shows the accuracy check", async () => {
    const { fake, user } = await renderApp("/smart-routing", { state: { requestTypes: on(), keys: [key()] } });
    const box = await screen.findByRole("form", { name: "Try it" });
    expect(within(box).getByText(/one small paid call/)).toBeInTheDocument();
    await user.type(within(box).getByLabelText("A request to label"), "Translate hello");
    await user.click(within(box).getByRole("button", { name: "Label it" }));
    expect(await within(box).findByRole("status")).toHaveTextContent("Difficulty simple (90% sure), kind chat (80% sure).");
    await user.click(screen.getByRole("button", { name: "Run the check" }));
    expect(await screen.findByText(/Ran 30 of 40 examples/)).toHaveTextContent("Stopped early");
    expect(screen.getByText("9 of 12")).toBeInTheDocument();
    expect(fake.callsTo("POST", /accuracy$/)[0]?.body).toEqual({});
  });

  it("shows types, serving models and an estimate with its method, and switches off", async () => {
    const { fake, user } = await renderApp("/smart-routing", {
      state: {
        requestTypes: on(),
        requestTypeSummary: {
          from: "2026-05-02T00:00:00Z", to: "2026-06-01T00:00:00Z", group: "key", labelled: 5, private: 2, failed: 1,
          groups: [{ id: "key_1", name: "ci", labelled: 5, difficulty: { simple: 4, hard: 1 }, kinds: { chat: 5 } }],
          models: [{ model: "openai/big", labelled: 5 }], difficulty_confidence: 0.9, kind_confidence: 0.8,
          label_cost_usd: 0.001, label_ms: 90, dropped: 3, capped: 4,
          estimate: { saved_usd: 0.25, counted: 4, min_confidence: 0.6 },
        },
      },
    });
    const results = await screen.findByRole("region", { name: "Your request types" });
    expect(await within(results).findByText("simple 4, hard 1")).toBeInTheDocument();
    expect(within(results).getByText("openai/big")).toBeInTheDocument();
    expect(within(results).getByRole("heading", { name: "Estimate: $0.25 saved" })).toBeInTheDocument();
    expect(within(results).getByText(/Only labelled requests are counted/)).toHaveTextContent("was not measured");
    expect(within(results).getByRole("option", { name: "Agent" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Switch off" }));
    await waitFor(() => expect(fake.callsTo("PUT", /request-types/)[0]?.body).toEqual({ enabled: false }));
  });

});
