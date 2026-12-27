import { type FormEvent, useState } from "react";
import { type BudgetChange, useSaveScopeBudgets, useScopeBudgets } from "@/api/teamQueries";
import type { Budget } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { periods } from "@/components/fields";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const MAX = 1_000_000_000;

function BudgetForm({ teamId, accountId, budgets }: { teamId?: string; accountId?: string; budgets: Budget[] }) {
  const save = useSaveScopeBudgets(teamId, accountId);
  const stored = (p: string) => budgets.find((b) => b.period === p);
  const [draft, setDraft] = useState<Record<string, string>>(() =>
    Object.fromEntries(budgets.map((b) => [b.period, String(b.limit_usd)])),
  );
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const changes: BudgetChange[] = [];
    for (const period of periods) {
      const text = (draft[period] ?? "").trim();
      const before = stored(period);
      if (text === "") {
        if (before) changes.push({ period, limit: null });
        continue;
      }
      const limit = Number(text);
      if (!Number.isFinite(limit) || limit < 0 || limit > MAX) return setProblem(`The ${period} budget is an amount in USD.`);
      if (limit !== before?.limit_usd) changes.push({ period, limit });
    }
    save.mutate(changes);
  };

  return (
    <form noValidate onSubmit={submit} className="space-y-3">
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        {periods.map((p) => (
          <div key={p} className="space-y-1">
            <Label htmlFor={`sb-${p}`}>Budget, {p} (USD)</Label>
            <Input id={`sb-${p}`} inputMode="decimal" value={draft[p] ?? ""} onChange={(e) => setDraft({ ...draft, [p]: e.target.value })} />
            {stored(p) && <p className="text-xs text-muted">Spent ${stored(p)?.spent_usd.toFixed(4)}</p>}
          </div>
        ))}
      </div>
      <p className="text-xs text-muted">
        Empty means no budget for that period. A new budget counts spend from now on. With any budget set, models without a price are
        refused.
      </p>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={save.error} />
      <Button type="submit" variant="outline" disabled={save.isPending}>
        Save budgets
      </Button>
    </form>
  );
}

/** ScopeBudgets edits the budgets of a service account or a team, or of the organisation when both are absent. */
export function ScopeBudgets({ teamId, accountId }: { teamId?: string; accountId?: string }) {
  const q = useScopeBudgets(teamId, accountId);
  if (q.error) return <ErrorNotice error={q.error} />;
  if (!q.data) return <p>Loading…</p>;
  return <BudgetForm {...(teamId === undefined ? {} : { teamId })} {...(accountId === undefined ? {} : { accountId })} budgets={q.data} />;
}
