import { type LimitPolicy, useLimitPolicies } from "@/api/policies";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

/** describePolicy is one line saying what a policy limits. */
export function describePolicy(p: LimitPolicy): string {
  const rate = (v: number | null | undefined, unit: string) => (v ? `${v} ${unit}` : `no ${unit} limit`);
  const money = p.budgets.map((b) => `$${b.limit_usd} ${b.period}`).join(", ");
  return [
    rate(p.rate_limits?.rpm, "requests/min"),
    rate(p.rate_limits?.tpm, "tokens/min"),
    money ? `${money} ${p.budget_mode === "shared" ? "shared" : "per key"}` : "no budget",
  ].join(", ");
}

/** PolicySelect picks a limit policy. One that does not state every limit cannot be picked. */
export function PolicySelect({ id, value, onChange, none }: { id: string; value: string; onChange: (v: string) => void; none: string }) {
  const q = useLimitPolicies();
  const chosen = q.data?.find((p) => p.id === value);
  return (
    <div className="space-y-1">
      <Label htmlFor={id}>Policy</Label>
      <Select id={id} value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">{none}</option>
        {q.data?.map((p) => (
          <option key={p.id} value={p.id} disabled={!p.complete}>
            {p.name}
            {!p.complete && " (not complete)"}
          </option>
        ))}
      </Select>
      {chosen && <p className="text-xs text-slate-500">{describePolicy(chosen)}</p>}
      {q.data?.length === 0 && <p className="text-xs text-slate-500">No policies yet. An admin creates them on the Policies page.</p>}
      <ErrorNotice error={q.error} />
    </div>
  );
}
