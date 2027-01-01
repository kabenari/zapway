import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { renderApp } from "@/test/render";

describe("outside services", () => {
  it("lists them apart and says who gets the text", async () => {
    const { user } = await renderApp("/guardrails");
    const outside = await screen.findByRole("list", { name: "Outside services" });
    expect(await within(outside).findByText("Sends the text to Lakera.")).toBeInTheDocument();
    expect(within(outside).getByRole("link", { name: "Lakera Guard documentation" })).toHaveAttribute("href", "https://docs.lakera.ai/docs/api/guard");
    expect(within(screen.getByRole("list", { name: "Your own checks" })).queryByText("Lakera Guard")).not.toBeInTheDocument();
    await user.click(within(outside).getByRole("button", { name: "Set up Lakera Guard" }));
    const form = await screen.findByRole("form", { name: "New guardrail" });
    expect(within(form).getByText("Text is sent to: Lakera Guard")).toBeInTheDocument();
  });
});
