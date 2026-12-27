import type { PlaygroundChat } from "@/api/playground";

/** Snippet is a code generator. No snippet ever holds a key: each reads ZAPWAY_API_KEY. */
export type Snippet = (baseUrl: string, request: PlaygroundChat, metadata: Record<string, string>, notes?: string[]) => string;

const base = (url: string) => `${url.replace(/\/+$/, "")}/v1`;

// Line terminators, including the two JavaScript also honours, would end a comment early.
const comment = (mark: string, notes: string[] = []) =>
  notes.map((n) => `${mark} ${n.replace(/[\r\n\u2028\u2029]+/g, " ")}\n`).join("");

// HTTP clients reject non-ASCII header values, and \uXXXX means the same in JSON.
const headerJson = (m: Record<string, string>) =>
  JSON.stringify(m).replace(/[\u007f-\uffff]/g, (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, "0")}`);

const shellQuote = (s: string) => `'${s.replaceAll("'", `'\\''`)}'`;

const hasKeys = (m: Record<string, string>) => Object.keys(m).length > 0;

export const curlSnippet: Snippet = (baseUrl, request, metadata, notes) => {
  const lines = [
    `curl -N ${shellQuote(`${base(baseUrl)}/chat/completions`)}`,
    `-H "Authorization: Bearer $ZAPWAY_API_KEY"`,
    `-H 'Content-Type: application/json'`,
    ...(hasKeys(metadata) ? [`-H ${shellQuote(`x-gw-metadata: ${headerJson(metadata)}`)}`] : []),
    `-d ${shellQuote(JSON.stringify({ ...request, stream: true }, null, 2))}`,
  ];
  return `${comment("#", notes)}${lines.join(" \\\n  ")}\n`;
};

/** pythonLiteral writes a JSON value as Python. JSON's string escapes are all valid Python. */
function pythonLiteral(v: unknown): string {
  if (v === null) return "None";
  if (typeof v === "boolean") return v ? "True" : "False";
  if (Array.isArray(v)) return `[${v.map(pythonLiteral).join(", ")}]`;
  if (typeof v === "object") {
    return `{${Object.entries(v)
      .map(([k, x]) => `${JSON.stringify(k)}: ${pythonLiteral(x)}`)
      .join(", ")}}`;
  }
  return JSON.stringify(v);
}

export const pythonSnippet: Snippet = (baseUrl, request, metadata, notes) => {
  const args = Object.entries(request).map(([k, v]) => `    ${k}=${pythonLiteral(v)},`);
  args.push("    stream=True,");
  if (hasKeys(metadata)) args.push(`    extra_headers={"x-gw-metadata": ${JSON.stringify(headerJson(metadata))}},`);
  return `${comment("#", notes)}import os

from openai import OpenAI

client = OpenAI(base_url=${JSON.stringify(base(baseUrl))}, api_key=os.environ["ZAPWAY_API_KEY"])

stream = client.chat.completions.create(
${args.join("\n")}
)
for chunk in stream:
    if chunk.choices:
        print(chunk.choices[0].delta.content or "", end="")
`;
};

export const typescriptSnippet: Snippet = (baseUrl, request, metadata, notes) => {
  const params = JSON.stringify({ ...request, stream: true }, null, 2);
  const options = hasKeys(metadata) ? `, { headers: { "x-gw-metadata": ${JSON.stringify(headerJson(metadata))} } }` : "";
  return `${comment("//", notes)}import OpenAI from "openai";

const client = new OpenAI({ baseURL: ${JSON.stringify(base(baseUrl))}, apiKey: process.env.ZAPWAY_API_KEY });

const stream = await client.chat.completions.create(${params}${options});
for await (const chunk of stream) {
  process.stdout.write(chunk.choices[0]?.delta?.content ?? "");
}
`;
};

/** EmbeddingSnippet is Snippet for /v1/embeddings. */
export type EmbeddingSnippet = (baseUrl: string, request: { model: string; input: string }, metadata: Record<string, string>, notes?: string[]) => string;

export const curlEmbeddingSnippet: EmbeddingSnippet = (baseUrl, request, metadata, notes) => {
  const lines = [
    `curl ${shellQuote(`${base(baseUrl)}/embeddings`)}`,
    `-H "Authorization: Bearer $ZAPWAY_API_KEY"`,
    `-H 'Content-Type: application/json'`,
    ...(hasKeys(metadata) ? [`-H ${shellQuote(`x-gw-metadata: ${headerJson(metadata)}`)}`] : []),
    `-d ${shellQuote(JSON.stringify(request, null, 2))}`,
  ];
  return `${comment("#", notes)}${lines.join(" \\\n  ")}\n`;
};

export const pythonEmbeddingSnippet: EmbeddingSnippet = (baseUrl, request, metadata, notes) => {
  const args = Object.entries(request).map(([k, v]) => `    ${k}=${pythonLiteral(v)},`);
  if (hasKeys(metadata)) args.push(`    extra_headers={"x-gw-metadata": ${JSON.stringify(headerJson(metadata))}},`);
  return `${comment("#", notes)}import os

from openai import OpenAI

client = OpenAI(base_url=${JSON.stringify(base(baseUrl))}, api_key=os.environ["ZAPWAY_API_KEY"])

result = client.embeddings.create(
${args.join("\n")}
)
print(result.data[0].embedding[:8])
`;
};

export const typescriptEmbeddingSnippet: EmbeddingSnippet = (baseUrl, request, metadata, notes) => {
  const options = hasKeys(metadata) ? `, { headers: { "x-gw-metadata": ${JSON.stringify(headerJson(metadata))} } }` : "";
  return `${comment("//", notes)}import OpenAI from "openai";

const client = new OpenAI({ baseURL: ${JSON.stringify(base(baseUrl))}, apiKey: process.env.ZAPWAY_API_KEY });

const result = await client.embeddings.create(${JSON.stringify(request, null, 2)}${options});
process.stdout.write(JSON.stringify(result.data[0]?.embedding.slice(0, 8)));
`;
};
