import { Link, useParams } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import {
  type KeyLimitsView,
  type PolicyRequest,
  useAskPolicy,
  useDecideRequest,
  useKey,
  useKeyLimits,
  useKeyRequests,
} from "@/api/policies";
import { useMe } from "@/api/queries";
import { useKeyGuardrails } from "@/api/guardrailQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { KeySettings } from "@/components/KeySettings";
import { KeySkills } from "@/components/KeySkills";
import { KeyProtection } from "@/components/Protection";
import { KeySources } from "@/components/KeySources";
import { PolicySelect } from "@/components/PolicySelect";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { UsageExplorer } from "@/pages/AnalyticsPage";
import { PageHeader } from "@/components/PageHeader";

const rate = (v: number | null) => (v === null ? "not set" : v === 0 ? "no limit" : String(v));
const when = (iso: string | null) => (iso ? new Date(iso).toLocaleString() : "never");

function Limits({ v }: { v: KeyLimitsView }) {
  const facts = [
    ["Policy", v.policy ? `${v.policy.name} (${v.budget_mode === "shared" ? "shared budget" : "budget per key"})` : "none: the key has its own limits"],
    ["Owner", v.owner],
    ["Routing config", v.config?.name ?? "none"],
    ["Expires", when(v.expires_at)],
    ["Allowed models", v.allowed_models.join(", ") || "not set"],
    ["Denied models", v.denied_models.join(", ") || "none"],
    ["Requests per minute", rate(v.rpm)],
    ["Tokens per minute", rate(v.tpm)],
    ["Request logging", v.request_logging === true ? "on" : v.request_logging === false ? "off" : "inherited"],
  ];
  return (
    <>
      <dl aria-label="Limits" className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1 text-sm">
        {facts.map(([name, value]) => (
          <div key={name} className="contents">
            <dt className="text-muted">{name}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
      {v.budgets.length === 0 ? (
        <p className="text-sm text-muted">{v.unlimited_budget ? "No budget." : "No budget of its own."}</p>
      ) : (
        <Table aria-label="Budgets">
          <THead>
            <TR>
              <TH>Budget</TH>
              <TH>Period</TH>
              <TH>Limit</TH>
              <TH>Used</TH>
              <TH>Left</TH>
              <TH>Resets</TH>
            </TR>
          </THead>
          <TBody>
            {v.budgets.map((b) => (
              <TR key={`${b.source}-${b.name}-${b.period}`}>
                <TD>{b.source === "key" ? "This key" : `Shared: ${b.name}`}</TD>
                <TD>{b.period}</TD>
                <TD>${b.limit_usd}</TD>
                <TD>${b.spent_usd.toFixed(4)}</TD>
                <TD>${b.left_usd.toFixed(4)}</TD>
                <TD>{b.period === "total" ? "never" : b.reset_at ? when(b.reset_at) : "starts with the next request"}</TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
    </>
  );
}

function Ask({ keyId }: { keyId: string }) {
  const ask = useAskPolicy(keyId);
  const [policyId, setPolicyId] = useState("");
  const [reason, setReason] = useState("");
  const [problem, setProblem] = useState<string>();
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    if (policyId === "") return setProblem("Pick a policy.");
    if (reason.trim() === "") return setProblem("Say why you need it.");
    ask.mutate(
      { policy_id: policyId, reason: reason.trim() },
      {
        onSuccess: () => {
          setPolicyId("");
          setReason("");
        },
      },
    );
  };
  return (
    <form noValidate onSubmit={submit} aria-label="Ask for another policy" className="max-w-md space-y-3">
      <h2 className="font-semibold">Ask for another policy</h2>
      <PolicySelect id="ask-policy" value={policyId} onChange={setPolicyId} none="Choose a policy" />
      <div className="space-y-1">
        <Label htmlFor="ask-reason">Reason</Label>
        <Input id="ask-reason" maxLength={500} value={reason} onChange={(e) => setReason(e.target.value)} />
      </div>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={ask.error} />
      <Button type="submit" disabled={ask.isPending}>
        Send request
      </Button>
    </form>
  );
}

/** RequestList shows policy requests. me is set for an admin, who decides others'. */
export function RequestList({ requests, admin, me }: { requests: PolicyRequest[]; admin: boolean; me: string | undefined }) {
  const decide = useDecideRequest();
  return (
    <>
      <ErrorNotice error={decide.error} />
      <ul aria-label="Policy requests" className="space-y-2">
        {requests.map((r) => (
          <li key={r.id} className="flex flex-wrap items-center gap-2 text-sm">
            <span>
              {r.requester} asks for <strong>{r.policy_name}</strong> on{" "}
              <Link className="link" to="/keys/$keyId" params={{ keyId: r.key_id }}>
                {r.key_name}
              </Link>
              : {r.reason} ({r.status})
            </span>
            {admin && r.status === "pending" && r.requested_by !== me && (
              <>
                <Button size="sm" variant="outline" aria-label={`Approve ${r.key_name}`} disabled={decide.isPending} onClick={() => decide.mutate({ r, approve: true })}>
                  Approve
                </Button>
                <Button size="sm" variant="outline" aria-label={`Reject ${r.key_name}`} disabled={decide.isPending} onClick={() => decide.mutate({ r, approve: false })}>
                  Reject
                </Button>
              </>
            )}
          </li>
        ))}
      </ul>
    </>
  );
}

/** KeyGuardrails lists the guardrails that reach a key and where each is set. */
function KeyGuardrails({ keyId }: { keyId: string }) {
  const q = useKeyGuardrails(keyId);
  const from: Record<string, string> = { org: "the organisation", policy: "the policy", team: "the team" };
  return (
    <>
      <ErrorNotice error={q.error} />
      {(q.data?.length ?? 0) > 0 && (
        <div className="space-y-2">
          <h2 className="font-semibold">Guardrails</h2>
          <ul aria-label="Guardrails" className="space-y-1 text-sm">
            {q.data?.map((g) => (
              <li key={g.id} className="flex flex-wrap items-center gap-2">
                <span>{g.name}</span>
                <Badge tone={g.enabled ? "green" : "gray"}>{g.enabled ? "On" : "Off"}</Badge>
                <span className="text-muted">{g.scope === "key" ? "Set on this key" : `Set on ${from[g.scope]} ${g.source}`}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </>
  );
}

/** KeyPage is one key: its policy and budget, change requests and activity. */
export function KeyPage() {
  const { keyId } = useParams({ strict: false }) as { keyId: string };
  const me = useMe();
  const key = useKey(keyId);
  const limits = useKeyLimits(keyId);
  const requests = useKeyRequests(keyId);
  const admin = me.data?.role === "admin";
  return (
    <section className="space-y-4">
      <PageHeader
        title={key.data ? `Key ${key.data.name}` : "Key"}
        purpose="What this key may do, what it has spent, and its recent requests."
        action={admin && key.data ? <KeySettings k={key.data} /> : undefined}
      />
      <ErrorNotice error={key.error ?? limits.error ?? requests.error} />
      {limits.data && <Limits v={limits.data} />}
      <KeyGuardrails keyId={keyId} />
      {(requests.data?.length ?? 0) > 0 && <RequestList requests={requests.data ?? []} admin={admin} me={me.data?.id} />}
      {me.data && !admin && <Ask keyId={keyId} />}
      {key.data && me.data && <KeyProtection keyId={keyId} admin={admin} />}
      {key.data && me.data && <KeySources keyId={keyId} admin={admin} />}
      {key.data && me.data && <KeySkills keyId={keyId} admin={admin} />}
      {key.data && <UsageExplorer keyId={keyId} />}
    </section>
  );
}
