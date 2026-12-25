import { execFileSync, spawnSync } from "node:child_process";
import { describe, expect, it } from "vitest";
import type { PlaygroundChat } from "@/api/playground";
import { curlSnippet, pythonSnippet, typescriptSnippet } from "./snippets";

const nasty = "it's \"quoted\"\n$HOME `id` $(id) \\ back ''' é 漢 \u2028 end";
const request: PlaygroundChat = {
  model: "openai/gpt-5",
  messages: [{ role: "user", content: nasty }],
  temperature: 0.7,
  max_tokens: 512,
};
const metadata = { env: "dev", who: "o'hara é" };
const notes = ['Key "a\u2028rm -rf /\nb".'];

describe("snippets", () => {
  it("never inline a key and keep notes on one comment line", () => {
    for (const snippet of [curlSnippet, pythonSnippet, typescriptSnippet]) {
      const code = snippet("http://gw.test:8080/", request, metadata, notes);
      expect(code).toContain("ZAPWAY_API_KEY");
      expect(code).toContain("http://gw.test:8080/v1");
      expect(code.split("\n")[0]).toMatch(/^(#|\/\/) Key "a rm -rf \/ b"\.$/);
    }
  });

  it("curl passes the exact body and header through a shell", () => {
    const code = curlSnippet("http://gw.test", request, metadata, notes);
    execFileSync("sh", ["-n"], { input: code });
    // Replace curl with a function that prints its arguments.
    const out = execFileSync("sh", ["-s"], { input: `curl() { printf '%s\\0' "$@"; }\nZAPWAY_API_KEY=k\n${code}` }).toString();
    const args = out.split("\0");
    expect(JSON.parse(args[args.indexOf("-d") + 1] ?? "")).toEqual({ ...request, stream: true });
    const header = args.find((a) => a.startsWith("x-gw-metadata: ")) ?? "";
    expect(header).toMatch(/^[\x20-\x7e]+$/);
    expect(JSON.parse(header.slice("x-gw-metadata: ".length))).toEqual(metadata);
  });

  it("python parses and holds the exact prompt", (ctx) => {
    if (spawnSync("python3", ["--version"]).status !== 0) ctx.skip();
    const code = pythonSnippet("http://gw.test", request, metadata, notes);
    const script = [
      "import ast, json, sys",
      "tree = ast.parse(sys.stdin.read())",
      "call = next(n for n in ast.walk(tree) if isinstance(n, ast.Call) and getattr(n.func, 'attr', '') == 'create')",
      "print(json.dumps({k.arg: ast.literal_eval(k.value) for k in call.keywords}))",
    ].join("\n");
    const out = execFileSync("python3", ["-I", "-c", script], { input: code }).toString();
    const args = JSON.parse(out) as Record<string, unknown>;
    expect(args.messages).toEqual(request.messages);
    expect(JSON.parse((args.extra_headers as Record<string, string>)["x-gw-metadata"] ?? "")).toEqual(metadata);
  });

  it("omits the metadata header when there is none", () => {
    for (const snippet of [curlSnippet, pythonSnippet, typescriptSnippet]) {
      expect(snippet("http://gw.test", request, {})).not.toContain("x-gw-metadata");
    }
  });
});
