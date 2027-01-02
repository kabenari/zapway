import { useQuery } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { useLimitPolicies } from "@/api/policies";
import { unwrap, useApi, useMe } from "@/api/queries";
import {
  type RequestTypeAccuracy,
  type RequestTypeModel,
  type RequestTypes,
  type RequestTypesInput,
  type SummaryGroup,
  useAccuracy,
  useDecisionModels,
  useLabelEstimate,
  useRequestTypes,
  useRequestTypeSummary,
  useSaveRequestTypes,
  useTryRequestType,
} from "@/api/requestTypes";
import { useModelSlugs } from "@/api/wi24Queries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { PageHeader } from "@/components/PageHeader";
import { RouteByType, TableTargets } from "@/components/RouteByType";
import { RoutingAnimation } from "@/components/RoutingAnimation";
import { Step } from "@/components/SidePanel";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input, Select, Textarea } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const usd = (n: number) => `${n < 0 ? "-" : ""}$${Math.abs(n) >= 1 ? Math.abs(n).toFixed(2) : Number(Math.abs(n).toPrecision(2))}`;
const percent = (n: number) => `${Math.round(n * 100)}%`;
const providerOf = (model: string) => model.split("/")[0] ?? "";

export function SmartRoutingPage() {
  const settings = useRequestTypes();
  const admin = useMe().data?.role === "admin";
  const save = useSaveRequestTypes();
  const [editing, setEditing] = useState(false);
  const s = settings.data;

  return (
    <div className="space-y-6">
      <PageHeader title="Smart routing" purpose="Send easy requests to cheaper models and hard ones to stronger models." />
      <RoutingAnimation />
      <ErrorNotice error={settings.error ?? save.error} />
      {s && (
        <>
          <section className="card flex flex-wrap items-center justify-between gap-3">
            <div className="space-y-1">
              <h2 className="font-semibold">
                {s.enabled ? "Watching your request types" : "See what kind of requests you send"}{" "}
                {s.enabled && <Badge>On</Badge>}
              </h2>
              <p className="text-sm text-muted">Watch only. Nothing about your calls changes.</p>
            </div>
            {admin && (
              <div className="flex gap-2">
                {s.enabled && (
                  <Button variant="outline" disabled={save.isPending} onClick={() => save.mutate({ enabled: false })}>
                    Switch off
                  </Button>
                )}
                {!editing && (
                  <Button onClick={() => setEditing(true)}>{s.configured ? "Change setup" : "See my request types"}</Button>
                )}
              </div>
            )}
          </section>
          {admin && editing && <Setup saved={s} onDone={() => setEditing(false)} />}
          <p className="text-sm text-muted">
            Local rules keep back requests with things like email addresses, card numbers and keys. They miss names, addresses
            and other personal details written in ordinary words. Check how long the provider of the decision model keeps the
            text you send.
          </p>
          {admin && s.configured && (
            <>
              <TryBox />
              <AccuracyCheck />
            </>
          )}
          {s.configured && <Results />}
          <RouteByType saved={s} />
        </>
      )}
    </div>
  );
}

function useAllKeys() {
  const api = useApi();
  return useQuery({
    queryKey: ["keys", "all"],
    queryFn: async () => unwrap(await api.GET("/keys", { params: { query: { limit: 1000 } } })).data,
  });
}

function Checks({ legend, items, chosen, onChange }: { legend: string; items: { id: string; name: string }[]; chosen: string[]; onChange: (ids: string[]) => void }) {
  return (
    <fieldset className="space-y-1">
      <legend className="text-sm font-medium">{legend}</legend>
      {items.length === 0 && <p className="text-sm text-muted">None yet.</p>}
      <div className="flex max-h-40 flex-wrap gap-x-4 gap-y-1 overflow-y-auto">
        {items.map((i) => (
          <label key={i.id} className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              checked={chosen.includes(i.id)}
              onChange={(e) => onChange(e.target.checked ? [...chosen, i.id] : chosen.filter((x) => x !== i.id))}
            />
            {i.name}
          </label>
        ))}
      </div>
    </fieldset>
  );
}

function ModelPick({ id, label, value, models, none, onChange }: { id: string; label: string; value: string; models: RequestTypeModel[]; none: string; onChange: (v: string) => void }) {
  const m = models.find((x) => x.model === value);
  return (
    <div className="space-y-1">
      <Label htmlFor={id}>{label}</Label>
      <Select id={id} value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">{none}</option>
        {models.map((x) => (
          <option key={x.model} value={x.model}>
            {x.model}
          </option>
        ))}
      </Select>
      {m && (
        <p className="text-sm text-muted">
          {usd(m.input_usd_per_mtok)} in and {usd(m.output_usd_per_mtok)} out per million tokens. Request text is sent to{" "}
          {m.provider_name}.
        </p>
      )}
    </div>
  );
}

function Setup({ saved, onDone }: { saved: RequestTypes; onDone: () => void }) {
  const models = useDecisionModels().data ?? [];
  const keys = useAllKeys().data ?? [];
  const policies = useLimitPolicies().data ?? [];
  const slugs = useModelSlugs().data ?? [];
  const save = useSaveRequestTypes();
  const [model, setModel] = useState(saved.model);
  const [backup, setBackup] = useState(saved.backup);
  const [keyIds, setKeyIds] = useState(saved.key_ids);
  const [policyIds, setPolicyIds] = useState(saved.policy_ids);
  const [share, setShare] = useState(String(saved.share));
  const [compare, setCompare] = useState<Record<string, string>>(saved.compare);
  const [cap, setCap] = useState(String(saved.daily_cap_usd));
  const [payKey, setPayKey] = useState(saved.pay_key_id);
  const [confirming, setConfirming] = useState(false);

  const n = Number(share);
  const ready = model !== "" && payKey !== "" && n >= 1 && n <= 100 && Number(cap) > 0;
  const chosen = keyIds.length + policyIds.length > 0;
  const estimate = useLabelEstimate(
    model && chosen && n >= 1 && n <= 100 ? { model, share: n, key_id: keyIds, policy_id: policyIds } : null,
  );
  const receivers = [...new Set([model, backup].filter(Boolean).map(providerOf))].sort();
  const receiverNames = receivers.map((slug) => models.find((m) => m.provider === slug)?.provider_name ?? slug).join(" and ");

  const body = (enabled: boolean): RequestTypesInput => ({
    enabled,
    model,
    backup,
    pay_key_id: payKey,
    share: n,
    key_ids: keyIds,
    policy_ids: policyIds,
    daily_cap_usd: Number(cap),
    answers: saved.answers,
    compare,
    ...(enabled ? { confirm_receiver: receivers } : {}),
  });
  const submit = (enabled: boolean) => {
    setConfirming(false);
    save.mutate(body(enabled), { onSuccess: onDone });
  };
  const sameReceivers = saved.enabled && [...saved.receivers].sort().join() === receivers.join();

  return (
    <form
      aria-label="Set up request types"
      className="card space-y-5"
      onSubmit={(e: FormEvent) => {
        e.preventDefault();
        if (sameReceivers) submit(true);
        else setConfirming(true);
      }}
    >
      <Step n={1} title="Choose the decision model">
        <ModelPick id="rt-model" label="Decision model" value={model} models={models} none="Choose a model" onChange={setModel} />
        <ModelPick id="rt-backup" label="Backup (optional)" value={backup} models={models} none="No backup" onChange={setBackup} />
        {models.length === 0 && (
          <p className="text-sm text-muted">No model can decide yet. Add a model with a price from a provider that answers decisions.</p>
        )}
      </Step>
      <Step n={2} title="Choose what to watch">
        <Checks legend="Keys" items={keys} chosen={keyIds} onChange={setKeyIds} />
        <Checks legend="Limit policies" items={policies} chosen={policyIds} onChange={setPolicyIds} />
        <div className="space-y-1">
          <Label htmlFor="rt-share">Share of requests to label (%)</Label>
          <Input id="rt-share" type="number" min={1} max={100} className="w-28" value={share} onChange={(e) => setShare(e.target.value)} />
        </div>
        <fieldset className="space-y-2">
          <legend className="text-sm font-medium">Estimate a saving against (optional)</legend>
          <p className="text-sm text-muted">For each level, a cheaper model you could have used.</p>
          {saved.answers.difficulty.map((d) => (
            <div key={d.value} className="space-y-1">
              <Label htmlFor={`rt-compare-${d.value}`}>Cheaper model for {d.value} requests</Label>
              <Select
                id={`rt-compare-${d.value}`}
                value={compare[d.value] ?? ""}
                onChange={(e) => setCompare({ ...compare, [d.value]: e.target.value })}
              >
                <option value="">None</option>
                {slugs.map((slug) => (
                  <option key={slug} value={slug}>
                    {slug}
                  </option>
                ))}
              </Select>
            </div>
          ))}
        </fieldset>
      </Step>
      <Step n={3} title="Set the limit and switch on">
        <p className="text-sm">
          Estimated labelling cost a day:{" "}
          <strong>{estimate.data?.daily_usd != null ? `about ${usd(estimate.data.daily_usd)}` : "not known yet"}</strong>
        </p>
        <div className="space-y-1">
          <Label htmlFor="rt-cap">Daily cap (USD)</Label>
          <Input id="rt-cap" type="number" min={0} step="any" className="w-32" value={cap} onChange={(e) => setCap(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="rt-pay">Key that pays for labels</Label>
          <Select id="rt-pay" value={payKey} onChange={(e) => setPayKey(e.target.value)}>
            <option value="">Choose a key</option>
            {keys.map((k) => (
              <option key={k.id} value={k.id}>
                {k.name}
              </option>
            ))}
          </Select>
        </div>
        <ErrorNotice error={save.error ?? estimate.error} />
        <div className="flex flex-wrap gap-2">
          <Button type="submit" disabled={!ready || !chosen || save.isPending}>
            {saved.enabled ? "Save" : "Switch on"}
          </Button>
          {!saved.enabled && (
            <Button variant="outline" disabled={!ready || save.isPending} onClick={() => submit(false)}>
              Save and try first
            </Button>
          )}
          <Button variant="ghost" onClick={onDone}>
            Cancel
          </Button>
        </div>
      </Step>
      <ConfirmDialog
        open={confirming}
        title={`Send request text to ${receiverNames}?`}
        description={`Text from the chosen keys' requests will be sent to ${receiverNames} to be labelled. Your calls do not change.`}
        confirmLabel="Switch on"
        variant="default"
        onConfirm={() => submit(true)}
        onCancel={() => setConfirming(false)}
      />
    </form>
  );
}

function TryBox() {
  const run = useTryRequestType();
  const [text, setText] = useState("");
  const r = run.data;
  return (
    <form
      aria-label="Try it"
      className="card space-y-2"
      onSubmit={(e) => {
        e.preventDefault();
        run.mutate(text);
      }}
    >
      <h2 className="font-semibold">Try it</h2>
      <p className="text-sm text-muted">This makes one small paid call. Your text is not stored.</p>
      <Textarea aria-label="A request to label" rows={3} value={text} onChange={(e) => setText(e.target.value)} />
      <Button type="submit" disabled={!text.trim() || run.isPending}>
        Label it
      </Button>
      <ErrorNotice error={run.error} />
      {r && !r.private && <TableTargets kind={r.kind} difficulty={r.difficulty} />}
      {r &&
        (r.private ? (
          <p role="status" className="text-sm">
            This looks private, so nothing was sent.
          </p>
        ) : (
          <p role="status" className="text-sm">
            Difficulty <strong>{r.difficulty}</strong> ({percent(r.difficulty_confidence)} sure), kind <strong>{r.kind}</strong> (
            {percent(r.kind_confidence)} sure). Cost {usd(r.cost_usd)}, took {r.ms} ms.
            {r.compare_model && ` You compare ${r.difficulty} requests with ${r.compare_model}.`}
          </p>
        ))}
    </form>
  );
}

/** ownRows reads "difficulty, kind, text" lines. */
function ownRows(input: string) {
  return input
    .split("\n")
    .filter((l) => l.trim())
    .map((line) => {
      const [difficulty = "", kind = "", ...text] = line.split(",");
      return { difficulty: difficulty.trim(), kind: kind.trim(), text: text.join(",").trim() };
    });
}

function Scores({ title, scores }: { title: string; scores: RequestTypeAccuracy["kinds"] }) {
  return (
    <Table aria-label={title}>
      <THead>
        <TR>
          <TH>{title}</TH>
          <TH>Right</TH>
        </TR>
      </THead>
      <TBody>
        {scores
          .filter((s) => s.total > 0)
          .map((s) => (
            <TR key={s.value}>
              <TD>{s.value}</TD>
              <TD>
                {s.right} of {s.total}
              </TD>
            </TR>
          ))}
      </TBody>
    </Table>
  );
}

function AccuracyCheck() {
  const run = useAccuracy();
  const [own, setOwn] = useState("");
  const r = run.data;
  return (
    <section className="card space-y-2">
      <h2 className="font-semibold">Check the accuracy</h2>
      <p className="text-sm text-muted">
        Labels made-up examples and counts how many the model gets right. Each example is a small paid call.
      </p>
      <Label htmlFor="rt-rows">Your own examples (optional), one per line: difficulty, kind, text</Label>
      <Textarea id="rt-rows" rows={2} value={own} onChange={(e) => setOwn(e.target.value)} />
      <Button variant="outline" disabled={run.isPending} onClick={() => run.mutate(ownRows(own))}>
        {run.isPending ? "Checking" : "Run the check"}
      </Button>
      <ErrorNotice error={run.error} />
      {r && (
        <div className="space-y-2">
          <p role="status" className="text-sm">
            Ran {r.run} of {r.rows} examples. Cost {usd(r.cost_usd)}.
            {r.unanswered > 0 && ` ${r.unanswered} got no answer.`}
            {r.private_skipped > 0 && ` ${r.private_skipped} looked private and were not sent.`}
            {r.stopped_early && " Stopped early: time ran out."}
            {r.capped && " Stopped early: today's cap is reached."}
          </p>
          <Scores title="Difficulty" scores={r.difficulty} />
          <Scores title="Kind" scores={r.kinds} />
        </div>
      )}
    </section>
  );
}

const groups: { value: SummaryGroup; label: string }[] = [
  { value: "key", label: "Key" },
  { value: "team", label: "Team" },
  { value: "service_account", label: "Agent" },
];

const counts = (c: Record<string, number>) =>
  Object.entries(c)
    .sort((a, b) => b[1] - a[1])
    .map(([k, v]) => `${k} ${v}`)
    .join(", ");

function Results() {
  const [group, setGroup] = useState<SummaryGroup>("key");
  const q = useRequestTypeSummary(group, true);
  const d = q.data;
  return (
    <section aria-label="Your request types" className="space-y-3">
      <h2 className="font-semibold">Your request types, last 7 days</h2>
      <ErrorNotice error={q.error} />
      {d && d.labelled === 0 && <p className="text-sm text-muted">No labelled requests yet.</p>}
      {d && d.labelled > 0 && (
        <>
          <div className="space-y-1">
            <Label htmlFor="rt-group">Group by</Label>
            <Select id="rt-group" className="w-40" value={group} onChange={(e) => setGroup(e.target.value as SummaryGroup)}>
              {groups.map((g) => (
                <option key={g.value} value={g.value}>
                  {g.label}
                </option>
              ))}
            </Select>
          </div>
          <Table aria-label="Request types">
            <THead>
              <TR>
                <TH>Name</TH>
                <TH>Labelled</TH>
                <TH>Difficulty</TH>
                <TH>Kind</TH>
              </TR>
            </THead>
            <TBody>
              {d.groups.map((g) => (
                <TR key={g.id}>
                  <TD>{g.name || "None"}</TD>
                  <TD>{g.labelled}</TD>
                  <TD>{counts(g.difficulty)}</TD>
                  <TD>{counts(g.kinds)}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
          <Table aria-label="Models that served them">
            <THead>
              <TR>
                <TH>Model that served</TH>
                <TH>Requests</TH>
              </TR>
            </THead>
            <TBody>
              {d.models.map((m) => (
                <TR key={m.model}>
                  <TD>{m.model}</TD>
                  <TD>{m.labelled}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
          {d.estimate && (
            <div className="card space-y-1">
              <h3 className="text-sm font-semibold">
                Estimate: {d.estimate.saved_usd >= 0 ? `${usd(d.estimate.saved_usd)} saved` : `${usd(-d.estimate.saved_usd)} lost`}
              </h3>
              <p className="text-sm text-muted">
                For {d.estimate.counted} labelled requests at least {percent(d.estimate.min_confidence)} sure of their difficulty:
                what they cost, less the same tokens at your cheaper model's price, never below zero each, then less the cost of
                all labels. Only labelled requests are counted. The quality of the cheaper model's answers was not measured.
              </p>
            </div>
          )}
        </>
      )}
      {d && (
        <p className="text-sm text-muted">
          Labelled {d.labelled}, kept private {d.private}, failed {d.failed}. Skipped since the gateway started: {d.dropped}{" "}
          because it was busy, {d.capped} because of the daily cap. Labels cost {usd(d.label_cost_usd)} and took {d.label_ms} ms
          on average, after the reply.
          {d.labelled > 0 &&
            ` Average sureness: ${percent(d.difficulty_confidence)} difficulty, ${percent(d.kind_confidence)} kind.`}
        </p>
      )}
    </section>
  );
}
