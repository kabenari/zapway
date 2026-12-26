import { type FormEvent, useState } from "react";
import type { Key } from "@/api/queries";
import {
  type Budget,
  type Config,
  type KeyPolicy,
  useConfigs,
  useKeyBudgets,
  useKeyPolicy,
  useSaveKeySettings,
} from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { draftFrom, KeyLimitsFields, lines, readLimits, textarea } from "@/components/KeyLimits";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

/** nextDeny keeps "[] denies nothing" as written when the box was and still is empty. */
export function nextDeny(text: string, before: string[] | null | undefined): string[] | undefined {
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
  const [deny, setDeny] = useState((policy.deny ?? []).join("\n"));
  const [tracing, setTracing] = useState(policy.tracing === true ? "on" : policy.tracing === false ? "off" : "");
  const [zeroRetention, setZeroRetention] = useState(policy.zero_retention === true);
  const [draft, setDraft] = useState(() => draftFrom(policy, budgets, k.budget_ids));
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const limits = readLimits(draft);
    if (typeof limits === "string") return setProblem(limits);
    // The limits route keeps the other policy fields. The policy is written only when one of those changed.
    const next: KeyPolicy = {
      ...policy,
      allow: limits.allowed_models,
      rate_limits: { ...policy.rate_limits, ...limits.rate_limits },
      unlimited_budget: limits.unlimited_budget,
      deny: nextDeny(deny, policy.deny),
      tracing: tracing === "" ? undefined : tracing === "on",
      zero_retention: zeroRetention || undefined,
    };
    const changed =
      deny !== (policy.deny ?? []).join("\n") ||
      next.tracing !== (policy.tracing ?? undefined) ||
      zeroRetention !== (policy.zero_retention === true);
    save.mutate(
      {
        id: k.id,
        ...(configId !== (k.config_id ?? "") ? { configId: configId || null } : {}),
        limits,
        ...(changed ? { policy: next } : {}),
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
      <KeyLimitsFields value={draft} onChange={setDraft} />
      <div className="space-y-1">
        <Label htmlFor="ks-deny">Denied models</Label>
        <textarea id="ks-deny" rows={2} className={textarea} value={deny} onChange={(e) => setDeny(e.target.value)} />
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
