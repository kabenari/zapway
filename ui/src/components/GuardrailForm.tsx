import { type FormEvent, useState } from "react";
import {
  type Guardrail,
  type GuardrailTarget,
  type GuardrailTemplate,
  useCreateGuardrail,
  useTryGuardrail,
  useUpdateGuardrail,
} from "@/api/guardrailQueries";
import { usePlaygroundKeys } from "@/api/playground";
import { useLimitPolicies } from "@/api/policies";
import { useTeams } from "@/api/teamQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { lines } from "@/components/fields";
import { Step } from "@/components/SidePanel";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select, Textarea } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

type Rule = Record<string, unknown> & { type: string; action: string };

const kinds: Record<string, string> = {
  regex: "A pattern",
  blocked_words: "Blocked words",
  pii: "Personal details",
  secrets: "Keys and secrets",
  prompt_injection: "Prompt injection",
  max_tokens: "Size limit",
  code: "Code blocks",
  links: "Links",
  json: "Replies that are not JSON",
};
const entities: [string, string][] = [
  ["email", "Email addresses"],
  ["credit_card", "Card numbers"],
  ["ssn", "US social security numbers"],
  ["phone", "Phone numbers"],
  ["ip_address", "IP addresses"],
];
export const actionNames: Record<string, string> = { audit: "Record only", redact: "Hide", block: "Block" };
const repliesOnly = (type: string) => type === "code" || type === "json";
const canHide = (type: string) => type !== "json" && type !== "max_tokens";
export const verdicts: Record<string, string> = {
  allowed: "Allowed: nothing matched.",
  recorded: "Recorded only: it would go through unchanged.",
  hidden: "Hidden: it would go through like this.",
  blocked: "Blocked.",
  failed: "The check could not be completed:",
};

interface Draft {
  name: string;
  type: string;
  action: string;
  on: string;
  pattern: string;
  words: string;
  domains: string;
  entities: string[];
  limit: string;
  hold: boolean;
  targets: string[];
}

function draftOf(name: string, rule: Rule | undefined, targets: GuardrailTarget[]): Draft {
  const list = (v: unknown) => (Array.isArray(v) ? (v as string[]) : []);
  return {
    name,
    type: rule?.type ?? "regex",
    action: rule?.action ?? "audit",
    on: typeof rule?.on === "string" ? rule.on : "both",
    pattern: typeof rule?.pattern === "string" ? rule.pattern : "",
    words: list(rule?.words).join("\n"),
    domains: list(rule?.domains).join("\n"),
    entities: list(rule?.entities),
    limit: typeof rule?.limit === "number" ? String(rule.limit) : "8000",
    hold: rule?.buffer === "full",
    targets: targetKeys(targets),
  };
}

/** ruleOf builds the rule the form describes, keeping what it does not show. */
function ruleOf(d: Draft, before: Rule | undefined): Rule {
  const kept = before?.type === d.type && typeof before.on_error === "string" ? { on_error: before.on_error } : {};
  const rule: Rule = { ...kept, type: d.type, action: d.action };
  if (!repliesOnly(d.type) && d.on !== "both") rule.on = d.on;
  if (d.type === "regex") rule.pattern = d.pattern;
  if (d.type === "blocked_words") rule.words = lines(d.words);
  if (d.type === "links") rule.domains = lines(d.domains);
  if (d.type === "pii" && d.entities.length > 0) rule.entities = d.entities;
  if (d.type === "max_tokens") rule.limit = Number(d.limit);
  if (d.hold && d.action === "block") rule.buffer = "full";
  return rule;
}

export const targetKeys = (targets: GuardrailTarget[]) => targets.map((t) => `${t.scope}:${t.scope_id ?? ""}`);

export const targetsOf = (keys: string[]): GuardrailTarget[] =>
  keys.map((k) => {
    const at = k.indexOf(":");
    return { scope: k.slice(0, at) as GuardrailTarget["scope"], scope_id: k.slice(at + 1) };
  });

/** Where picks what a guardrail covers. */
export function Where({ chosen, onChange }: { chosen: string[]; onChange: (v: string[]) => void }) {
  const policies = useLimitPolicies();
  const teams = useTeams();
  const keys = usePlaygroundKeys();
  const box = (value: string, label: string) => (
    <label key={value} className="flex items-center gap-2 text-sm">
      <input
        type="checkbox"
        checked={chosen.includes(value)}
        onChange={(e) => onChange(e.target.checked ? [...chosen, value] : chosen.filter((c) => c !== value))}
      />
      {label}
    </label>
  );
  const group = (title: string, scope: string, rows: { id: string; name: string }[] | undefined) =>
    rows &&
    rows.length > 0 && (
      <fieldset className="space-y-1">
        <legend className="text-sm font-medium">{title}</legend>
        <div className="max-h-40 space-y-1 overflow-y-auto">{rows.map((r) => box(`${scope}:${r.id}`, r.name))}</div>
      </fieldset>
    );
  // The organisation is sent without its id, and comes back with it.
  const org = chosen.find((c) => c.startsWith("org:")) ?? "org:";
  return (
    <>
      <ErrorNotice error={policies.error ?? teams.error ?? keys.error} />
      {box(org, "The whole organisation")}
      {group("Keys on a policy", "policy", policies.data)}
      {group("Keys of a team", "team", teams.data)}
      {group("Single keys", "key", keys.data)}
      <p className="text-xs text-muted">Set higher up, it cannot be switched off for a team or a key.</p>
    </>
  );
}

function TryIt({ rules, output }: { rules: () => Rule[]; output: boolean }) {
  const attempt = useTryGuardrail();
  const [direction, setDirection] = useState<"input" | "output">(output ? "output" : "input");
  const [text, setText] = useState("");
  const shown = output ? "output" : direction;
  return (
    <>
      <div className="space-y-1">
        <Label htmlFor="try-direction">Check it as</Label>
        <Select id="try-direction" value={shown} disabled={output} onChange={(e) => setDirection(e.target.value as "input" | "output")}>
          <option value="input">A request to the model</option>
          <option value="output">A reply from the model</option>
        </Select>
      </div>
      <div className="space-y-1">
        <Label htmlFor="try-text">Sample text</Label>
        <Textarea id="try-text" rows={4} value={text} onChange={(e) => setText(e.target.value)} />
      </div>
      <Button variant="outline" disabled={attempt.isPending} onClick={() => attempt.mutate({ rules: rules(), direction: shown, text })}>
        Try it
      </Button>
      <ErrorNotice error={attempt.error} />
      {attempt.data && (
        <Alert variant="info">
          <p>{verdicts[attempt.data.verdict]}</p>
          {attempt.data.verdict === "hidden" && <pre className="whitespace-pre-wrap break-words">{attempt.data.text}</pre>}
        </Alert>
      )}
      <p className="text-xs text-muted">The sample is not saved.</p>
    </>
  );
}

/**
 * GuardrailForm sets up a guardrail from a ready-made one, from nothing, or
 * changes one. A new one is saved switched off.
 */
export function GuardrailForm({ guardrail, template, onDone }: { guardrail?: Guardrail; template?: GuardrailTemplate; onDone: () => void }) {
  const create = useCreateGuardrail();
  const update = useUpdateGuardrail();
  const stored = (guardrail?.rules ?? template?.rules ?? []) as Rule[];
  const before = stored[0];
  // The page edits one rule; a longer list set through the API is left alone.
  const several = stored.length > 1;
  const [d, setD] = useState(() => draftOf(guardrail?.name ?? template?.name ?? "", before, guardrail?.targets ?? []));
  const [problem, setProblem] = useState<string>();
  const set = (patch: Partial<Draft>) => setD({ ...d, ...patch });
  const rules = () => (several ? stored : [ruleOf(d, before)]);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    if (d.name.trim() === "") return setProblem("Enter a name.");
    const name = d.name.trim();
    const targets = targetsOf(d.targets);
    if (guardrail) {
      return update.mutate({ id: guardrail.id, body: { name, targets, ...(several ? {} : { rules: rules() }) } }, { onSuccess: onDone });
    }
    create.mutate({ name, targets, template: template?.id ?? "custom", rules: rules() }, { onSuccess: onDone });
  };

  return (
    <form noValidate onSubmit={submit} aria-label={guardrail ? `Edit ${guardrail.name}` : "New guardrail"} className="space-y-6">
      <Step n={1} title="What to look for">
        <div className="space-y-1">
          <Label htmlFor="g-name">Name</Label>
          <Input id="g-name" maxLength={120} value={d.name} onChange={(e) => set({ name: e.target.value })} />
        </div>
        {template && (
          <p className="text-sm text-muted">
            {template.does} Does not catch: {template.misses}
          </p>
        )}
        {several ? (
          <p className="text-sm text-muted">It has {stored.length} rules, set through the API. They are kept as they are.</p>
        ) : (
          <>
            {(!template || template.id === "custom") && (
              <div className="space-y-1">
                <Label htmlFor="g-type">Look for</Label>
                <Select
                  id="g-type"
                  value={d.type}
                  onChange={(e) => set({ type: e.target.value, action: d.action === "redact" && !canHide(e.target.value) ? "audit" : d.action })}
                >
                  {Object.entries(kinds).map(([value, label]) => (
                    <option key={value} value={value}>
                      {label}
                    </option>
                  ))}
                </Select>
              </div>
            )}
            {d.type === "regex" && (
              <div className="space-y-1">
                <Label htmlFor="g-pattern">Pattern (RE2)</Label>
                <Input id="g-pattern" value={d.pattern} onChange={(e) => set({ pattern: e.target.value })} />
              </div>
            )}
            {d.type === "blocked_words" && (
              <div className="space-y-1">
                <Label htmlFor="g-words">Words, one on each line</Label>
                <Textarea id="g-words" rows={4} value={d.words} onChange={(e) => set({ words: e.target.value })} />
              </div>
            )}
            {d.type === "links" && (
              <div className="space-y-1">
                <Label htmlFor="g-domains">Allowed domains, one on each line</Label>
                <Textarea id="g-domains" rows={4} value={d.domains} onChange={(e) => set({ domains: e.target.value })} />
                <p className="text-xs text-muted">Their subdomains are allowed too. With none, every link matches.</p>
              </div>
            )}
            {d.type === "pii" && (
              <fieldset className="space-y-1">
                <legend className="text-sm font-medium">Which details (none ticked means all)</legend>
                {entities.map(([value, label]) => (
                  <label key={value} className="flex items-center gap-2 text-sm">
                    <input
                      type="checkbox"
                      checked={d.entities.includes(value)}
                      onChange={(e) => set({ entities: e.target.checked ? [...d.entities, value] : d.entities.filter((x) => x !== value) })}
                    />
                    {label}
                  </label>
                ))}
              </fieldset>
            )}
            {d.type === "max_tokens" && (
              <div className="space-y-1">
                <Label htmlFor="g-limit">Largest size, in estimated tokens</Label>
                <Input id="g-limit" inputMode="numeric" value={d.limit} onChange={(e) => set({ limit: e.target.value })} />
              </div>
            )}
            <div className="space-y-1">
              <Label htmlFor="g-on">Check</Label>
              <Select id="g-on" value={repliesOnly(d.type) ? "output" : d.on} disabled={repliesOnly(d.type)} onChange={(e) => set({ on: e.target.value })}>
                <option value="both">Requests and replies</option>
                <option value="input">Requests only</option>
                <option value="output">Replies only</option>
              </Select>
            </div>
          </>
        )}
      </Step>
      {!several && (
        <Step n={2} title="What to do">
          <fieldset className="space-y-1">
            <legend className="sr-only">What to do</legend>
            {(["audit", "redact", "block"] as const)
              .filter((a) => a !== "redact" || canHide(d.type))
              .map((a) => (
                <label key={a} className="flex items-center gap-2 text-sm">
                  <input type="radio" name="g-action" checked={d.action === a} onChange={() => set({ action: a })} />
                  {actionNames[a]}
                </label>
              ))}
          </fieldset>
          {d.action === "block" && (
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={d.hold} onChange={(e) => set({ hold: e.target.checked })} />
              Hold a streamed reply back until all of it is checked
            </label>
          )}
        </Step>
      )}
      <Step n={several ? 2 : 3} title="Where it applies">
        <Where chosen={d.targets} onChange={(targets) => set({ targets })} />
      </Step>
      <Step n={several ? 3 : 4} title="Try it">
        <TryIt rules={rules} output={!several && (repliesOnly(d.type) || d.on === "output")} />
      </Step>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={create.error ?? update.error} />
      <div className="flex items-center justify-between gap-3">
        <p className="text-sm text-muted">{guardrail ? "" : "It is saved switched off."}</p>
        <Button type="submit" disabled={create.isPending || update.isPending}>
          {guardrail ? "Save changes" : "Save guardrail"}
        </Button>
      </div>
    </form>
  );
}
