import { type FormEvent, useState } from "react";
import { ApiError } from "@/api/client";
import { type ProviderLimit, type ProviderLimitValues, useProviderLimits, useSaveProviderLimit } from "@/api/providerLimitQueries";
import type { Period } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { periods } from "@/components/fields";
import { SidePanel } from "@/components/SidePanel";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const MAX = 1_000_000_000;
const fullNames = { rpm: "Requests used up", tpm: "Tokens used up", budget: "Budget used up" } as const;
const count = (n: number) => n.toLocaleString("en-US");
const money = (n: number) => `$${n.toFixed(n !== 0 && Math.abs(n) < 1 ? 4 : 2)}`;

interface Row {
  credentialId?: string;
  name: string;
  limit: ProviderLimit;
}

function EditLimit({ providerId, row }: { providerId: string; row: Row }) {
  const save = useSaveProviderLimit(providerId);
  const [open, setOpen] = useState(false);
  const [rpm, setRpm] = useState("");
  const [tpm, setTpm] = useState("");
  const [budget, setBudget] = useState("");
  const [period, setPeriod] = useState<Period>("monthly");
  const [problem, setProblem] = useState<string>();

  const toggle = (next: boolean) => {
    if (next) {
      const l = row.limit;
      setRpm(l.rpm ? String(l.rpm) : "");
      setTpm(l.tpm ? String(l.tpm) : "");
      setBudget(l.budget_usd ? String(l.budget_usd) : "");
      setPeriod(l.budget_period || "monthly");
      setProblem(undefined);
      save.reset();
    }
    setOpen(next);
  };

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const whole = (text: string) => (text.trim() === "" ? 0 : Number(text));
    const body: ProviderLimitValues = { rpm: whole(rpm), tpm: whole(tpm), budget_usd: whole(budget), budget_period: "" };
    for (const n of [body.rpm ?? 0, body.tpm ?? 0]) {
      if (!Number.isInteger(n) || n < 0 || n > MAX) return setProblem("Requests and tokens per minute are whole numbers.");
    }
    const usd = body.budget_usd ?? 0;
    if (!Number.isFinite(usd) || usd < 0 || usd > MAX) return setProblem("The budget is an amount in USD.");
    if (usd > 0) body.budget_period = period;
    save.mutate({ credentialId: row.credentialId, body }, { onSuccess: () => setOpen(false) });
  };

  return (
    <SidePanel
      open={open}
      onOpenChange={toggle}
      title={`Limits: ${row.name}`}
      description="Every caller counts towards these. Leave a field empty for no limit."
      trigger={
        <Button variant="outline" size="sm" aria-label={`Edit limits of ${row.name}`}>
          Edit
        </Button>
      }
    >
      <form noValidate onSubmit={submit} className="space-y-4" aria-label="Limits">
        <div className="space-y-1">
          <Label htmlFor="l-rpm">Requests per minute</Label>
          <Input id="l-rpm" inputMode="numeric" value={rpm} onChange={(e) => setRpm(e.target.value)} placeholder="No limit" />
        </div>
        <div className="space-y-1">
          <Label htmlFor="l-tpm">Tokens per minute</Label>
          <Input id="l-tpm" inputMode="numeric" value={tpm} onChange={(e) => setTpm(e.target.value)} placeholder="No limit" />
        </div>
        <div className="grid grid-cols-2 gap-3">
          <div className="space-y-1">
            <Label htmlFor="l-budget">Budget (USD)</Label>
            <Input id="l-budget" inputMode="decimal" value={budget} onChange={(e) => setBudget(e.target.value)} placeholder="No budget" />
          </div>
          <div className="space-y-1">
            <Label htmlFor="l-period">Budget period</Label>
            <Select id="l-period" value={period} onChange={(e) => setPeriod(e.target.value as Period)}>
              {periods.map((p) => (
                <option key={p} value={p}>
                  {p}
                </option>
              ))}
            </Select>
          </div>
        </div>
        <p className="text-xs text-muted">A budget needs a price for every model called. Each gateway copy counts on its own.</p>
        {problem && <Alert>{problem}</Alert>}
        <ErrorNotice error={save.error} />
        <Button type="submit" disabled={save.isPending}>
          Save limits
        </Button>
      </form>
    </SidePanel>
  );
}

function Usage({ used, limit }: { used: number; limit: number }) {
  if (!limit) return <span className="text-muted">No limit</span>;
  return (
    <>
      {count(used)} of {count(limit)}
    </>
  );
}

function Budget({ l }: { l: ProviderLimit }) {
  if (!l.budget_usd) return <span className="text-muted">No budget</span>;
  return (
    <>
      <div>
        {money(l.spent_usd)} of {money(l.budget_usd)} {l.budget_period}
      </div>
      {l.resets_at && <div className="text-xs text-muted">Resets {new Date(l.resets_at).toLocaleString()}</div>}
    </>
  );
}

/** ProviderLimits shows what is used of a provider's limits and edits them. */
export function ProviderLimits({ providerId }: { providerId: string }) {
  const q = useProviderLimits(providerId);
  // Only admins may read or change limits.
  if (q.error instanceof ApiError && q.error.status === 403) return null;
  const rows: Row[] = q.data
    ? [
        { name: "Whole provider", limit: q.data.provider },
        ...q.data.credentials.map((c) => ({ credentialId: c.id, name: `Key ${c.label}`, limit: c.limit })),
      ]
    : [];
  return (
    <section className="space-y-3">
      <div>
        <h2 className="text-lg font-semibold">Limits</h2>
        <p className="text-sm text-muted">
          What this provider and each of its keys may take, from all callers together. A full key is skipped for the next one.
        </p>
      </div>
      <ErrorNotice error={q.error} />
      {rows.length > 0 && (
        <Table aria-label="Provider limits">
          <THead>
            <TR>
              <TH>Applies to</TH>
              <TH>Requests this minute</TH>
              <TH>Tokens this minute</TH>
              <TH>Budget spent</TH>
              <TH>Status</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {rows.map((r) => {
              const l = r.limit;
              const limited = l.rpm > 0 || l.tpm > 0 || l.budget_usd > 0;
              return (
                <TR key={r.credentialId ?? "provider"}>
                  <TD>{r.name}</TD>
                  <TD>
                    <Usage used={l.used_requests} limit={l.rpm} />
                  </TD>
                  <TD>
                    <Usage used={l.used_tokens} limit={l.tpm} />
                  </TD>
                  <TD>
                    <Budget l={l} />
                  </TD>
                  <TD className="whitespace-nowrap">
                    {l.full ? <Badge tone="red">{fullNames[l.full]}</Badge> : <Badge tone={limited ? "green" : "gray"}>{limited ? "Has room" : "Open"}</Badge>}
                  </TD>
                  <TD>
                    <EditLimit providerId={providerId} row={r} />
                  </TD>
                </TR>
              );
            })}
          </TBody>
        </Table>
      )}
    </section>
  );
}
