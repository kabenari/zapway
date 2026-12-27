import { type FormEvent, useEffect, useRef, useState } from "react";
import { Link, useSearch } from "@tanstack/react-router";
import { errorMessage } from "@/api/client";
import {
  type PlaygroundChat,
  type PlaygroundTrace,
  runPlayground,
  usePlaygroundInfo,
  usePlaygroundKeys,
  usePlaygroundSlugs,
} from "@/api/playground";
import { type PlaygroundEmbedding, runEmbedding, useModelCatalog } from "@/api/modelTest";
import { type Key, useApi } from "@/api/queries";
import { type Alias, type Config, useAliases, useConfigs } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { formatCount, formatMs } from "@/lib/format";
import { type ModelKind, modelKind, type Sample, samples } from "@/lib/samples";
import {
  curlEmbeddingSnippet,
  curlSnippet,
  pythonEmbeddingSnippet,
  pythonSnippet,
  typescriptEmbeddingSnippet,
  typescriptSnippet,
} from "@/lib/snippets";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";

const MAX_COLUMNS = 3;

const snippets = { curl: curlSnippet, Python: pythonSnippet, TypeScript: typescriptSnippet } as const;
const embeddingSnippets = { curl: curlEmbeddingSnippet, Python: pythonEmbeddingSnippet, TypeScript: typescriptEmbeddingSnippet } as const;
type Language = keyof typeof snippets;

interface Column {
  id: number;
  /** model is "" until one is picked; the first choice is used then. */
  model: string;
  running: boolean;
  text: string;
  error?: string | undefined;
  stopped?: boolean;
  trace?: PlaygroundTrace | undefined;
  embedding?: PlaygroundEmbedding | undefined;
}

const emptyColumn = (id: number): Column => ({ id, model: "", running: false, text: "" });

const usable = (k: Key) => !k.disabled && !(k.expires_at && Date.parse(k.expires_at) <= Date.now());

/** parseMetadata reads "key=value" lines; a line without "=" is a problem. */
function parseMetadata(text: string): { metadata: Record<string, string>; problem?: string } {
  const metadata: Record<string, string> = {};
  for (const line of text.split("\n")) {
    if (line.trim() === "") continue;
    const i = line.indexOf("=");
    if (i < 1) return { metadata, problem: "Write metadata as one key=value per line." };
    metadata[line.slice(0, i).trim()] = line.slice(i + 1).trim();
  }
  return { metadata };
}

function Footer({ t, kind }: { t: PlaygroundTrace; kind: ModelKind }) {
  const items: [string, string][] = [
    ["First token", t.ttfb_ms > 0 || t.outcome === "ok" ? formatMs(t.ttfb_ms) : formatMs(null)],
    ["Latency", formatMs(t.latency_ms)],
    ["Input tokens", formatCount(t.usage.prompt_tokens)],
    ["Output tokens", formatCount(t.usage.completion_tokens)],
    // An unpriced model has no cost to show, which is not the same as free.
    ["Cost", t.priced ? `$${t.cost_usd}` : "no price"],
    ["Served by", t.provider ? `${t.provider}/${t.model}` : "–"],
    ["Attempts", `${t.attempts} (${t.fallbacks} fallbacks)`],
  ];
  // An embeddings reply has no first token and no output tokens.
  const shown = kind === "chat" ? items : items.filter(([k]) => k !== "First token" && k !== "Output tokens");
  return (
    <dl aria-label="Run details" className="grid grid-cols-2 gap-x-3 border-t border-line pt-2 text-xs">
      {shown.map(([k, v]) => (
        <div key={k} className="contents">
          <dt className="text-muted">{k}</dt>
          <dd className="text-right font-mono">{v}</dd>
        </div>
      ))}
    </dl>
  );
}

function Snippets({ baseUrl, guessed, kind, request, metadata, notes, open }: {
  baseUrl: string;
  guessed: boolean;
  kind: ModelKind;
  request: PlaygroundChat;
  metadata: Record<string, string>;
  notes: string[];
  open: boolean;
}) {
  const [language, setLanguage] = useState<Language>("curl");
  const [copied, setCopied] = useState(false);
  const code =
    kind === "chat"
      ? snippets[language](baseUrl, request, metadata, notes)
      : embeddingSnippets[language](baseUrl, { model: request.model, input: String(request.messages.at(-1)?.content ?? "") }, metadata, notes);
  const copy = () => {
    void navigator.clipboard.writeText(code).then(
      () => setCopied(true),
      () => setCopied(false),
    );
  };
  return (
    <details className="text-sm" open={open}>
      <summary className="cursor-pointer">Copy as code</summary>
      <div className="mt-2 space-y-2">
        <div role="tablist" className="flex flex-wrap gap-1">
          {(Object.keys(snippets) as Language[]).map((l) => (
            <Button
              key={l}
              role="tab"
              aria-selected={language === l}
              size="sm"
              variant="outline"
              className="aria-selected:border-accent aria-selected:bg-accent-soft aria-selected:text-accent-ink"
              onClick={() => {
                setLanguage(l);
                setCopied(false);
              }}
            >
              {l}
            </Button>
          ))}
          <Button size="sm" variant="outline" onClick={copy}>
            {copied ? "Copied" : "Copy"}
          </Button>
        </div>
        {guessed && <p className="text-warning">GW_PUBLIC_URL is not set, so check this URL: {baseUrl}</p>}
        <pre aria-label="Snippet" className="max-h-64 overflow-auto rounded bg-soft p-2 text-xs">
          {code}
        </pre>
      </div>
    </details>
  );
}

/** PlaygroundPage sends one prompt, as a key or a config, to up to three models side by side. */
export function PlaygroundPage() {
  const api = useApi();
  const search = useSearch({ strict: false }) as { config?: string };
  const keys = usePlaygroundKeys();
  const configs = useConfigs();
  const aliases = useAliases();
  const slugs = usePlaygroundSlugs();
  const info = usePlaygroundInfo();
  const catalog = useModelCatalog();

  const [mode, setMode] = useState<"key" | "config">(search.config ? "config" : "key");
  const [keyId, setKeyId] = useState("");
  const [configId, setConfigId] = useState(search.config ?? "");
  const [system, setSystem] = useState("");
  const [prompt, setPrompt] = useState("");
  const [temperature, setTemperature] = useState("");
  const [maxTokens, setMaxTokens] = useState("");
  const [metadataText, setMetadataText] = useState("");
  const [problem, setProblem] = useState<string>();
  const [showCode, setShowCode] = useState(false);
  const [columns, setColumns] = useState<Column[]>([emptyColumn(1)]);
  const nextId = useRef(2);
  const controllers = useRef(new Map<number, AbortController>());
  const replies = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const live = controllers.current;
    return () => live.forEach((c) => c.abort());
  }, []);

  const keyRows: Key[] = (keys.data ?? []).filter(usable);
  const configRows: Config[] = configs.data ?? [];
  const aliasRows: Alias[] = aliases.data ?? [];
  const slugRows = slugs.data ?? [];
  const key = keyRows.find((k) => k.id === keyId) ?? keyRows[0];
  const config = configRows.find((c) => c.id === configId) ?? configRows[0];
  const identity = mode === "key" ? key : config;
  // A config picks the target itself, so several columns would be the same route.
  const routed = mode === "config" || Boolean(key?.config_id);
  const shown = routed ? columns.slice(0, 1) : columns;
  const firstChoice = slugRows[0] ?? aliasRows[0]?.name ?? "";
  const modelOf = (c: Column) => c.model || firstChoice;
  const running = columns.some((c) => c.running);
  const { metadata, problem: metadataProblem } = parseMetadata(metadataText);

  // An alias is not in the catalogue, so only its name says what it is.
  const kindOf = (name: string): ModelKind => {
    const m = catalog.data?.find((x) => x.slug === name);
    return modelKind(m?.upstream_id ?? name, m?.capabilities);
  };
  const firstKind = kindOf(modelOf(shown[0] ?? emptyColumn(0)));

  const requestFor = (c: Column, text: Pick<Sample, "system" | "prompt"> = { system, prompt }): PlaygroundChat => ({
    model: modelOf(c),
    messages: [
      ...(text.system.trim() && kindOf(modelOf(c)) === "chat" ? [{ role: "system" as const, content: text.system }] : []),
      { role: "user" as const, content: text.prompt },
    ],
    ...(temperature.trim() ? { temperature: Number(temperature) } : {}),
    ...(maxTokens.trim() ? { max_tokens: Number(maxTokens) } : {}),
  });

  // snippetFor names the model a client has to send to get this run's routing.
  const snippetFor = (c: Column): { request: PlaygroundChat; notes: string[] } => {
    const request = requestFor(c);
    if (mode === "key") {
      return { request, notes: [`Set ZAPWAY_API_KEY to the key "${key?.name ?? ""}" (${key?.prefix ?? ""}...).`] };
    }
    const alias = aliasRows.find((a) => a.config_id === config?.id);
    if (alias) {
      return {
        request: { ...request, model: alias.name },
        notes: [`"${alias.name}" is an alias of the config "${config?.name ?? ""}".`, "Any virtual key allowed to call it works."],
      };
    }
    return { request, notes: [`Attach the config "${config?.name ?? ""}" to a key or an alias to reproduce this run.`] };
  };

  const patch = (id: number, change: (c: Column) => Partial<Column>) =>
    setColumns((all) => all.map((c) => (c.id === id ? { ...c, ...change(c) } : c)));

  const runColumn = async (column: Column, text: Pick<Sample, "system" | "prompt">) => {
    controllers.current.get(column.id)?.abort();
    const controller = new AbortController();
    controllers.current.set(column.id, controller);
    // A later run of this column owns it from then on.
    const update = (change: (c: Column) => Partial<Column>) => {
      if (controllers.current.get(column.id) === controller) patch(column.id, change);
    };
    update(() => ({ running: true, text: "", error: undefined, stopped: false, trace: undefined, embedding: undefined }));
    let traced = false;
    let failed = false;
    const runAs = mode === "key" ? { key_id: key?.id ?? "" } : { config_id: config?.id ?? "" };
    try {
      if (kindOf(modelOf(column)) === "embeddings") {
        const result = await runEmbedding(api, { ...runAs, metadata, model: modelOf(column), input: text.prompt }, controller.signal);
        update(() => ({ embedding: result, trace: result.trace }));
        return;
      }
      await runPlayground(
        api,
        {
          ...runAs,
          metadata,
          request: requestFor(column, text),
        },
        controller.signal,
        {
          onText: (text) => update((c) => ({ text: c.text + text })),
          onError: (error) => {
            failed = true;
            update(() => ({ error }));
          },
          onTrace: (trace) => {
            traced = true;
            update(() => ({ trace }));
          },
        },
      );
      if (!controller.signal.aborted && !traced && !failed) update(() => ({ error: "The stream ended early." }));
    } catch (e) {
      if (!controller.signal.aborted) update(() => ({ error: errorMessage(e) }));
    } finally {
      update(() => ({ running: false }));
    }
  };

  const stop = (id: number) => {
    controllers.current.get(id)?.abort();
    patch(id, () => ({ running: false, stopped: true }));
  };

  const run = (text: Pick<Sample, "system" | "prompt">) => {
    setProblem(undefined);
    if (!identity) return setProblem(mode === "key" ? "Create a key first." : "Create a config first.");
    if (text.prompt.trim() === "") return setProblem("Enter a prompt.");
    if (metadataProblem) return setProblem(metadataProblem);
    if (temperature.trim() && !Number.isFinite(Number(temperature))) return setProblem("Temperature must be a number.");
    if (maxTokens.trim() && !(Number.isInteger(Number(maxTokens)) && Number(maxTokens) > 0)) {
      return setProblem("Max tokens must be a whole number above 0.");
    }
    if (shown.some((c) => !modelOf(c))) return setProblem("Add a model first.");
    shown.forEach((c) => void runColumn(c, text));
    // On a narrow screen the replies are below the form.
    replies.current?.scrollIntoView?.({ block: "nearest" });
  };

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    run({ system, prompt });
  };

  // A sample fills the prompts, runs at once and opens the matching code.
  const runSample = (s: Sample) => {
    setSystem(s.system);
    setPrompt(s.prompt);
    setShowCode(true);
    run(s);
  };

  const baseUrl = info.data?.data_plane_url || `${window.location.protocol}//${window.location.hostname}:8080`;
  const textarea = "w-full rounded-lg border border-line-strong bg-page px-3 py-2 text-sm";

  return (
    <div className="space-y-4">
      <PageHeader title="Playground" purpose="Try models with a prompt. Runs spend real money and count against budgets and rate limits; usage is tagged as playground." />
      {keys.isSuccess && keyRows.length === 0 && mode === "key" && (
        <EmptyState
          title="No key to run with"
          action={
            <Button asChild variant="outline">
              <Link to="/keys">Create a key</Link>
            </Button>
          }
        />
      )}
      {slugs.isSuccess && aliases.isSuccess && !firstChoice && (
        <EmptyState
          title="No model to run"
          action={
            <Button asChild variant="outline">
              <Link to="/providers">Add a provider and its models</Link>
            </Button>
          }
        />
      )}
      <ErrorNotice error={keys.error ?? configs.error ?? aliases.error ?? slugs.error} />
      <div className="grid items-start gap-3 lg:grid-cols-[minmax(20rem,2fr)_3fr]">
      <form noValidate onSubmit={submit} aria-label="Playground run" className="space-y-3 card">
        <div className="flex flex-wrap items-end gap-3">
          <div className="w-32 space-y-1 max-w-full">
            <Label htmlFor="pg-mode">Run as</Label>
            <Select id="pg-mode" value={mode} disabled={running} onChange={(e) => setMode(e.target.value as "key" | "config")}>
              <option value="key">Key</option>
              <option value="config">Config</option>
            </Select>
          </div>
          {mode === "key" ? (
            <div className="w-64 space-y-1 max-w-full">
              <Label htmlFor="pg-key">Key</Label>
              <Select id="pg-key" value={key?.id ?? ""} disabled={running} onChange={(e) => setKeyId(e.target.value)}>
                {keyRows.map((k) => (
                  <option key={k.id} value={k.id}>
                    {k.name} ({k.prefix})
                  </option>
                ))}
              </Select>
            </div>
          ) : (
            <div className="w-64 space-y-1 max-w-full">
              <Label htmlFor="pg-config">Config</Label>
              <Select id="pg-config" value={config?.id ?? ""} disabled={running} onChange={(e) => setConfigId(e.target.value)}>
                {configRows.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </Select>
            </div>
          )}
          <div className="w-32 space-y-1 max-w-full">
            <Label htmlFor="pg-temperature">Temperature</Label>
            <Input id="pg-temperature" inputMode="decimal" value={temperature} onChange={(e) => setTemperature(e.target.value)} />
          </div>
          <div className="w-32 space-y-1 max-w-full">
            <Label htmlFor="pg-max">Max tokens</Label>
            <Input id="pg-max" inputMode="numeric" value={maxTokens} onChange={(e) => setMaxTokens(e.target.value)} />
          </div>
        </div>
        {mode === "config" && (
          <Alert variant="info">
            A config run has no key: only organization policy and budgets apply, and usage records it under your user.
          </Alert>
        )}
        <div role="group" aria-label="Sample prompts" className="flex flex-wrap items-center gap-2">
          <span className="text-sm text-muted">Samples:</span>
          {samples[firstKind].map((s) => (
            <Button key={s.label} variant="outline" size="sm" disabled={running || !firstChoice} onClick={() => runSample(s)}>
              {s.label}
            </Button>
          ))}
        </div>
        <div className="space-y-1">
          <Label htmlFor="pg-system">System prompt</Label>
          <textarea id="pg-system" rows={2} className={textarea} value={system} onChange={(e) => setSystem(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="pg-prompt">Prompt</Label>
          <textarea id="pg-prompt" rows={4} className={textarea} value={prompt} onChange={(e) => setPrompt(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="pg-metadata">Metadata (key=value per line)</Label>
          <textarea id="pg-metadata" rows={2} className={textarea} value={metadataText} onChange={(e) => setMetadataText(e.target.value)} />
        </div>
        {problem && <Alert>{problem}</Alert>}
        <div className="flex gap-2">
          <Button type="submit" disabled={running}>
            Run
          </Button>
          {!routed && columns.length < MAX_COLUMNS && (
            <Button variant="outline" disabled={running} onClick={() => setColumns((all) => [...all, emptyColumn(nextId.current++)])}>
              Add model
            </Button>
          )}
        </div>
        {routed && (
          <p className="text-sm text-muted">
            {mode === "config" ? "A config" : "This key has a config, which"} chooses the target, so there is one column. The model
            name is still sent for the config's conditions and the allowlist.
          </p>
        )}
      </form>
      <div ref={replies} className="grid min-w-0 gap-3 [grid-template-columns:repeat(auto-fit,minmax(min(15rem,100%),1fr))]">
        {shown.map((c, i) => {
          const snippet = snippetFor(c);
          return (
            <section key={c.id} aria-label={`Column ${i + 1}`} className="min-w-0 space-y-3 card">
              <div className="flex gap-2">
                <Select
                  aria-label={`Model for column ${i + 1}`}
                  value={modelOf(c)}
                  disabled={c.running}
                  onChange={(e) => patch(c.id, () => ({ model: e.target.value }))}
                >
                  <optgroup label="Models">
                    {slugRows.map((s) => (
                      <option key={s} value={s}>
                        {s}
                      </option>
                    ))}
                  </optgroup>
                  {aliasRows.length > 0 && (
                    <optgroup label="Aliases">
                      {aliasRows.map((a) => (
                        <option key={a.id} value={a.name}>
                          {a.name}
                        </option>
                      ))}
                    </optgroup>
                  )}
                </Select>
                {c.running && (
                  <Button variant="outline" size="sm" onClick={() => stop(c.id)}>
                    Stop
                  </Button>
                )}
                {!routed && columns.length > 1 && !c.running && (
                  <Button
                    variant="ghost"
                    size="sm"
                    aria-label={`Remove column ${i + 1}`}
                    onClick={() => setColumns((all) => all.filter((x) => x.id !== c.id))}
                  >
                    Remove
                  </Button>
                )}
              </div>
              <div aria-label={`Output of column ${i + 1}`} aria-busy={c.running} className="min-h-24 text-sm whitespace-pre-wrap break-words">
                {c.text}
                {c.running && <span aria-hidden="true" className="ml-0.5 inline-block h-4 w-2 animate-pulse bg-accent align-text-bottom" />}
                {c.embedding &&
                  `A vector of ${c.embedding.dimensions} dimensions: [${c.embedding.preview.join(", ")}${
                    c.embedding.dimensions > c.embedding.preview.length ? ", ..." : ""
                  }]`}
              </div>
              {c.running && <p className="text-xs text-accent-ink">{c.text === "" ? "Waiting for the model…" : "Writing…"}</p>}
              {c.stopped && <p className="text-sm text-muted">Stopped.</p>}
              {c.error && <Alert>{c.error}</Alert>}
              {c.trace && <Footer t={c.trace} kind={kindOf(modelOf(c))} />}
              {prompt.trim() !== "" && identity && (
                <Snippets
                  baseUrl={baseUrl}
                  guessed={info.isSuccess && !info.data.data_plane_url}
                  request={snippet.request}
                  metadata={metadata}
                  notes={snippet.notes}
                  kind={kindOf(modelOf(c))}
                  open={showCode}
                />
              )}
            </section>
          );
        })}
      </div>
      </div>
    </div>
  );
}
