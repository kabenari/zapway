import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Config } from "@/api/wi24Queries";
import { key, requestTypes } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const NOW = "2026-06-01T12:00:00Z";

const smart: Config = {
  id: "cfg_1",
  name: "by-type",
  version: 1,
  created_at: NOW,
  updated_at: NOW,
  body: {
    strategy: {
      mode: "smart",
      smart: {
        decision: { model: "dec/m", receivers: ["dec"] },
        share: 5,
        default: "mid",
        answers: {
          difficulty: [{ value: "simple", description: "d" }, { value: "hard", description: "d" }],
          kinds: [{ value: "chat", description: "d" }, { value: "code", description: "d" }],
        },
        table: { chat: { simple: "small" } },
      },
    },
    targets: [{ name: "small", model: "p/s" }, { name: "mid", model: "p/m" }],
  } as unknown as Config["body"],
};

const answers = (difficulties: string[], kinds: string[]) => ({
  difficulty: difficulties.map((value) => ({ value, description: "d" })),
  kinds: kinds.map((value) => ({ value, description: "d" })),
});
const standard = answers(["simple", "medium", "hard"], ["chat", "extract", "summarise", "write", "code", "reason", "poem"]);

const pick = {
  created_at: NOW, trace_id: "t1", config_id: "cfg_1", key_id: "key_1", team_id: "", reason: "labelled", kind: "code",
  kind_confidence: 0.9, difficulty: "hard", difficulty_confidence: 0.9, target: "mid", provider: "p", model: "big-model",
  label_model: "dec/m", label_cost_usd: 0.00028, label_ms: 120,
};

describe("route by request type", () => {
  it("sets up with share off after naming who gets the text", async () => {
    const { fake, user } = await renderApp("/smart-routing", { state: { requestTypes: requestTypes({ answers: standard }) } });
    const section = await screen.findByRole("region", { name: "Route by request type" });
    await user.click(await within(section).findByRole("button", { name: "Set up routing" }));
    const form = await screen.findByRole("form", { name: "Set up routing" });
    for (const [i, model] of ["p/s", "p/m", "p/l"].entries()) {
      await user.type(within(form).getByLabelText(`Target ${i + 1} model`), model);
      expect(within(form).getByRole("button", { name: "Create" })).toBeDisabled();
      await user.type(within(form).getByLabelText(`Target ${i + 1} longest input (tokens)`), "8000");
    }
    await within(within(form).getByLabelText("Decision model")).findByRole("option", { name: "dec/m" });
    await user.selectOptions(within(form).getByLabelText("Decision model"), "dec/m");
    // The example table of three targets can be edited.
    const wanted = {
      extract: ["small", "small", "mid"],
      chat: ["small", "mid", "mid"],
      summarise: ["small", "mid", "mid"],
      write: ["small", "mid", "mid"],
      code: ["mid", "strong", "strong"],
      reason: ["mid", "strong", "strong"],
      poem: ["", "", ""],
    };
    for (const [kind, row] of Object.entries(wanted)) {
      for (const [i, level] of ["simple", "medium", "hard"].entries()) {
        expect(within(form).getByLabelText(`${kind}, ${level}`)).toHaveValue(row[i]);
      }
    }
    await user.selectOptions(within(form).getByLabelText("chat, hard"), "strong");
    await user.click(within(form).getByRole("button", { name: "Create" }));
    const dialog = await screen.findByRole("dialog", { name: "Send request text to Decider Inc?" });
    expect(fake.callsTo("POST", /^\/configs$/)).toHaveLength(0);
    await user.click(within(dialog).getByRole("button", { name: "Create" }));
    await waitFor(() => expect(fake.callsTo("POST", /^\/configs$/)).toHaveLength(1));
    expect(fake.callsTo("POST", /^\/configs$/)[0]?.body).toMatchObject({
      body: {
        strategy: { mode: "smart", smart: { share: 0, default: "mid", decision: { model: "dec/m", receivers: ["dec"], time_limit_ms: 300 },
          table: { chat: { simple: "small", medium: "mid", hard: "strong" }, reason: { simple: "mid" } } } },
        targets: ["p/s", "p/m", "p/l"].map((model) => ({ model, tools: false, images: false, max_input_tokens: 8000 })),
      },
    });
    expect(await screen.findByText("Off")).toBeInTheDocument();
  });

  it("guesses nothing for other than three difficulties", async () => {
    const { user } = await renderApp("/smart-routing", {
      state: { requestTypes: requestTypes({ answers: answers(["easy", "hard"], ["chat", "code"]) }) },
    });
    await user.click(await screen.findByRole("button", { name: "Set up routing" }));
    const form = await screen.findByRole("form", { name: "Set up routing" });
    for (const cell of ["chat, easy", "chat, hard", "code, easy", "code, hard"]) {
      expect(within(form).getByLabelText(cell)).toHaveValue("");
    }
  });

  it("edits the table and the share, and shows keys and figures", async () => {
    const { fake, user } = await renderApp("/smart-routing", {
      state: {
        configs: [structuredClone(smart)],
        keys: [key({ config_id: "cfg_1" })],
        routePickSummary: {
          from: NOW, to: NOW, requests: 7, asked: 6, mean_label_ms: 90, p95_label_ms: 250, dropped: 0, label_cost_usd: 0.002,
          groups: [
            { reason: "slow", target: "mid", requests: 7, label_cost_usd: 0 },
            { reason: "labelled", target: "small", requests: 1, label_cost_usd: 0.002 },
          ],
        },
      },
    });
    const section = await screen.findByRole("region", { name: "Route by request type" });
    expect(await within(section).findByText("Decision model too slow")).toBeInTheDocument();
    expect(within(section).getByText(/Used by ci\./)).toBeInTheDocument();
    expect(within(section).getByText("not counted")).toBeInTheDocument();
    expect(within(section).getByText("Read by the decision model")).toBeInTheDocument();
    expect(within(section).getByText(/Late answers are billed too/)).toBeInTheDocument();
    expect(within(section).getByText(/250 ms for the slowest/)).toBeInTheDocument();
    expect(within(section).queryByText(/saved|saving/i)).not.toBeInTheDocument();
    const share = within(section).getByLabelText("Share of conversations routed by type");
    expect(share).toHaveAttribute("aria-valuetext", "5%");
    fireEvent.change(share, { target: { value: "0" } });
    expect(within(section).getByText("Off")).toBeInTheDocument();
    await user.selectOptions(within(section).getByLabelText("code, hard"), "mid");
    await user.click(within(section).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(fake.callsTo("PATCH", /^\/configs\/cfg_1$/)).toHaveLength(1));
    expect(fake.callsTo("PATCH", /configs/)[0]?.body).toMatchObject({
      body: { strategy: { smart: { share: 0, table: { chat: { simple: "small" }, code: { hard: "mid" } } } } },
    });
  });

  it("plays real picks without the word Example, with a pause and a text version", async () => {
    const { user } = await renderApp("/smart-routing", { state: { routePicks: [pick] } });
    await screen.findByText("Your requests");
    const figure = screen.getByRole("figure");
    expect(within(figure).queryByText("Example")).not.toBeInTheDocument();
    expect(within(figure).getByRole("listitem")).toHaveTextContent("code, hard: went to mid (p/big-model), 120 ms, $0.00028.");
    await user.click(within(figure).getByRole("button", { name: "Pause" }));
    expect(within(figure).getByRole("img")).toHaveAttribute("data-paused", "true");
  });

  it("says why a late or failed read has no type", async () => {
    await renderApp("/smart-routing", {
      state: { routePicks: [{ ...pick, reason: "slow", kind: "", difficulty: "", label_cost_usd: 0, label_ms: 300 }] },
    });
    await screen.findByText("Your requests");
    expect(within(screen.getByRole("figure")).getByRole("listitem")).toHaveTextContent(
      "Decision model too slow: went to mid (p/big-model), 300 ms, cost not counted.",
    );
  });

  it("stays the example with no picks, and names the table's target in the try box", async () => {
    const { user } = await renderApp("/smart-routing", {
      state: {
        configs: [structuredClone(smart)],
        requestTypes: requestTypes({ configured: true, model: "dec/m", pay_key_id: "key_1" }),
      },
    });
    expect(within(await screen.findByRole("figure")).getByText("Example")).toBeInTheDocument();
    const box = await screen.findByRole("form", { name: "Try it" });
    await user.type(within(box).getByLabelText("A request to label"), "hi");
    await user.click(within(box).getByRole("button", { name: "Label it" }));
    expect(await within(box).findByText(/by-type sends this type to/)).toHaveTextContent("small");
  });

  it("shows a smart config read-only in the builder", async () => {
    const { user } = await renderApp("/configs", { state: { configs: [structuredClone(smart)] } });
    await user.click(await screen.findByRole("button", { name: /Edit/ }));
    expect(await screen.findByText(/This config routes by request type/)).toBeInTheDocument();
    expect(screen.queryByLabelText("Root strategy")).not.toBeInTheDocument();
  });
});
