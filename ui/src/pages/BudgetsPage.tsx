import { type FormEvent, useState } from "react";
import {
  type SharedBudget,
  useCreateSharedBudget,
  useDeleteSharedBudget,
  useSaveSharedBudget,
  useSharedBudgets,
} from "@/api/budgetQueries";
import { useProviders } from "@/api/queries";
import type { Period } from "@/api/wi24Queries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { periods } from "@/components/KeyLimits";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const MAX = 1_000_000_000;

type Draft = Partial<Record<Period, string>>;

/** readPeriods returns the limits typed in, or the message saying which is wrong. */
function readPeriods(d: Draft): { period: Period; limit_usd: number }[] | string {
  const out: { period: Period; limit_usd: number }[] = [];
  for (const period of periods) {
    const text = (d[period] ?? "").trim();
    if (text === "") continue;
    const usd = Number(text);
    if (!Number.isFinite(usd) || usd < 0 || usd > MAX) return `The ${period} budget is an amount in USD.`;
    out.push({ period, limit_usd: usd });
  }
  return out.length === 0 ? "Enter a limit for at least one period." : out;
}

function PeriodInputs({ id, value, onChange, spent }: { id: string; value: Draft; onChange: (d: Draft) => void; spent?: SharedBudget["budgets"] }) {
  return (
    <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
      {periods.map((p) => {
        const stored = spent?.find((b) => b.period === p);
        return (
          <div key={p} className="space-y-1">
            <Label htmlFor={`${id}-${p}`}>Limit, {p} (USD)</Label>
            <Input id={`${id}-${p}`} inputMode="decimal" value={value[p] ?? ""} onChange={(e) => onChange({ ...value, [p]: e.target.value })} />
            {stored && <p className="text-xs text-slate-500">Spent ${stored.spent_usd.toFixed(4)}</p>}
          </div>
        );
      })}
    </div>
  );
}

function CreateBudget() {
  const create = useCreateSharedBudget();
  const providers = useProviders();
  const [name, setName] = useState("");
  const [providerId, setProviderId] = useState("");
  const [draft, setDraft] = useState<Draft>({});
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    if (name.trim() === "") return setProblem("Enter a name.");
    const budgets = readPeriods(draft);
    if (typeof budgets === "string") return setProblem(budgets);
    create.mutate(
      { name: name.trim(), budgets, ...(providerId ? { provider_id: providerId } : {}) },
      {
        onSuccess: () => {
          setName("");
          setProviderId("");
          setDraft({});
        },
      },
    );
  };

  return (
    <form noValidate onSubmit={submit} aria-label="New budget" className="space-y-3">
      <div className="flex flex-wrap gap-3">
        <div className="space-y-1">
          <Label htmlFor="nb-name">Budget name</Label>
          <Input id="nb-name" value={name} onChange={(e) => setName(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="nb-provider">Counts calls to</Label>
          <Select id="nb-provider" value={providerId} onChange={(e) => setProviderId(e.target.value)}>
            <option value="">Every provider</option>
            {providers.data?.pages.flatMap((p) => p.data).map((p) => (
              <option key={p.id} value={p.id}>
                {p.name} only
              </option>
            ))}
          </Select>
        </div>
      </div>
      <PeriodInputs id="nb" value={draft} onChange={setDraft} />
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={create.error} />
      <Button type="submit" disabled={create.isPending}>
        Create budget
      </Button>
    </form>
  );
}

function BudgetCard({ b, provider }: { b: SharedBudget; provider: string }) {
  const save = useSaveSharedBudget(b.id);
  const del = useDeleteSharedBudget();
  const [confirming, setConfirming] = useState(false);
  const [draft, setDraft] = useState<Draft>(() => Object.fromEntries(b.budgets.map((x) => [x.period, String(x.limit_usd)])));
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const next = readPeriods(draft);
    if (typeof next === "string") return setProblem(next);
    const changes = periods.flatMap((period) => {
      const before = b.budgets.find((x) => x.period === period)?.limit_usd;
      const after = next.find((x) => x.period === period)?.limit_usd;
      return before === after ? [] : [{ period, limit: after ?? null }];
    });
    save.mutate(changes);
  };

  return (
    <form noValidate onSubmit={submit} aria-label={b.name} className="space-y-3 rounded-md border border-slate-200 bg-white p-4">
      <h2 className="font-semibold">{b.name}</h2>
      <p className="text-sm text-slate-600">
        Counts calls to {provider}. Used by {b.key_count} {b.key_count === 1 ? "key" : "keys"}.
      </p>
      <PeriodInputs id={b.id} value={draft} onChange={setDraft} spent={b.budgets} />
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={save.error ?? del.error} />
      <div className="flex gap-2">
        <Button type="submit" disabled={save.isPending}>
          Save limits
        </Button>
        <Button type="button" variant="outline" aria-label={`Delete ${b.name}`} onClick={() => setConfirming(true)}>
          Delete
        </Button>
      </div>
      <ConfirmDialog
        open={confirming}
        title={`Delete budget ${b.name}?`}
        description="Its recorded spend is lost. A budget still used by a key cannot be deleted."
        pending={del.isPending}
        onCancel={() => setConfirming(false)}
        onConfirm={() => del.mutate(b.id, { onSettled: () => setConfirming(false) })}
      />
    </form>
  );
}

/** BudgetsPage lists and edits the budgets several keys share. */
export function BudgetsPage() {
  const q = useSharedBudgets();
  const providers = useProviders();
  const name = (id: string | null) =>
    id === null ? "every provider" : `${providers.data?.pages.flatMap((p) => p.data).find((p) => p.id === id)?.name ?? id} only`;
  return (
    <section className="space-y-4">
      <h1 className="text-xl font-semibold">Budgets</h1>
      <p className="text-sm text-slate-600">
        A shared budget is one limit that every key attached to it spends from. Attach keys in a key's settings.
      </p>
      <CreateBudget />
      <ErrorNotice error={q.error} />
      {q.isSuccess && q.data.length === 0 && <p className="text-slate-600">No shared budgets yet.</p>}
      {q.data?.map((b) => <BudgetCard key={b.id} b={b} provider={name(b.provider_id)} />)}
    </section>
  );
}
