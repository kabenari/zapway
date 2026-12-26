import { type FormEvent, useState } from "react";
import { useSaveScopePolicy, useScopePolicy } from "@/api/teamQueries";
import type { KeyPolicy } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/KeyLimits";
import { nextDeny as nextList } from "@/components/KeySettings";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const MAX = 1_000_000_000;

function PolicyForm({ teamId, accountId, policy }: { teamId?: string; accountId?: string; policy: KeyPolicy }) {
  const save = useSaveScopePolicy(teamId, accountId);
  const rate = (v: number | null | undefined) => (v ? String(v) : "");
  const [allow, setAllow] = useState((policy.allow ?? []).join("\n"));
  const [deny, setDeny] = useState((policy.deny ?? []).join("\n"));
  const [rpm, setRpm] = useState(rate(policy.rate_limits?.rpm));
  const [tpm, setTpm] = useState(rate(policy.rate_limits?.tpm));
  const [enforcement, setEnforcement] = useState<string>(policy.budget_enforcement ?? "");
  const [tracing, setTracing] = useState(policy.tracing === true ? "on" : policy.tracing === false ? "off" : "");
  const [zeroRetention, setZeroRetention] = useState(policy.zero_retention === true);
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    for (const v of [rpm, tpm]) {
      const t = v.trim();
      if (t !== "" && (!/^\d+$/.test(t) || Number(t) > MAX)) return setProblem(`A rate limit is a whole number up to ${MAX}.`);
    }
    // Fields this form does not show are kept as they are.
    const limits = {
      ...policy.rate_limits,
      rpm: rpm.trim() ? Number(rpm) : undefined,
      tpm: tpm.trim() ? Number(tpm) : undefined,
    };
    save.mutate({
      ...policy,
      allow: nextList(allow, policy.allow),
      deny: nextList(deny, policy.deny),
      rate_limits: Object.values(limits).some((v) => v !== undefined && v !== null) ? limits : undefined,
      budget_enforcement: enforcement === "soft" || enforcement === "strict" ? enforcement : undefined,
      tracing: tracing === "" ? undefined : tracing === "on",
      zero_retention: zeroRetention || undefined,
    });
  };

  return (
    <form noValidate onSubmit={submit} className="space-y-3">
      <div className="grid gap-3 sm:grid-cols-2">
        <div className="space-y-1">
          <Label htmlFor="sp-allow">Allowed models</Label>
          <textarea id="sp-allow" rows={3} className={textarea} value={allow} onChange={(e) => setAllow(e.target.value)} />
          <p className="text-xs text-slate-500">Empty adds no restriction. A key still needs its own list to allow a model too.</p>
        </div>
        <div className="space-y-1">
          <Label htmlFor="sp-deny">Denied models</Label>
          <textarea id="sp-deny" rows={3} className={textarea} value={deny} onChange={(e) => setDeny(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="sp-rpm">Requests per minute, per key</Label>
          <Input id="sp-rpm" inputMode="numeric" value={rpm} onChange={(e) => setRpm(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="sp-tpm">Tokens per minute, per key</Label>
          <Input id="sp-tpm" inputMode="numeric" value={tpm} onChange={(e) => setTpm(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="sp-enforce">Budget enforcement</Label>
          <Select id="sp-enforce" value={enforcement} onChange={(e) => setEnforcement(e.target.value)}>
            <option value="">Not set (soft unless another level says strict)</option>
            <option value="soft">Soft: never cut a response</option>
            <option value="strict">Strict: cap output to what is left</option>
          </Select>
        </div>
        <div className="space-y-1">
          <Label htmlFor="sp-tracing">Request logging</Label>
          <Select id="sp-tracing" value={tracing} onChange={(e) => setTracing(e.target.value)}>
            <option value="">{accountId !== undefined ? "Inherit from the team" : teamId === undefined ? "Not set (off)" : "Inherit from the organisation"}</option>
            <option value="on">On: log request and response bodies</option>
            <option value="off">Off</option>
          </Select>
        </div>
      </div>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={zeroRetention} onChange={(e) => setZeroRetention(e.target.checked)} />
        Zero retention (never keep content, whatever any other level says)
      </label>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={save.error} />
      <Button type="submit" disabled={save.isPending}>
        Save policy
      </Button>
    </form>
  );
}

/** ScopePolicy edits the policy of a service account or a team, or of the organisation when both are absent. */
export function ScopePolicy({ teamId, accountId }: { teamId?: string; accountId?: string }) {
  const q = useScopePolicy(teamId, accountId);
  if (q.error) return <ErrorNotice error={q.error} />;
  if (!q.data) return <p>Loading…</p>;
  return <PolicyForm {...(teamId === undefined ? {} : { teamId })} {...(accountId === undefined ? {} : { accountId })} policy={q.data} />;
}
