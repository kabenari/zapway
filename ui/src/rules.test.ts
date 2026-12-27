import { readdirSync, readFileSync } from "node:fs";
import { join, relative, sep } from "node:path";
import { describe, expect, it } from "vitest";

const root = join(import.meta.dirname, ".");

function walk(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? walk(join(dir, e.name)) : [join(dir, e.name)],
  );
}

const rel = (f: string) => relative(root, f).split(sep).join("/");
// Tests and the typed client are exempt: tests inject a fake fetch, client.ts is the one place that touches the network.
const sources = walk(root)
  .filter((f) => /\.(ts|tsx)$/.test(f))
  .filter((f) => !rel(f).startsWith("test/") && !/\.test\.tsx?$/.test(f) && rel(f) !== "api/client.ts" && rel(f) !== "api/schema.d.ts");

const forbidden: [string, RegExp][] = [
  ["fetch(", /\bfetch\(/],
  ["XMLHttpRequest", /XMLHttpRequest/],
  ["localStorage", /localStorage/],
  ["sessionStorage", /sessionStorage/],
  ["document.cookie", /document\.cookie/],
  ["console.", /\bconsole\./],
  ["dangerouslySetInnerHTML", /dangerouslySetInnerHTML/],
];

describe("browser rules (D6: the browser persists nothing)", () => {
  it("scans some sources", () => {
    expect(sources.length).toBeGreaterThan(10);
  });

  // The only stored preferences (sidebar collapsed or not, light or dark) hold no user or gateway data.
  const allowed: Record<string, string[]> = { localStorage: ["lib/sidebarPref.ts", "lib/themePref.ts"] };

  it.each(forbidden)("no source uses %s", (name, re) => {
    const offenders = sources.filter((f) => !allowed[name]?.includes(rel(f)) && re.test(readFileSync(f, "utf8"))).map(rel);
    expect(offenders).toEqual([]);
  });

  it("public/theme.js only reads the theme preference", () => {
    const script = readFileSync(join(root, "../public/theme.js"), "utf8");
    expect(script.match(/localStorage\.\w+\([^)]*\)/g)).toEqual(['localStorage.getItem("zapway.theme")']);
    for (const [name, re] of forbidden) if (name !== "localStorage") expect(re.test(script)).toBe(false);
  });

  it("api/client.ts is the only importer of openapi-fetch", () => {
    const offenders = walk(root)
      .filter((f) => /\.(ts|tsx)$/.test(f) && !/\.test\.tsx?$/.test(f) && rel(f) !== "api/client.ts")
      .filter((f) => readFileSync(f, "utf8").includes("openapi-fetch"))
      .map(rel);
    expect(offenders).toEqual([]);
  });
});
