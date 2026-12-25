import { type FormEvent, useState } from "react";
import type { Key } from "@/api/queries";
import {
  type Budget,
  type Config,
  type KeyPolicy,
  type Period,
  useConfigs,
  useKeyBudgets,
  useKeyPolicy,
  useSaveKeySettings,
} from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const periods: Period[] = ["daily", "weekly", "monthly", "total"];
const textarea = "w-full rounded-md border border-slate-300 bg-white px-3 py-1 font-mono text-xs";

const lines = (s: string) =>
  s
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);

/** nextList keeps "[] allows nothing" when the box was and still is empty; an emptied box lifts the list. */
function nextList(text: string, before: string[] | null | undefined): string[] | undefined {
  const list = lines(text);
  if (list.length > 0) return list;
  return before && before.length === 0 ? [] : undefined;
}

interface FormProps {
  k: Key;
  configs: Config[];
  policy: KeyPolicy;
  budgets: Budget[];
  onDone: () => void;
}

function SettingsForm({ k, configs, policy, budgets, onDone }: FormProps) {
  const save = useSaveKeySettings();
  const [configId, setConfigId] = useState(k.config_id ?? "");
  const [allow, setAllow] = useState((policy.allow ?? []).join("\n"));
  const [deny, setDeny] = useState((policy.deny ?? []).join("\n"));
  const [tracing, setTracing] = useState(policy.tracing === true ? "on" : policy.tracing === false ? "off" : "");
  const [zeroRetention, setZeroRetention] = useState(policy.zero_retention === true);
  const [rpm, setRpm] = useState(policy.rate_limits?.rpm?.toString() ?? "");
  const [tpm, setTpm] = useState(policy.rate_limits?.tpm?.toString() ?? "");
  const [limits, setLimits] = useState<Record<string, string>>(() =>
    Object.fromEntries(budgets.map((b) => [b.period, String(b.limit_usd)])),
  );
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    for (const [name, v] of [["Requests per minute", rpm], ["Tokens per minute", tpm]] as const) {
      if (v.trim() !== "" && !/^\d+$/.test(v.trim())) return setProblem(`${name} is a whole number.`);
    }
    const setBudgets: { period: Period; limit_usd: number }[] = [];
    const removeBudgets: Period[] = [];
    for (const period of periods) {
      const text = (limits[period] ?? "").trim();
      const before = budgets.find((b) => b.period === period);
      if (text === "") {
        if (before) removeBudgets.push(period);
        continue;
      }
      const usd = Number(text);
      if (!Number.isFinite(usd) || usd < 0) return setProblem(`The ${period} budget is an amount in USD.`);
      if (usd !== before?.limit_usd) setBudgets.push({ period, limit_usd: usd });
    }
    const next: KeyPolicy = { ...policy };
    delete next.allow;
    delete next.deny;
    delete next.rate_limits;
    delete next.tracing;
    delete next.zero_retention;
    if (tracing !== "") next.tracing = tracing === "on";
    if (zeroRetention) next.zero_retention = true;
    const a = nextList(allow, policy.allow);
    const d = nextList(deny, policy.deny);
    if (a) next.allow = a;
    if (d) next.deny = d;
    const rl: { rpm?: number; tpm?: number } = {};
    if (rpm.trim() !== "") rl.rpm = Number(rpm);
    if (tpm.trim() !== "") rl.tpm = Number(tpm);
    if (Object.keys(rl).length > 0) next.rate_limits = rl;
    save.mutate(
      {
        id: k.id,
        ...(configId !== (k.config_id ?? "") ? { configId: configId || null } : {}),
        policy: next,
        setBudgets,
        removeBudgets,
      },
      { onSuccess: onDone },
    );
  };

  return (
    <form noValidate onSubmit={submit} className="space-y-3">
      <div className="space-y-1">
        <Label htmlFor="ks-config">Routing config</Label>
        <Select id="ks-config" value={configId} onChange={(e) => setConfigId(e.target.value)}>
          <option value="">None (call models by slug or alias)</option>
          {configs.map((c) => (
            <option key={c.id} value={c.id}>
              {c.name}
            </option>
          ))}
        </Select>
      </div>
      <div className="space-y-1">
        <Label htmlFor="ks-allow">Allowed models</Label>
        <textarea id="ks-allow" rows={3} className={textarea} value={allow} onChange={(e) => setAllow(e.target.value)} />
        <p className="text-xs text-slate-500">One slug, alias or pattern such as openai/* per line. Empty adds no restriction.</p>
      </div>
      <div className="space-y-1">
        <Label htmlFor="ks-deny">Denied models</Label>
        <textarea id="ks-deny" rows={2} className={textarea} value={deny} onChange={(e) => setDeny(e.target.value)} />
      </div>
      <div className="grid grid-cols-2 gap-3">
        <div className="space-y-1">
          <Label htmlFor="ks-rpm">Requests per minute</Label>
          <Input id="ks-rpm" inputMode="numeric" value={rpm} onChange={(e) => setRpm(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="ks-tpm">Tokens per minute</Label>
          <Input id="ks-tpm" inputMode="numeric" value={tpm} onChange={(e) => setTpm(e.target.value)} />
        </div>
        {periods.map((p) => (
          <div key={p} className="space-y-1">
            <Label htmlFor={`ks-b-${p}`}>Budget, {p} (USD)</Label>
            <Input
              id={`ks-b-${p}`}
              inputMode="decimal"
              value={limits[p] ?? ""}
              onChange={(e) => setLimits({ ...limits, [p]: e.target.value })}
            />
          </div>
        ))}
      </div>
      <div className="space-y-1">
        <Label htmlFor="ks-tracing">Request logging</Label>
        <Select id="ks-tracing" value={tracing} onChange={(e) => setTracing(e.target.value)}>
          <option value="">Inherit from team or organisation</option>
          <option value="on">On: log request and response bodies</option>
          <option value="off">Off</option>
        </Select>
      </div>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={zeroRetention} onChange={(e) => setZeroRetention(e.target.checked)} />
        Zero retention (never keep content, whatever any other level says)
      </label>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={save.error} />
      <div className="flex justify-end">
        <Button type="submit" disabled={save.isPending}>
          Save
        </Button>
      </div>
    </form>
  );
}

function Loader({ k, onDone }: { k: Key; onDone: () => void }) {
  const configs = useConfigs();
  const policy = useKeyPolicy(k.id);
  const budgets = useKeyBudgets(k.id);
  const error = configs.error ?? policy.error ?? budgets.error;
  if (error) return <ErrorNotice error={error} />;
  if (!configs.data || !policy.data || !budgets.data) return <p>Loading…</p>;
  return <SettingsForm k={k} configs={configs.data} policy={policy.data} budgets={budgets.data} onDone={onDone} />;
}

/** KeySettings edits a key's config, model lists, rate limits and budgets. */
export function KeySettings({ k }: { k: Key }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button variant="outline" size="sm" aria-label={`Settings for ${k.name}`} onClick={() => setOpen(true)}>
        Settings
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="max-h-[90vh] overflow-y-auto whitespace-normal">
          <DialogTitle>Settings for {k.name}</DialogTitle>
          <DialogDescription>Changes apply after the next config publish, usually within a second.</DialogDescription>
          <Loader k={k} onDone={() => setOpen(false)} />
        </DialogContent>
      </Dialog>
    </>
  );
}
