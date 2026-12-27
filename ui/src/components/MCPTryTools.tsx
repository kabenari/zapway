import { useMutation } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { useKeyMCPServers, useMCPTools } from "@/api/mcpQueries";
import { usePlaygroundKeys, usePlaygroundSlugs } from "@/api/playground";
import { unwrap, useApi } from "@/api/queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/fields";
import { Button } from "@/components/ui/button";
import { Select as NativeSelect } from "@/components/ui/input";

interface ToolCall {
  id: string;
  function: { name: string; arguments: string };
}

interface Message {
  role: string;
  content?: string | null;
  tool_calls?: ToolCall[];
  tool_call_id?: string;
}

/** Select is a labelled native select. */
function Select({ label, value, onChange, options }: { label: string; value: string; onChange: (v: string) => void; options: [string, string][] }) {
  return (
    <label className="flex flex-col gap-1 text-sm">
      {label}
      <NativeSelect value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">Choose</option>
        {options.map(([v, text]) => (
          <option key={v} value={v}>
            {text}
          </option>
        ))}
      </NativeSelect>
    </label>
  );
}

/** DirectCall runs one tool with arguments typed by hand. */
function DirectCall({ keyId, serverId, tools }: { keyId: string; serverId: string; tools: string[] }) {
  const api = useApi();
  const [name, setName] = useState("");
  const [args, setArgs] = useState("{}");
  const [invalid, setInvalid] = useState<Error | null>(null);
  const call = useMutation({
    mutationFn: async (parsed: Record<string, never>) =>
      unwrap(await api.POST("/playground/mcp/call", { body: { key_id: keyId, server_id: serverId, name, arguments: parsed } })).result,
  });

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    try {
      setInvalid(null);
      call.mutate(JSON.parse(args));
    } catch {
      setInvalid(new Error("Arguments must be a JSON object."));
    }
  };

  return (
    <form noValidate onSubmit={submit} aria-label="Run a tool" className="space-y-2">
      <h3 className="font-semibold">Run a tool</h3>
      <Select label="Tool" value={name} onChange={setName} options={tools.map((t) => [t, t])} />
      <label className="flex flex-col gap-1 text-sm">
        Arguments (JSON)
        <textarea className={textarea} rows={4} value={args} onChange={(e) => setArgs(e.target.value)} />
      </label>
      <Button type="submit" variant="outline" disabled={name === "" || call.isPending}>
        Run tool
      </Button>
      <ErrorNotice error={invalid ?? call.error} />
      {call.data !== undefined && <pre aria-label="Tool result" className="overflow-auto text-xs">{JSON.stringify(call.data, null, 2)}</pre>}
    </form>
  );
}

/** ModelChat lets a model use the tools. Each call waits for a click. */
function ModelChat({ keyId, serverId }: { keyId: string; serverId: string }) {
  const api = useApi();
  const slugs = usePlaygroundSlugs();
  const [model, setModel] = useState("");
  const [prompt, setPrompt] = useState("");
  const [messages, setMessages] = useState<Message[]>([]);

  const turn = useMutation({
    mutationFn: async (history: Message[]) => {
      const res = unwrap(
        await api.POST("/playground/mcp/chat", {
          body: { key_id: keyId, server_id: serverId, model, messages: history as unknown as Record<string, never>[] },
        }),
      );
      return [...history, res.message as unknown as Message];
    },
    onSuccess: setMessages,
  });

  const answered = new Set(messages.map((m) => m.tool_call_id));
  const lastAssistant = [...messages].reverse().find((m) => m.role === "assistant");
  const open = (lastAssistant?.tool_calls ?? []).filter((c) => !answered.has(c.id));

  const run = useMutation({
    mutationFn: async (c: ToolCall) => {
      const res = unwrap(
        await api.POST("/playground/mcp/call", {
          body: { key_id: keyId, server_id: serverId, name: c.function.name, arguments: JSON.parse(c.function.arguments || "{}") },
        }),
      );
      return { role: "tool", tool_call_id: c.id, content: JSON.stringify(res.result) };
    },
    onSuccess: (m) => {
      const history = [...messages, m];
      setMessages(history);
      // The model goes on once every call it made has a result.
      if (open.length === 1) turn.mutate(history);
    },
  });

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    run.reset();
    turn.mutate([{ role: "user", content: prompt }]);
    setMessages([{ role: "user", content: prompt }]);
  };

  return (
    <div className="space-y-2">
      <form noValidate onSubmit={submit} aria-label="Ask a model" className="space-y-2">
        <h3 className="font-semibold">Ask a model</h3>
        <Select label="Model" value={model} onChange={setModel} options={(slugs.data ?? []).map((v) => [v, v])} />
        <label className="flex flex-col gap-1 text-sm">
          Prompt
          <textarea className={textarea} rows={3} value={prompt} onChange={(e) => setPrompt(e.target.value)} />
        </label>
        <Button type="submit" variant="outline" disabled={model === "" || prompt === "" || turn.isPending}>
          Ask
        </Button>
      </form>
      <ErrorNotice error={turn.error ?? run.error} />
      <ol aria-label="Conversation" className="space-y-2 text-sm">
        {messages.map((m, i) => (
          <li key={i}>
            <span className="font-medium">{m.role}: </span>
            <span className="break-all">{m.content}</span>
            {m.tool_calls?.map((c) => (
              <div key={c.id} className="flex flex-wrap items-center gap-2">
                <code className="break-all">
                  {c.function.name} {c.function.arguments}
                </code>
                {open.some((o) => o.id === c.id) && (
                  <Button type="button" variant="outline" disabled={run.isPending || turn.isPending} onClick={() => run.mutate(c)}>
                    Run {c.function.name}
                  </Button>
                )}
              </div>
            ))}
          </li>
        ))}
      </ol>
    </div>
  );
}

/** MCPTryTools tries a server's tools as a key, by hand or through a model. */
export function MCPTryTools() {
  const keys = usePlaygroundKeys();
  const [keyId, setKeyId] = useState("");
  const [serverId, setServerId] = useState("");
  const granted = useKeyMCPServers(keyId);
  const tools = useMCPTools(keyId, serverId);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap gap-3">
        <Select
          label="Run as key"
          value={keyId}
          onChange={(v) => {
            setKeyId(v);
            setServerId("");
          }}
          options={(keys.data ?? []).map((k) => [k.id, k.name])}
        />
        <Select label="Server" value={serverId} onChange={setServerId} options={(granted.data ?? []).map((s) => [s.id, s.name])} />
      </div>
      {granted.data?.length === 0 && <p className="text-sm text-muted">This key has no MCP server. Give it one above.</p>}
      <ErrorNotice error={tools.error} />
      {tools.data && (
        <>
          <ul aria-label="Tools" className="text-sm">
            {tools.data.map((t) => (
              <li key={t.name}>
                <code>{t.name}</code> <span className="text-muted">{t.description}</span>
              </li>
            ))}
          </ul>
          <div key={`${keyId}/${serverId}`} className="grid gap-6 md:grid-cols-2">
            <DirectCall keyId={keyId} serverId={serverId} tools={tools.data.map((t) => t.name)} />
            <ModelChat keyId={keyId} serverId={serverId} />
          </div>
        </>
      )}
    </div>
  );
}
