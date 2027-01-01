import { type FormEvent, useState } from "react";
import {
  type Guardrail,
  type GuardrailCheck,
  type GuardrailKind,
  type GuardrailKindField,
  useCreateGuardrail,
  useTryGuardrail,
  useUpdateGuardrail,
} from "@/api/guardrailQueries";
import { usePlaygroundKeys, usePlaygroundSlugs } from "@/api/playground";
import { useAliases } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { targetKeys, targetsOf, verdicts, Where } from "@/components/GuardrailForm";
import { Step } from "@/components/SidePanel";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select, Textarea } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

/** paidBy reports whether each check is a request of a virtual key, so costs money. */
export const paidBy = (kind: GuardrailKind | undefined) => kind?.fields.find((f) => f.type === "key");

/** receiverOf says who would get the text with these settings. */
function receiverOf(kind: GuardrailKind, settings: Record<string, string>, guardrail: Guardrail | undefined) {
  const saved = guardrail?.check?.settings ?? {};
  const same = kind.fields.every((f) => !f.destination || (saved[f.name] ?? "") === (settings[f.name] ?? ""));
  if (guardrail?.receiver && same) return guardrail.receiver;
  const url = kind.fields.find((f) => f.type === "url");
  if (url) {
    try {
      return new URL(settings[url.name] ?? "").host;
    } catch {
      return "the address you enter";
    }
  }
  const model = kind.fields.find((f) => f.type === "model");
  if (model) return settings[model.name] ? `the model ${settings[model.name]}` : "the model you choose";
  return kind.name;
}

interface Draft {
  name: string;
  settings: Record<string, string>;
  secrets: Record<string, string>;
  on: GuardrailCheck["on"];
  mode: GuardrailCheck["mode"];
  onError: GuardrailCheck["on_error"] | "";
  seconds: string;
  hold: boolean;
  zeroRetention: boolean;
  targets: string[];
}

function draftOf(kind: GuardrailKind, guardrail: Guardrail | undefined): Draft {
  const c = guardrail?.check;
  const defaults = Object.fromEntries(kind.fields.filter((f) => f.default).map((f) => [f.name, f.default as string]));
  return {
    name: guardrail?.name ?? kind.name,
    settings: c ? { ...c.settings } : defaults,
    secrets: {},
    on: c?.on ?? "both",
    mode: c?.mode ?? "record",
    // A new check has no choice made for it.
    onError: c?.on_error ?? "",
    seconds: String((c?.timeout_ms ?? (paidBy(kind) ? 10000 : 5000)) / 1000),
    hold: c?.hold ?? false,
    zeroRetention: c?.allow_zero_retention ?? false,
    targets: targetKeys(guardrail?.targets ?? []),
  };
}

function FieldInput({ field, value, stored, onChange }: { field: GuardrailKindField; value: string; stored: boolean; onChange: (v: string) => void }) {
  const keys = usePlaygroundKeys();
  const slugs = usePlaygroundSlugs();
  const aliases = useAliases();
  const id = `c-${field.name}`;
  const choices =
    field.type === "select"
      ? (field.options ?? [])
      : field.type === "key"
        ? (keys.data ?? []).map((k) => ({ value: k.id, label: k.name }))
        : field.type === "model"
          ? [...(aliases.data ?? []).map((a) => a.name), ...(slugs.data ?? [])].map((s) => ({ value: s, label: s }))
          : undefined;
  return (
    <div className="space-y-1">
      <Label htmlFor={id}>{field.label}</Label>
      {choices ? (
        <Select id={id} value={value} onChange={(e) => onChange(e.target.value)}>
          <option value="">Choose one</option>
          {choices.map((c) => (
            <option key={c.value} value={c.value}>
              {c.label}
            </option>
          ))}
        </Select>
      ) : field.type === "textarea" ? (
        <Textarea id={id} rows={5} value={value} onChange={(e) => onChange(e.target.value)} />
      ) : (
        <Input
          id={id}
          type={field.type === "secret" ? "password" : "text"}
          autoComplete="off"
          placeholder={stored ? "Stored. Leave empty to keep it." : undefined}
          value={value}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
      <p className="text-xs text-muted">{field.help}</p>
    </div>
  );
}

function TryCheck({ kind, check, secrets, guardrailId }: { kind: GuardrailKind; check: () => GuardrailCheck; secrets: Record<string, string>; guardrailId?: string }) {
  const attempt = useTryGuardrail();
  const [direction, setDirection] = useState<"input" | "output">("input");
  const [text, setText] = useState("");
  const costs = paidBy(kind) !== undefined;
  return (
    <>
      <div className="space-y-1">
        <Label htmlFor="try-direction">Check it as</Label>
        <Select id="try-direction" value={direction} onChange={(e) => setDirection(e.target.value as "input" | "output")}>
          <option value="input">A request to the model</option>
          <option value="output">A reply from the model</option>
        </Select>
      </div>
      <div className="space-y-1">
        <Label htmlFor="try-text">Sample text</Label>
        <Textarea id="try-text" rows={4} value={text} onChange={(e) => setText(e.target.value)} />
      </div>
      <Button
        variant="outline"
        disabled={attempt.isPending}
        onClick={() => attempt.mutate({ check: check(), secrets, guardrail_id: guardrailId, direction, text })}
      >
        {costs ? "Try it (costs money)" : "Try it (calls the real service)"}
      </Button>
      <ErrorNotice error={attempt.error} />
      {attempt.data && (
        <Alert variant="info">
          <p>
            {verdicts[attempt.data.verdict]}
            {attempt.data.reason ? ` ${attempt.data.reason}.` : ""}
          </p>
          {attempt.data.verdict === "hidden" && <pre className="whitespace-pre-wrap break-words">{attempt.data.text}</pre>}
        </Alert>
      )}
      <p className="text-xs text-muted">The sample is sent as it is and is not saved.</p>
    </>
  );
}

/**
 * CheckForm sets up or changes a guardrail that asks somebody outside the
 * gateway. Its fields come from the kind, so a new kind needs no change here.
 */
export function CheckForm({ kind, guardrail, onDone }: { kind: GuardrailKind; guardrail?: Guardrail; onDone: () => void }) {
  const create = useCreateGuardrail();
  const update = useUpdateGuardrail();
  const [d, setD] = useState(() => draftOf(kind, guardrail));
  const [problem, setProblem] = useState<string>();
  const set = (patch: Partial<Draft>) => setD({ ...d, ...patch });
  const check = (): GuardrailCheck => ({
    kind: kind.id,
    on: d.on,
    mode: d.mode,
    on_error: d.onError || "block",
    timeout_ms: Math.round(Number(d.seconds) * 1000),
    hold: d.mode === "act" && d.hold && d.on !== "input",
    allow_zero_retention: d.zeroRetention,
    settings: d.settings,
  });
  // Only what was typed is sent: an empty box keeps the stored secret.
  const secrets = Object.fromEntries(Object.entries(d.secrets).filter(([, v]) => v !== ""));

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const name = d.name.trim();
    if (name === "") return setProblem("Enter a name.");
    if (d.onError === "") return setProblem("Choose what happens when the check fails.");
    const targets = targetsOf(d.targets);
    if (guardrail) {
      return update.mutate({ id: guardrail.id, body: { name, targets, check: check(), secrets } }, { onSuccess: onDone });
    }
    create.mutate({ name, targets, template: "custom", check: check(), secrets }, { onSuccess: onDone });
  };

  const radio = <K extends "mode" | "onError">(group: K, value: Draft[K], label: string, patch: Partial<Draft>) => (
    <label className="flex items-center gap-2 text-sm">
      <input type="radio" name={`c-${group}`} checked={d[group] === value} onChange={() => set(patch)} />
      {label}
    </label>
  );

  return (
    <form noValidate onSubmit={submit} aria-label={guardrail ? `Edit ${guardrail.name}` : "New guardrail"} className="space-y-6">
      <Step n={1} title="What to ask">
        <p className="text-sm text-muted">
          {kind.does} Does not catch: {kind.misses}
        </p>
        <div className="space-y-1">
          <Label htmlFor="c-name">Name</Label>
          <Input id="c-name" maxLength={120} value={d.name} onChange={(e) => set({ name: e.target.value })} />
        </div>
        {kind.fields.map((f) => (
          <FieldInput
            key={f.name}
            field={f}
            stored={guardrail?.secrets_set?.includes(f.name) ?? false}
            value={(f.type === "secret" ? d.secrets : d.settings)[f.name] ?? ""}
            onChange={(v) => set(f.type === "secret" ? { secrets: { ...d.secrets, [f.name]: v } } : { settings: { ...d.settings, [f.name]: v } })}
          />
        ))}
        <Alert variant="info">Text is sent to: {receiverOf(kind, d.settings, guardrail)}</Alert>
      </Step>
      <Step n={2} title="When and what to do">
        <div className="space-y-1">
          <Label htmlFor="c-on">Check</Label>
          <Select id="c-on" value={d.on} onChange={(e) => set({ on: e.target.value as Draft["on"] })}>
            <option value="both">Requests and replies</option>
            <option value="input">Requests only</option>
            <option value="output">Replies only</option>
          </Select>
        </div>
        <fieldset className="space-y-1">
          <legend className="text-sm font-medium">What to do</legend>
          {radio("mode", "record", "Record only (start here)", { mode: "record", hold: false })}
          {radio("mode", "act", "Act on the verdict", { mode: "act", hold: true })}
        </fieldset>
        <fieldset className="space-y-1">
          <legend className="text-sm font-medium">If the check fails or is too slow</legend>
          {radio("onError", "block", "Block", { onError: "block" })}
          {radio("onError", "allow", "Allow", { onError: "allow" })}
          {d.mode === "record" && <p className="text-xs text-muted">Record only never blocks; the failure is counted.</p>}
        </fieldset>
        <div className="space-y-1">
          <Label htmlFor="c-timeout">Time limit, in seconds</Label>
          <Input id="c-timeout" inputMode="decimal" value={d.seconds} onChange={(e) => set({ seconds: e.target.value })} />
        </div>
        {d.mode === "act" && d.on !== "input" && (
          <div className="space-y-1">
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={d.hold} onChange={(e) => set({ hold: e.target.checked })} />
              Hold a streamed reply back until it is checked
            </label>
            <p className="text-xs text-muted">Without this, the start of a bad reply may be shown before it ends.</p>
          </div>
        )}
        <div className="space-y-1">
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={d.zeroRetention} onChange={(e) => set({ zeroRetention: e.target.checked })} />
            Also send the text of keys that keep no data
          </label>
          <p className="text-xs text-muted">Keys with zero retention skip this check unless this is ticked.</p>
        </div>
      </Step>
      <Step n={3} title="Where it applies">
        <Where chosen={d.targets} onChange={(targets) => set({ targets })} />
      </Step>
      <Step n={4} title="Try it">
        <TryCheck kind={kind} check={check} secrets={secrets} guardrailId={guardrail?.id} />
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
