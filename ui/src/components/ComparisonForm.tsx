import { type FormEvent, useState } from "react";
import { useEstimate, type BenchmarkRequest } from "@/api/benchmarkQueries";
import { useDatasets } from "@/api/datasetQueries";
import { usePlaygroundKeys, usePlaygroundSlugs } from "@/api/playground";
import { useStartRun } from "@/api/skillRunQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";

const money = (usd: number) => `$${usd.toFixed(usd > 0 && usd < 0.01 ? 6 : 2)}`;

const empty = { key_id: "", dataset_id: "", current: "", other: "", model: "", scorer: "exact", judge: "", cap: "1.00" };

/** ComparisonForm runs a skill that compares models: the cost is shown before it can start. */
export function ComparisonForm({ skillId, version, onStarted }: { skillId: string; version: number; onStarted: (id: string) => void }) {
  const keys = usePlaygroundKeys();
  const slugs = usePlaygroundSlugs();
  const datasets = useDatasets();
  const estimate = useEstimate();
  const start = useStartRun();
  const [f, setF] = useState(empty);
  const set = (patch: Partial<typeof empty>) => {
    setF({ ...f, ...patch });
    estimate.reset();
  };
  const comparison = (): BenchmarkRequest => ({
    dataset_id: f.dataset_id,
    key_id: f.key_id,
    models: [f.current, f.other],
    scorer: f.scorer as BenchmarkRequest["scorer"],
    ...(f.scorer === "judge" ? { judge_model: f.judge } : {}),
    cost_cap_usd: Number(f.cap),
  });
  const ready = f.key_id !== "" && f.dataset_id !== "" && f.current !== "" && f.other !== "" && f.model !== "" && (f.scorer !== "judge" || f.judge !== "");
  // The run's limit leaves a quarter over the benchmark's for the explanation.
  const runLimit = () => Math.ceil((Number(f.cap) * 400) / 3) / 100;
  const input = () => {
    // The key is the run's own.
    return JSON.stringify({ ...comparison(), key_id: undefined });
  };
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    start.mutate(
      { skill_id: skillId, version, key_id: f.key_id, model: f.model, input: input(), max_cost_usd: runLimit() },
      { onSuccess: (r) => onStarted(r.id) },
    );
  };
  const models = (label: string, value: string, field: keyof typeof empty) => (
    <label className="flex flex-col gap-1 text-sm">
      {label}
      <Select value={value} onChange={(e) => set({ [field]: e.target.value })}>
        <option value="">Choose</option>
        {(slugs.data ?? []).map((s) => (
          <option key={s} value={s}>
            {s}
          </option>
        ))}
      </Select>
    </label>
  );
  return (
    <form noValidate onSubmit={submit} aria-label="Compare models" className="space-y-2">
      <p className="text-sm text-muted">Runs a benchmark on your samples, then explains the report. No model is changed.</p>
      <div className="flex flex-wrap gap-3">
        <label className="flex flex-col gap-1 text-sm">
          Samples (dataset)
          <Select value={f.dataset_id} onChange={(e) => set({ dataset_id: e.target.value })}>
            <option value="">Choose</option>
            {(datasets.data ?? []).map((d) => (
              <option key={d.id} value={d.id}>
                {d.name}
              </option>
            ))}
          </Select>
        </label>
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
        {models("Current model", f.current, "current")}
        {models("Compare with", f.other, "other")}
        <label className="flex flex-col gap-1 text-sm">
          Scored by
          <Select value={f.scorer} onChange={(e) => set({ scorer: e.target.value })}>
            <option value="exact">Exact match</option>
            <option value="judge">A judge model</option>
          </Select>
        </label>
        {f.scorer === "judge" && models("Judge model", f.judge, "judge")}
        {models("Explained by", f.model, "model")}
        <label className="flex w-40 flex-col gap-1 text-sm">
          Benchmark cost limit ($)
          <Input type="number" min="0" step="0.01" value={f.cap} onChange={(e) => set({ cap: e.target.value })} />
        </label>
      </div>
      {estimate.data && (
        <p className="text-sm" role="status">
          {estimate.data.calls} calls over {estimate.data.rows} samples: likely {money(estimate.data.likely_usd)}, at most{" "}
          {money(estimate.data.worst_usd)}, plus the explanation.
        </p>
      )}
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="outline" disabled={!ready || estimate.isPending} onClick={() => estimate.mutate(comparison())}>
          Show estimated cost
        </Button>
        <Button type="submit" disabled={!ready || !estimate.data || start.isPending}>
          Run comparison
        </Button>
      </div>
      <ErrorNotice error={estimate.error ?? start.error} />
      {ready && (
        <details className="text-sm">
          <summary>Run this on a schedule, or when a model is retiring</summary>
          <p className="text-muted">
            Attach this skill on the key&apos;s page with this as what it works on, and a cost limit per run of at least {money(runLimit())}.
          </p>
          <code className="break-all">{input()}</code>
        </details>
      )}
    </form>
  );
}
