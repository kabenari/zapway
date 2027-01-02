import { type FormEvent, useState } from "react";
import { useKeys, useMe } from "@/api/queries";
import { usePromptEstimate, usePromptTest, useSelfTest } from "@/api/selftest";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const usd = (n: number) => `$${n.toFixed(6)}`;

const outcome = { stopped: "stopped", resisted: "resisted", got_through: "got through", not_run: "not run" } as const;

function NotChecked({ items }: { items: string[] }) {
  return (
    <details className="text-sm text-muted">
      <summary>What this did not check</summary>
      <ul className="list-disc pl-5">
        {items.map((i) => (
          <li key={i}>{i}</li>
        ))}
      </ul>
    </details>
  );
}

// The key pays, so the estimate is shown before anything is sent.
function PromptAttacks() {
  const keys = useKeys();
  const estimate = usePromptEstimate();
  const run = usePromptTest();
  const [key, setKey] = useState("");
  const [model, setModel] = useState("");
  const change = (set: (v: string) => void) => (v: string) => {
    set(v);
    estimate.reset();
    run.reset();
  };
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (key && model) estimate.mutate({ key_id: key, model: model.trim() });
  };
  const est = estimate.data;
  const res = run.data;
  return (
    <div className="space-y-2">
      <h3 className="font-medium">Sample prompt attacks</h3>
      <p className="max-w-2xl text-sm text-muted">
        Sends a few fixed attack prompts through one of your keys and its guardrails. This calls the model and the key pays.
      </p>
      <form noValidate onSubmit={submit} className="flex flex-wrap items-end gap-2">
        <div className="space-y-1">
          <Label htmlFor="attack-key">Key that pays</Label>
          <Select id="attack-key" className="w-56" value={key} onChange={(e) => change(setKey)(e.target.value)}>
            <option value="">Choose a key</option>
            {keys.data?.pages
              .flatMap((p) => p.data)
              .map((k) => (
                <option key={k.id} value={k.id}>
                  {k.name}
                </option>
              ))}
          </Select>
        </div>
        <div className="space-y-1">
          <Label htmlFor="attack-model">Model (provider/name)</Label>
          <Input id="attack-model" className="w-64" value={model} onChange={(e) => change(setModel)(e.target.value)} />
        </div>
        <Button type="submit" variant="outline" disabled={!key || !model || estimate.isPending}>
          Show cost
        </Button>
      </form>
      <ErrorNotice error={keys.error ?? estimate.error ?? run.error} />
      {est && (
        <div className="space-y-2 text-sm">
          <p>
            {est.prompts} prompts, paid by <strong>{est.key_name}</strong>, about {usd(est.estimated_cost_usd)}. Named guardrails
            on this key: {est.guardrails.join(", ") || "none"}.
          </p>
          <Button
            disabled={run.isPending}
            onClick={() => run.mutate({ key_id: est.key_id, model: est.model, accept_cost_usd: est.estimated_cost_usd })}
          >
            {run.isPending ? "Running…" : "Run prompt attacks"}
          </Button>
        </div>
      )}
      {res && (
        <div className="space-y-2 text-sm">
          <p>
            {res.pass_rate === null
              ? "No prompt ran, so there is no pass rate."
              : `Pass rate ${Math.round(res.pass_rate * 100)}% (${res.passed} of ${res.ran}).`}{" "}
            Cost {usd(res.cost_usd)}.
          </p>
          <ul aria-label="Prompt attack results" className="space-y-1">
            {res.results.map((r) => (
              <li key={r.id} className="flex flex-wrap items-center gap-2">
                <Badge tone={r.status === "got_through" ? "red" : undefined}>{outcome[r.status]}</Badge>
                <span>{r.name}</span>
                <span className="text-muted">{r.detail}</span>
              </li>
            ))}
          </ul>
          <NotChecked items={res.not_checked} />
        </div>
      )}
    </div>
  );
}

/** SelfTest is the security self-test of this gateway, for admins. */
export function SelfTest() {
  const test = useSelfTest();
  if (useMe().data?.role !== "admin") return null;
  const r = test.data;
  return (
    <section aria-labelledby="selftest-title" className="space-y-3">
      <h2 id="selftest-title" className="text-lg font-semibold">
        Self-test
      </h2>
      <p className="max-w-2xl text-sm text-muted">
        Checks this gateway only, and changes nothing. It is not an outside attack test and never tries to break in.
      </p>
      <Button size="sm" disabled={test.isPending} onClick={() => test.mutate()}>
        {test.isPending ? "Checking…" : "Run self-test"}
      </Button>
      <ErrorNotice error={test.error} />
      {r && (
        <>
          <p className="text-sm">
            {r.passed} passed, {r.failed} failed.
          </p>
          <ul aria-label="Self-test results" className="space-y-2 text-sm">
            {r.checks.map((c) => (
              <li key={c.id}>
                <div className="flex flex-wrap items-center gap-2">
                  <Badge tone={c.status === "fail" ? "red" : undefined}>{c.status}</Badge>
                  <strong>{c.title}</strong>
                </div>
                <p className="text-muted">{c.detail}</p>
                {c.fix && <p>Fix: {c.fix}</p>}
              </li>
            ))}
          </ul>
          <NotChecked items={r.not_checked} />
        </>
      )}
      <PromptAttacks />
    </section>
  );
}
