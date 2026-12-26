import { screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { Finding } from "@/api/security";
import { renderApp } from "@/test/render";

const NOW = "2026-06-01T12:00:00Z";

function finding(id: string, severity: Finding["severity"], title: string): Finding {
  return {
    id, severity, title, kind: "cost_spike", subject_type: "key", subject_id: "key_1",
    detail: { key_id: "key_1" }, status: "open", first_seen: NOW, last_seen: NOW,
  };
}

/** securityFake answers the findings routes; everything else goes to the shared fake. */
function securityFake() {
  const findings = [finding("find_1", "low", "Key is unused"), finding("find_2", "high", "Key spent too much")];
  const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  const wrap =
    (inner: typeof fetch): typeof fetch =>
    async (input, init) => {
      const req = input instanceof Request ? input : new Request(new URL(String(input), "http://gw.test"), init);
      const url = new URL(req.url);
      const path = url.pathname.replace(/^\/api\/v1/, "");
      if (path === "/security/advisories") return json({ enabled: false, components: 3, sources: [] });
      if (!path.startsWith("/security/findings")) return inner(req);
      if (req.method === "PATCH") {
        const f = findings.find((x) => path.endsWith(x.id))!;
        f.status = ((await req.json()) as { status: Finding["status"] }).status;
        return json(f);
      }
      const status = url.searchParams.get("status");
      return json({ data: findings.filter((f) => status === "all" || f.status === status), checks_enabled: true, last_scan: NOW });
    };
  return { wrap };
}

describe("security page (WI-48)", () => {
  it("lists findings worst first and dismisses one", async () => {
    const { user } = await renderApp("/security", { wrapFetch: securityFake().wrap });

    await screen.findByText("Key spent too much");
    const rows = screen.getAllByRole("row").slice(1);
    expect(rows[0]).toHaveTextContent("Key spent too much");
    expect(rows[1]).toHaveTextContent("Key is unused");

    await user.click(within(rows[0]!).getByRole("button", { name: "Dismiss" }));
    await waitFor(() => expect(screen.queryByText("Key spent too much")).not.toBeInTheDocument());

    await user.selectOptions(screen.getByLabelText("Show"), "dismissed");
    expect(await screen.findByRole("button", { name: "Reopen" })).toBeInTheDocument();
  });
});

describe("advisory downloads (WI-49)", () => {
  it("are off until allowed, and show the age of each copy", async () => {
    let enabled = false;
    const wrap =
      (inner: typeof fetch): typeof fetch =>
      async (input, init) => {
        const req = input instanceof Request ? input : new Request(new URL(String(input), "http://gw.test"), init);
        const path = new URL(req.url).pathname.replace(/^\/api\/v1/, "");
        if (path === "/security/findings") return securityFake().wrap(inner)(req);
        if (path !== "/security/advisories") return inner(req);
        if (req.method === "PUT") enabled = ((await req.json()) as { enabled: boolean }).enabled;
        const old = new Date(Date.now() - 3 * 24 * 60 * 60 * 1000).toISOString();
        const sources = enabled ? [{ source: "osv-go", fetched_at: old, attempted_at: NOW, error: "the download failed" }] : [];
        return new Response(JSON.stringify({ enabled, components: 3, sources }), { headers: { "Content-Type": "application/json" } });
      };
    const { user } = await renderApp("/security", { wrapFetch: wrap });

    await user.click(await screen.findByRole("button", { name: "Allow downloads" }));
    expect(await screen.findByText(/OSV, Go: 3 days old\. Last try: the download failed/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Stop downloads" })).toBeInTheDocument();
  });
});
