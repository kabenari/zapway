import { screen } from "@testing-library/react";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import { renderApp } from "@/test/render";

const root = import.meta.dirname;
const css = readFileSync(join(root, "styles.css"), "utf8");
const themeScript = readFileSync(join(root, "../public/theme.js"), "utf8");

const tokens = Object.fromEntries(
  [...css.matchAll(/--([\w-]+): light-dark\((#[0-9a-f]{6}), (#[0-9a-f]{6})\);/g)].map((m) => [m[1], [m[2], m[3]] as const]),
);

function luminance(hex: string): number {
  const [r = 0, g = 0, b = 0] = [1, 3, 5].map((i) => {
    const c = Number.parseInt(hex.slice(i, i + 2), 16) / 255;
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
  const [hi = 0, lo = 0] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi + 0.05) / (lo + 0.05);
}

/** Every text colour with every background it is used on. */
const textPairs: [string, string[]][] = [
  ["ink", ["page", "soft", "hover"]],
  ["muted", ["page", "soft", "hover"]],
  ["accent", ["page", "soft"]],
  ["accent-ink", ["accent-soft"]],
  ["primary-ink", ["primary"]],
  ["danger", ["page", "soft", "danger-soft"]],
  ["danger-solid-ink", ["danger-solid"]],
  ["success", ["page", "success-soft"]],
  ["warning", ["page", "soft", "warning-soft"]],
];

describe("colour tokens", () => {
  it.each([
    ["light", 0],
    ["dark", 1],
  ] as const)("meet WCAG AA in %s mode", (_, mode) => {
    const colour = (name: string) => tokens[name]?.[mode] ?? expect.fail(`no token ${name}`);
    const low: string[] = [];
    for (const [text, grounds] of textPairs) {
      for (const ground of grounds) {
        const ratio = contrast(colour(text), colour(ground));
        if (ratio < 4.5) low.push(`${text} on ${ground}: ${ratio.toFixed(2)}`);
      }
    }
    // Field borders and chart marks need 3:1 against the page.
    for (const mark of ["line-strong", "accent"]) {
      if (contrast(colour(mark), colour("page")) < 3) low.push(`${mark} on page`);
    }
    expect(low).toEqual([]);
  });

  it("are the only place a raw colour is written", () => {
    const walk = (dir: string): string[] =>
      readdirSync(dir, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(join(dir, e.name)) : [join(dir, e.name)]));
    const raw =
      /#[0-9a-fA-F]{3}(?:[0-9a-fA-F]{3})?\b|\b(?:rgb|rgba|hsl|hsla|oklch)\(|-(?:white|black)\b|-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d{2,3}\b/;
    const offenders = walk(root)
      .filter((f) => /\.tsx?$/.test(f) && !/\.test\.tsx?$/.test(f) && !/api[/\\]schema\.d\.ts$/.test(f))
      .filter((f) => raw.test(readFileSync(f, "utf8")))
      .map((f) => relative(root, f));
    expect(offenders).toEqual([]);
  });
});

/** boot runs public/theme.js as a fresh page load would. */
const boot = () => {
  delete document.documentElement.dataset.theme;
  new Function(themeScript)();
};

describe("theme choice", () => {
  afterEach(() => {
    localStorage.clear();
    delete document.documentElement.dataset.theme;
  });

  it("applies at once, survives a reload before the app runs, and can follow the computer again", async () => {
    const { user } = await renderApp("/keys");
    const select = await screen.findByLabelText("Theme");
    expect(select).toHaveValue("system");
    await user.selectOptions(select, "dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    boot();
    expect(document.documentElement.dataset.theme).toBe("dark");
    await user.selectOptions(select, "system");
    boot();
    expect(document.documentElement.dataset.theme).toBeUndefined();
  });

  it("is loaded from a file in <head>, never inline", () => {
    const html = readFileSync(join(root, "../index.html"), "utf8");
    expect(html).toContain('<script src="/theme.js"></script>');
    expect(html.indexOf("/theme.js")).toBeLessThan(html.indexOf("</head>"));
    expect(html).not.toMatch(/<script>|<script type="module">/);
  });
});
