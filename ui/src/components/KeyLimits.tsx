import { useSharedBudgets } from "@/api/budgetQueries";
import type { components } from "@/api/schema";
import type { Budget, KeyPolicy, Period } from "@/api/wi24Queries";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

export type KeyLimitsBody = components["schemas"]["KeyLimits"];

export const periods: Period[] = ["daily", "weekly", "monthly", "total"];
export const textarea = "w-full rounded-md border border-slate-300 bg-white px-3 py-1 font-mono text-xs disabled:opacity-50";

const MAX = 1_000_000_000;

export const lines = (s: string) =>
  s
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);

/** LimitsDraft is what the limit fields hold. A limit is stated by a value or by its "No limit" box. */
export interface LimitsDraft {
  models: string;
  anyModel: boolean;
  rpm: string;
  anyRpm: boolean;
  tpm: string;
  anyTpm: boolean;
  budgets: Partial<Record<Period, string>>;
  anyBudget: boolean;
  /** The shared budgets ticked. Absent leaves the key's attachments as they are. */
  shared?: string[];
}

export const emptyLimits: LimitsDraft = {
  models: "",
  anyModel: false,
  rpm: "",
  anyRpm: false,
  tpm: "",
  anyTpm: false,
  budgets: {},
  anyBudget: false,
};

/** draftFrom shows the stored limits. A limit the key does not state stays empty and unticked. */
export function draftFrom(policy: KeyPolicy, budgets: Budget[], shared: string[] = []): LimitsDraft {
  const allow = policy.allow ?? [];
  const anyModel = allow.length === 1 && allow[0] === "*";
  const rate = (v: number | null | undefined) => (v ? String(v) : "");
  return {
    models: anyModel ? "" : allow.join("\n"),
    anyModel,
    rpm: rate(policy.rate_limits?.rpm),
    anyRpm: policy.rate_limits?.rpm === 0,
    tpm: rate(policy.rate_limits?.tpm),
    anyTpm: policy.rate_limits?.tpm === 0,
    budgets: Object.fromEntries(budgets.map((b) => [b.period, String(b.limit_usd)])),
    anyBudget: budgets.length === 0 && policy.unlimited_budget === true,
    ...(shared.length > 0 ? { shared } : {}),
  };
}

/** readLimits returns the request body, or the message saying which limit is missing or wrong. */
export function readLimits(d: LimitsDraft): KeyLimitsBody | string {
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
  const body: KeyLimitsBody = { allowed_models, rate_limits: rate, ...(d.shared ? { budget_ids: d.shared } : {}) };
  if (d.anyBudget) return { ...body, unlimited_budget: true };
  const budgets: NonNullable<KeyLimitsBody["budgets"]> = [];
  for (const period of periods) {
    const text = (d.budgets[period] ?? "").trim();
    if (text === "") continue;
    const usd = Number(text);
    if (!Number.isFinite(usd) || usd < 0 || usd > MAX) return `The ${period} budget is an amount in USD.`;
    budgets.push({ period, limit_usd: usd });
  }
  // A shared budget can stand in for the key's own. The server checks that it counts every provider.
  if (budgets.length === 0 && d.shared?.length) return body;
  if (budgets.length === 0) return "Enter a budget for at least one period, or tick No limit.";
  return { ...body, budgets };
}

export function NoLimit({ what, checked, onChange }: { what: string; checked: boolean; onChange: (v: boolean) => void }) {
  return (
    <label className="flex items-center gap-2 text-sm">
      <input type="checkbox" aria-label={`No limit on ${what}`} checked={checked} onChange={(e) => onChange(e.target.checked)} />
      No limit
    </label>
  );
}

/** KeyLimitsFields are the model, rate and budget limits, shared by creating and editing a key. */
export function KeyLimitsFields({ value: d, onChange }: { value: LimitsDraft; onChange: (d: LimitsDraft) => void }) {
  const set = (patch: Partial<LimitsDraft>) => onChange({ ...d, ...patch });
  const shared = useSharedBudgets();
  const ticked = d.shared ?? [];
  return (
    <>
      <div className="space-y-1">
        <Label htmlFor="kl-models">Allowed models</Label>
        <textarea
          id="kl-models"
          rows={3}
          className={textarea}
          disabled={d.anyModel}
          value={d.models}
          onChange={(e) => set({ models: e.target.value })}
        />
        <p className="text-xs text-slate-500">One slug, alias or pattern such as openai/* per line.</p>
        <NoLimit what="models" checked={d.anyModel} onChange={(anyModel) => set({ anyModel })} />
      </div>
      <div className="grid grid-cols-2 gap-3">
        <div className="space-y-1">
          <Label htmlFor="kl-rpm">Requests per minute</Label>
          <Input id="kl-rpm" inputMode="numeric" disabled={d.anyRpm} value={d.rpm} onChange={(e) => set({ rpm: e.target.value })} />
          <NoLimit what="requests per minute" checked={d.anyRpm} onChange={(anyRpm) => set({ anyRpm })} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="kl-tpm">Tokens per minute</Label>
          <Input id="kl-tpm" inputMode="numeric" disabled={d.anyTpm} value={d.tpm} onChange={(e) => set({ tpm: e.target.value })} />
          <NoLimit what="tokens per minute" checked={d.anyTpm} onChange={(anyTpm) => set({ anyTpm })} />
        </div>
      </div>
      <fieldset className="space-y-1">
        <legend className="text-sm font-medium">Budget</legend>
        <div className="grid grid-cols-2 gap-3">
          {periods.map((p) => (
            <div key={p} className="space-y-1">
              <Label htmlFor={`kl-b-${p}`}>Budget, {p} (USD)</Label>
              <Input
                id={`kl-b-${p}`}
                inputMode="decimal"
                disabled={d.anyBudget}
                value={d.budgets[p] ?? ""}
                onChange={(e) => set({ budgets: { ...d.budgets, [p]: e.target.value } })}
              />
            </div>
          ))}
        </div>
        <p className="text-xs text-slate-500">Fill at least one period. A budget refuses models that have no price.</p>
        <NoLimit what="budget" checked={d.anyBudget} onChange={(anyBudget) => set({ anyBudget })} />
      </fieldset>
      {(shared.data?.length ?? 0) > 0 && (
        <fieldset className="space-y-1">
          <legend className="text-sm font-medium">Shared budgets</legend>
          {shared.data?.map((b) => (
            <label key={b.id} className="flex items-center gap-2 text-sm">
              <input
                type="checkbox"
                checked={ticked.includes(b.id)}
                onChange={(e) => set({ shared: e.target.checked ? [...ticked, b.id] : ticked.filter((id) => id !== b.id) })}
              />
              {b.name}
              {b.provider_id !== null && " (one provider)"}
            </label>
          ))}
          <p className="text-xs text-slate-500">One that counts every provider can replace the budget above.</p>
        </fieldset>
      )}
    </>
  );
}
