import { type FormEvent, useState } from "react";
import { ApiError } from "@/api/client";
import { type Commitment, type CommitmentValues, useCommitment, useRemoveCommitment, useSaveCommitment } from "@/api/commitmentQueries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { SidePanel } from "@/components/SidePanel";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { formatUsd } from "@/lib/format";

const DAY = 24 * 60 * 60 * 1000;
const money = (usd: number) => formatUsd(usd * 1e9);

const warnings = {
  under_used: "At the last 7 days' pace the commitment will not be used up by its last day.",
  nearly_used: "90% or more of the credit is used.",
  runs_out: "At the last 7 days' pace the credit runs out before its last day.",
} as const;

// The end is kept as the moment after the last day, in UTC.
const lastDay = (endsAt: string) => new Date(Date.parse(endsAt) - 1).toISOString().slice(0, 10);

function EditCommitment({ providerId, current }: { providerId: string; current: Commitment | null }) {
  const save = useSaveCommitment(providerId);
  const [open, setOpen] = useState(false);
  const [kind, setKind] = useState<CommitmentValues["kind"]>("commitment");
  const [amount, setAmount] = useState("");
  const [before, setBefore] = useState("");
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");
  const [problem, setProblem] = useState<string>();

  const toggle = (next: boolean) => {
    if (next) {
      setKind(current?.kind ?? "commitment");
      setAmount(current ? String(current.amount_usd) : "");
      setBefore(current?.used_before_usd ? String(current.used_before_usd) : "");
      setFrom(current ? current.starts_at.slice(0, 10) : "");
      setTo(current ? lastDay(current.ends_at) : "");
      setProblem(undefined);
      save.reset();
    }
    setOpen(next);
  };

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const usd = Number(amount);
    const used = Number(before || 0);
    if (!Number.isFinite(usd) || usd <= 0) return setProblem("Enter the amount in USD.");
    if (!Number.isFinite(used) || used < 0) return setProblem("Used so far is an amount in USD.");
    if (!from || !to || to < from) return setProblem("Choose a first day and a last day.");
    const body: CommitmentValues = {
      kind,
      amount_usd: usd,
      used_before_usd: used,
      starts_at: `${from}T00:00:00Z`,
      ends_at: new Date(Date.parse(`${to}T00:00:00Z`) + DAY).toISOString(),
    };
    save.mutate(body, { onSuccess: () => setOpen(false) });
  };

  return (
    <SidePanel
      open={open}
      onOpenChange={toggle}
      title="Commitment or credit"
      description="Headroom routing prefers this provider while money is left. Days are in UTC."
      trigger={
        <Button variant="outline" size="sm">
          {current ? "Edit commitment" : "Add commitment"}
        </Button>
      }
    >
      <form noValidate onSubmit={submit} className="space-y-4" aria-label="Commitment">
        <div className="space-y-1">
          <Label htmlFor="cm-kind">Kind</Label>
          <Select id="cm-kind" value={kind} onChange={(e) => setKind(e.target.value as CommitmentValues["kind"])}>
            <option value="commitment">Commitment (spend you promised)</option>
            <option value="credit">Credit (money paid up front)</option>
          </Select>
        </div>
        <div className="space-y-1">
          <Label htmlFor="cm-amount">Amount (USD)</Label>
          <Input id="cm-amount" inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="cm-before">Used before or outside the gateway (USD)</Label>
          <Input id="cm-before" inputMode="decimal" value={before} onChange={(e) => setBefore(e.target.value)} placeholder="0" />
        </div>
        <div className="grid grid-cols-2 gap-3">
          <div className="space-y-1">
            <Label htmlFor="cm-from">First day</Label>
            <Input id="cm-from" type="date" value={from} onChange={(e) => setFrom(e.target.value)} />
          </div>
          <div className="space-y-1">
            <Label htmlFor="cm-to">Last day</Label>
            <Input id="cm-to" type="date" value={to} onChange={(e) => setTo(e.target.value)} />
          </div>
        </div>
        {problem && <Alert>{problem}</Alert>}
        <ErrorNotice error={save.error} />
        <Button type="submit" disabled={save.isPending}>
          Save commitment
        </Button>
      </form>
    </SidePanel>
  );
}

/** ProviderCommitment shows a provider's commitment or credit and edits it. */
export function ProviderCommitment({ providerId }: { providerId: string }) {
  const q = useCommitment(providerId);
  const remove = useRemoveCommitment(providerId);
  const [confirming, setConfirming] = useState(false);
  if (q.error instanceof ApiError && q.error.status === 403) return null;
  const c = q.data?.commitment;
  return (
    <section className="space-y-3" aria-label="Commitment or credit">
      <div>
        <h2 className="text-lg font-semibold">Commitment or credit</h2>
        <p className="text-sm text-muted">Money promised or already paid to this provider.</p>
      </div>
      <ErrorNotice error={q.error} />
      {q.data && (
        <>
          {c ? (
            <div className="space-y-2 text-sm">
              <p>
                {c.kind === "credit" ? "Credit" : "Commitment"} of {money(c.amount_usd)}, {c.starts_at.slice(0, 10)} to {lastDay(c.ends_at)}
              </p>
              <p>
                Used (estimate): {money(c.used_usd)}
                {c.per_day_usd > 0 && `, about ${money(c.per_day_usd)} a day`}
              </p>
              {c.warnings.map((w) => (
                <Alert key={w}>{warnings[w]}</Alert>
              ))}
            </div>
          ) : (
            <p className="text-sm text-muted">None set.</p>
          )}
          <p className="text-xs text-muted">{q.data.note}</p>
          <div className="flex gap-2">
            <EditCommitment providerId={providerId} current={c ?? null} />
            {c && (
              <Button variant="outline" size="sm" onClick={() => setConfirming(true)}>
                Remove commitment
              </Button>
            )}
          </div>
          <ConfirmDialog
            open={confirming}
            title="Remove the commitment?"
            description="Headroom routing stops preferring this provider."
            pending={remove.isPending}
            onCancel={() => setConfirming(false)}
            onConfirm={() => remove.mutate(undefined, { onSuccess: () => setConfirming(false) })}
          />
          <ErrorNotice error={remove.error} />
        </>
      )}
    </section>
  );
}
