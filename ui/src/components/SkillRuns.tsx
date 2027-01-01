import { type FormEvent, useState } from "react";
import { usePlaygroundKeys, usePlaygroundSlugs } from "@/api/playground";
import { unfinished, useCancelRun, useDeleteRun, useSkillRun, useSkillRuns, useStartRun, type SkillRun } from "@/api/skillRunQueries";
import { ComparisonForm } from "@/components/ComparisonForm";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/fields";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const why: Record<string, string> = {
  max_steps: "reached its step limit",
  max_tokens: "reached its token limit",
  max_seconds: "reached its time limit",
  cost_cap: "the next call could pass its cost limit",
  budget: "the key's budget is spent",
  interrupted: "the gateway stopped during it; nothing was sent again",
  not_approved: "the skill is not approved",
  key_inactive: "the key is disabled or expired",
};

const tone = (r: SkillRun) => (r.status === "done" ? "green" : unfinished(r) || r.status === "cancelled" ? "gray" : "red");

const money = (usd: number) => `$${usd.toFixed(usd > 0 && usd < 0.01 ? 6 : 2)}`;

function RunForm({ skillId, version, onStarted }: { skillId: string; version: number; onStarted: (id: string) => void }) {
  const keys = usePlaygroundKeys();
  const slugs = usePlaygroundSlugs();
  const start = useStartRun();
  const [f, setF] = useState({ key_id: "", model: "", input: "", cost: "0.50", steps: "8", fresh: false });
  const set = (patch: Partial<typeof f>) => setF({ ...f, ...patch });
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    start.mutate(
      {
        skill_id: skillId,
        version,
        key_id: f.key_id,
        model: f.model,
        input: f.input,
        max_cost_usd: Number(f.cost),
        max_steps: Number(f.steps),
        fresh: f.fresh,
      },
      { onSuccess: (r) => onStarted(r.id) },
    );
  };
  return (
    <form noValidate onSubmit={submit} aria-label="Run skill" className="space-y-2">
      <p className="text-sm text-muted">
        Runs in the background with the tools the skill lists. The key pays, within its budget and limits.
      </p>
      <div className="flex flex-wrap gap-3">
        <label className="flex flex-col gap-1 text-sm">
          Paid by key
          <Select value={f.key_id} onChange={(e) => set({ key_id: e.target.value })}>
            <option value="">Choose</option>
            {(keys.data ?? []).map((k) => (
              <option key={k.id} value={k.id}>
                {k.name}
              </option>
            ))}
          </Select>
        </label>
        <label className="flex flex-col gap-1 text-sm">
          Run on model
          <Select value={f.model} onChange={(e) => set({ model: e.target.value })}>
            <option value="">Choose</option>
            {(slugs.data ?? []).map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </Select>
        </label>
        <label className="flex w-28 flex-col gap-1 text-sm">
          Cost limit ($)
          <Input type="number" min="0" step="0.01" value={f.cost} onChange={(e) => set({ cost: e.target.value })} />
        </label>
        <label className="flex w-24 flex-col gap-1 text-sm">
          Step limit
          <Input type="number" min="1" max="20" value={f.steps} onChange={(e) => set({ steps: e.target.value })} />
        </label>
      </div>
      <label className="flex flex-col gap-1 text-sm">
        What to work on
        <textarea className={textarea} rows={3} value={f.input} onChange={(e) => set({ input: e.target.value })} />
      </label>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={f.fresh} onChange={(e) => set({ fresh: e.target.checked })} />
        Ask the model again even if nothing changed
      </label>
      <Button type="submit" disabled={f.key_id === "" || f.model === "" || f.input === "" || start.isPending}>
        Run skill
      </Button>
      <ErrorNotice error={start.error} />
    </form>
  );
}

function RunView({ id, onDeleted }: { id: string; onDeleted: () => void }) {
  const run = useSkillRun(id);
  const cancel = useCancelRun();
  const remove = useDeleteRun();
  if (!run.data) return <ErrorNotice error={run.error} />;
  const { run: r, output, steps } = run.data;
  return (
    <section aria-label="Run" className="space-y-2 rounded-lg border border-line p-3">
      <p className="text-sm" role="status">
        <Badge tone={tone(r)}>{r.status}</Badge> {why[r.stop_reason] ?? r.stop_reason}
        {r.cached && " Same answer as an earlier run: nothing changed, nothing was paid."} Cost {money(r.cost_usd)},{" "}
        {r.prompt_tokens + r.completion_tokens} tokens.
      </p>
      <ol aria-label="Steps" className="space-y-1 text-sm">
        {steps.map((s) => (
          <li key={s.seq}>
            <details>
              <summary>
                {s.seq}. {s.kind === "model" ? "Model" : "Tool"} <code>{s.name}</code>: {s.status}
              </summary>
              <pre className="overflow-auto break-all whitespace-pre-wrap text-xs text-muted">
                {[s.arguments, s.result, s.text].filter((x) => x !== "").join("\n")}
              </pre>
            </details>
          </li>
        ))}
      </ol>
      {output !== "" && (
        <pre aria-label="Result" className="overflow-auto text-sm whitespace-pre-wrap">
          {output}
        </pre>
      )}
      {unfinished(r) ? (
        <Button type="button" variant="outline" size="sm" disabled={cancel.isPending} onClick={() => cancel.mutate(r.id)}>
          Cancel run
        </Button>
      ) : (
        <Button type="button" variant="outline" size="sm" disabled={remove.isPending} onClick={() => remove.mutate(r.id, { onSuccess: onDeleted })}>
          Delete run
        </Button>
      )}
      <ErrorNotice error={cancel.error ?? remove.error} />
    </section>
  );
}

/** SkillRuns runs a skill version and shows the skill's history. */
export function SkillRuns({ skillId, version, comparison }: { skillId: string; version: number; comparison: boolean }) {
  const runs = useSkillRuns(skillId);
  const [open, setOpen] = useState("");
  return (
    <div className="space-y-3">
      <h3 className="font-semibold">Run</h3>
      {comparison ? (
        <ComparisonForm skillId={skillId} version={version} onStarted={setOpen} />
      ) : (
        <RunForm skillId={skillId} version={version} onStarted={setOpen} />
      )}
      {open !== "" && <RunView id={open} onDeleted={() => setOpen("")} />}
      <ErrorNotice error={runs.error} />
      {runs.data && runs.data.length > 0 && (
        <Table aria-label="Run history">
          <THead>
            <TR>
              <TH>Started</TH>
              <TH>Version</TH>
              <TH>Model</TH>
              <TH>Tools used</TH>
              <TH>Cost</TH>
              <TH>Result</TH>
            </TR>
          </THead>
          <TBody>
            {runs.data.map((r) => (
              <TR key={r.id}>
                <TD>
                  <button type="button" className="link" onClick={() => setOpen(r.id)}>
                    {new Date(r.created_at).toLocaleString()}
                  </button>
                </TD>
                <TD>{r.version}</TD>
                <TD className="font-mono">{r.model}</TD>
                <TD>{r.tools_used.join(", ") || "none"}</TD>
                <TD>{money(r.cost_usd)}</TD>
                <TD>
                  <Badge tone={tone(r)}>{r.status}</Badge> {why[r.stop_reason] ?? r.stop_reason}
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
    </div>
  );
}
