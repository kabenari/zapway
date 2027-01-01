import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { adminUser } from "@/test/fakeApi";
import { renderApp } from "@/test/render";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

describe("default skills (WI-71)", () => {
  it("lists the shipped skills, adds one and copies one to edit", async () => {
    const added: string[] = [];
    const md = "---\nname: error-summary\ndescription: d\n---\n\nbody\n";
    const wrapFetch =
      (inner: typeof fetch): typeof fetch =>
      async (input, init) => {
        const req = new Request(input as RequestInfo, init);
        const path = new URL(req.url).pathname.replace("/api/v1", "");
        if (path === "/default-skills") return json({ data: [{ name: "error-summary", description: "What failed.", skill_md: md, skill_id: "" }] });
        if (path === "/default-skills/error-summary") {
          added.push(req.method);
          return json({ id: "skill_1", name: "error-summary" }, 201);
        }
        if (path === "/skills") return json({ data: [] });
        return inner(req);
      };
    const { user } = await renderApp("/skills", { wrapFetch, state: { user: adminUser } });
    const section = await screen.findByRole("region", { name: "Default skills" });
    await user.click(within(section).getByRole("button", { name: "Copy error-summary" }));
    expect(screen.getByLabelText("New SKILL.md")).toHaveValue(md.replace("name: error-summary", "name: my-error-summary"));
    await user.keyboard("{Escape}");
    await user.click(await within(section).findByRole("button", { name: "Add error-summary" }));
    await waitFor(() => expect(added).toEqual(["POST"]));
  });
});
