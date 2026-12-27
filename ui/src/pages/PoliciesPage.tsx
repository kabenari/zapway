import { type FormEvent, useState } from "react";
import { type SharedBudget, useSharedBudgets } from "@/api/budgetQueries";
import { type LimitPolicy, type LimitPolicyWrite, useDeletePolicy, useLimitPolicies, usePendingRequests, useSavePolicy } from "@/api/policies";
import { useMe, useProviders } from "@/api/queries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { lines, MAX, NoLimit, periods, textarea } from "@/components/fields";
import { describePolicy } from "@/components/PolicySelect";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ProviderBudgets } from "@/pages/ProviderBudgets";
import { RequestList } from "@/pages/KeyPage";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";
import { SetupNext } from "@/components/SetupGuide";
import { SidePanel } from "@/components/SidePanel";
import { useFilter } from "@/components/FilterBar";

interface Draft {
  name: string;
  mode: "per_key" | "shared";
  models: string;
  anyModel: boolean;
  deny: string;
  rpm: string;
  anyRpm: boolean;
  tpm: string;
  anyTpm: boolean;
  budgets: Record<string, string>;
  anyBudget: boolean;
  providerBudgets: string[];
  logging: string;
  zeroRetention: boolean;
}

/** draftOf shows a stored policy. A limit it does not state stays empty and unticked. */
function draftOf(p?: LimitPolicy): Draft {
  const allow = p?.allowed_models ?? [];
  const anyModel = allow.length === 1 && allow[0] === "*";
  const rate = (v: number | null | undefined) => (v ? String(v) : "");
  return {
    name: p?.name ?? "",
    mode: p?.budget_mode ?? "per_key",
    models: anyModel ? "" : allow.join("\n"),
    anyModel,
    deny: (p?.denied_models ?? []).join("\n"),
    rpm: rate(p?.rate_limits?.rpm),
    anyRpm: p?.rate_limits?.rpm === 0,
    tpm: rate(p?.rate_limits?.tpm),
    anyTpm: p?.rate_limits?.tpm === 0,
    budgets: Object.fromEntries((p?.budgets ?? []).map((b) => [b.period, String(b.limit_usd)])),
    anyBudget: p?.unlimited_budget === true,
    providerBudgets: p?.provider_budget_ids ?? [],
    logging: p?.request_logging === true ? "on" : p?.request_logging === false ? "off" : "",
    zeroRetention: p?.zero_retention === true,
  };
}

/** readDraft returns the request body, or the message saying which limit is missing or wrong. */
function readDraft(d: Draft): LimitPolicyWrite | string {
  if (d.name.trim() === "") return "Enter a name.";
  const allowed_models = d.anyModel ? ["*"] : lines(d.models);
  if (allowed_models.length === 0) return "List the allowed models, or tick No limit.";
  const rate = { rpm: 0, tpm: 0 };
  for (const [field, name, text, any] of [
    ["rpm", "Requests per minute", d.rpm, d.anyRpm],
    ["tpm", "Tokens per minute", d.tpm, d.anyTpm],
  ] as const) {
    if (any) continue;
    const v = text.trim();
    if (v === "") return `${name}: enter a number, or tick No limit.`;
    if (!/^\d+$/.test(v) || Number(v) < 1 || Number(v) > MAX) return `${name} is a whole number from 1 to ${MAX}.`;
    rate[field] = Number(v);
  }
  const unlimited = d.mode === "per_key" && d.anyBudget;
  const budgets: NonNullable<LimitPolicyWrite["budgets"]> = [];
  for (const period of unlimited ? [] : periods) {
    const text = (d.budgets[period] ?? "").trim();
    if (text === "") continue;
    const usd = Number(text);
    if (!Number.isFinite(usd) || usd < 0 || usd > MAX) return `The ${period} budget is an amount in USD.`;
    budgets.push({ period, limit_usd: usd });
  }
  if (!unlimited && budgets.length === 0) return "Enter a budget for at least one period.";
  return {
    name: d.name.trim(),
    budget_mode: d.mode,
    allowed_models,
    denied_models: lines(d.deny),
    rate_limits: rate,
    ...(unlimited ? { unlimited_budget: true } : { budgets }),
    provider_budget_ids: d.providerBudgets,
    ...(d.logging ? { request_logging: d.logging === "on" } : {}),
    ...(d.zeroRetention ? { zero_retention: true } : {}),
  };
}

function PolicyForm({ policy, provider, onDone }: { policy?: LimitPolicy; provider: SharedBudget[]; onDone: () => void }) {
  const save = useSavePolicy(policy?.id);
  const [d, setD] = useState(() => draftOf(policy));
  const [problem, setProblem] = useState<string>();
  const [confirm, setConfirm] = useState<LimitPolicyWrite>();
  const set = (patch: Partial<Draft>) => setD({ ...d, ...patch });
  const keys = policy?.key_count ?? 0;
  const id = policy?.id ?? "new";

  const send = (body: LimitPolicyWrite) => save.mutate(body, { onSuccess: onDone, onSettled: () => setConfirm(undefined) });
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const body = readDraft(d);
    if (typeof body === "string") return setProblem(body);
    if (keys > 0) return setConfirm(body);
    send(body);
  };

  return (
    <form noValidate onSubmit={submit} aria-label={policy ? `Edit ${policy.name}` : "New policy"} className={policy ? "card space-y-3" : "space-y-3"}>
      <div className="flex flex-wrap gap-3">
        <div className="space-y-1">
          <Label htmlFor={`${id}-name`}>Policy name</Label>
          <Input id={`${id}-name`} value={d.name} onChange={(e) => set({ name: e.target.value })} />
        </div>
        <div className="space-y-1">
          <Label htmlFor={`${id}-mode`}>Budget counts</Label>
          <Select id={`${id}-mode`} value={d.mode} disabled={keys > 0} onChange={(e) => set({ mode: e.target.value as Draft["mode"] })}>
            <option value="per_key">Per key: each key gets the limit</option>
            <option value="shared">Shared: all its keys spend one pot</option>
          </Select>
        </div>
      </div>
      <div className="space-y-1">
        <Label htmlFor={`${id}-models`}>Allowed models</Label>
        <textarea id={`${id}-models`} rows={2} className={textarea} disabled={d.anyModel} value={d.models} onChange={(e) => set({ models: e.target.value })} />
        <NoLimit what="models" checked={d.anyModel} onChange={(anyModel) => set({ anyModel })} />
      </div>
      <div className="space-y-1">
        <Label htmlFor={`${id}-deny`}>Denied models</Label>
        <textarea id={`${id}-deny`} rows={2} className={textarea} value={d.deny} onChange={(e) => set({ deny: e.target.value })} />
      </div>
      <div className="grid grid-cols-2 gap-3">
        <div className="space-y-1">
          <Label htmlFor={`${id}-rpm`}>Requests per minute</Label>
          <Input id={`${id}-rpm`} inputMode="numeric" disabled={d.anyRpm} value={d.rpm} onChange={(e) => set({ rpm: e.target.value })} />
          <NoLimit what="requests per minute" checked={d.anyRpm} onChange={(anyRpm) => set({ anyRpm })} />
        </div>
        <div className="space-y-1">
          <Label htmlFor={`${id}-tpm`}>Tokens per minute</Label>
          <Input id={`${id}-tpm`} inputMode="numeric" disabled={d.anyTpm} value={d.tpm} onChange={(e) => set({ tpm: e.target.value })} />
          <NoLimit what="tokens per minute" checked={d.anyTpm} onChange={(anyTpm) => set({ anyTpm })} />
        </div>
      </div>
      <div className="grid grid-cols-2 gap-3">
        {periods.map((p) => (
          <div key={p} className="space-y-1">
            <Label htmlFor={`${id}-b-${p}`}>Budget, {p} (USD)</Label>
            <Input
              id={`${id}-b-${p}`}
              inputMode="decimal"
              disabled={d.mode === "per_key" && d.anyBudget}
              value={d.budgets[p] ?? ""}
              onChange={(e) => set({ budgets: { ...d.budgets, [p]: e.target.value } })}
            />
          </div>
        ))}
      </div>
      {d.mode === "per_key" && <NoLimit what="budget" checked={d.anyBudget} onChange={(anyBudget) => set({ anyBudget })} />}
      <p className="text-xs text-muted">With a budget, models without a price are refused. For such a model, tick No limit.</p>
      {provider.length > 0 && (
        <fieldset className="space-y-1">
          <legend className="text-sm font-medium">Provider budgets its keys also draw from</legend>
          {provider.map((b) => (
            <label key={b.id} className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={d.providerBudgets.includes(b.id)}
                onChange={(e) =>
                  set({ providerBudgets: e.target.checked ? [...d.providerBudgets, b.id] : d.providerBudgets.filter((x) => x !== b.id) })
                }
              />
              {b.name}
            </label>
          ))}
        </fieldset>
      )}
      <div className="space-y-1">
        <Label htmlFor={`${id}-logging`}>Request logging</Label>
        <Select id={`${id}-logging`} value={d.logging} onChange={(e) => set({ logging: e.target.value })}>
          <option value="">Inherit from team or organisation</option>
          <option value="on">On: log request and response bodies</option>
          <option value="off">Off</option>
        </Select>
      </div>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={d.zeroRetention} onChange={(e) => set({ zeroRetention: e.target.checked })} />
        Zero retention (never keep content, whatever any other level says)
      </label>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={save.error} />
      <div className="flex gap-2">
        <Button type="submit" variant={policy ? "outline" : "default"} disabled={save.isPending}>
          {policy ? "Save policy" : "Create policy"}
        </Button>
        {policy && (
          <Button type="button" variant="outline" onClick={onDone}>
            Cancel
          </Button>
        )}
      </div>
      <ConfirmDialog
        open={confirm !== undefined}
        title={`Change ${policy?.name ?? "policy"}?`}
        description={`This changes the limits of ${keys} ${keys === 1 ? "key" : "keys"}.`}
        confirmLabel="Apply"
        pending={save.isPending}
        onCancel={() => setConfirm(undefined)}
        onConfirm={() => confirm && send(confirm)}
      />
    </form>
  );
}

function PolicyCard({ p, provider }: { p: LimitPolicy; provider: SharedBudget[] }) {
  const del = useDeletePolicy();
  const [editing, setEditing] = useState(false);
  const [confirming, setConfirming] = useState(false);
  if (editing) return <PolicyForm policy={p} provider={provider} onDone={() => setEditing(false)} />;
  const keys = p.key_count ?? 0;
  return (
    <article aria-label={p.name} className="space-y-2 card">
      <h2 className="font-semibold">{p.name}</h2>
      <p className="text-sm text-muted">
        {p.complete ? describePolicy(p) : "Not complete: edit it to set models and rate limits before giving it to a key."}. Used by {keys}{" "}
        {keys === 1 ? "key" : "keys"}.
      </p>
      {p.budget_mode === "shared" &&
        p.budgets.map((b) => (
          <p key={b.period} className="text-xs text-muted">
            {b.period}: ${b.spent_usd.toFixed(4)} of ${b.limit_usd} spent
          </p>
        ))}
      <ErrorNotice error={del.error} />
      <div className="flex gap-2">
        <Button variant="outline" size="sm" aria-label={`Edit ${p.name}`} onClick={() => setEditing(true)}>
          Edit
        </Button>
        <Button variant="outline" size="sm" aria-label={`Delete ${p.name}`} onClick={() => setConfirming(true)}>
          Delete
        </Button>
      </div>
      <ConfirmDialog
        open={confirming}
        title={`Delete policy ${p.name}?`}
        description="A policy that keys use cannot be deleted."
        pending={del.isPending}
        onCancel={() => setConfirming(false)}
        onConfirm={() => del.mutate(p.id, { onSettled: () => setConfirming(false) })}
      />
    </article>
  );
}

/** PoliciesPage defines the limit policies keys are given, and decides requests. */
export function PoliciesPage() {
  const q = useLimitPolicies();
  const shared = useSharedBudgets();
  const pending = usePendingRequests();
  const me = useMe();
  const providers = useProviders();
  const [made, setMade] = useState(0);
  const [creating, setCreating] = useState(false);
  const names = providers.data?.pages.flatMap((p) => p.data) ?? [];
  const provider = (shared.data ?? []).filter((b) => b.provider_id !== null);
  const filter = useFilter(q.data ?? [], "policies", (p) => p.name);
  return (
    <section className="space-y-4">
      <PageHeader
        title="Policies"
        purpose="A policy holds a key's models, rate limits, budget and logging. Each key is given one; editing it changes every key on it."
        action={<Button onClick={() => setCreating(true)}>New policy</Button>}
      />
      <SetupNext />
      {(pending.data?.length ?? 0) > 0 && <RequestList requests={pending.data ?? []} admin me={me.data?.id} />}
      <ErrorNotice error={q.error ?? pending.error} />
      {q.isSuccess && q.data.length === 0 && (
        <EmptyState
          title="No policies yet"
          action={
            <Button variant="outline" onClick={() => setCreating(true)}>
              Create your first policy
            </Button>
          }
        >
          A key cannot be created without one.
        </EmptyState>
      )}
      {filter.bar}
      {filter.shown.map((p) => (
        <PolicyCard key={p.id} p={p} provider={provider} />
      ))}
      <SidePanel open={creating} onOpenChange={setCreating} title="Create policy" description="The limits a key gets. Every key needs one.">
        <PolicyForm
          key={made}
          provider={provider}
          onDone={() => {
            setMade(made + 1);
            setCreating(false);
          }}
        />
      </SidePanel>
      <ProviderBudgets budgets={provider} providers={names} />
    </section>
  );
}
