import { type FormEvent, useState } from "react";
import {
  type BenchmarkRequest,
  type BenchmarkRule,
  createBenchmark,
  useBenchmarkWrite,
  useEstimate,
} from "@/api/benchmarkQueries";
import { useDatasets } from "@/api/datasetQueries";
import { usePlaygroundKeys, usePlaygroundSlugs } from "@/api/playground";
import { useConfigs } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/fields";
import { Step } from "@/components/SidePanel";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { smartConfigs } from "@/lib/smartConfig";

const dollars = (n: number) => `$${n.toFixed(n < 1 ? 4 : 2)}`;

function Pick({ label, value, options, onChange }: { label: string; value: string; options: string[]; onChange: (v: string) => void }) {
  return (
    <label className="flex flex-col gap-1 text-sm">
      {label}
      <Select value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">None</option>
        {options.map((s) => (
          <option key={s} value={s}>
            {s}
          </option>
        ))}
      </Select>
    </label>
  );
}

/**
 * NewBenchmark sets up a run. The cost is estimated first, and the run can only
 * start with a cost cap for what was estimated.
 */
export function NewBenchmark({ suggested, onDone }: { suggested: string[]; onDone: (id: string) => void }) {
  const datasets = useDatasets();
  const keys = usePlaygroundKeys();
  const slugs = usePlaygroundSlugs();
  const estimate = useEstimate();
  const create = useBenchmarkWrite(createBenchmark);
  const [dataset, setDataset] = useState("");
  const [key, setKey] = useState("");
  const [models, setModels] = useState<string[]>([0, 1, 2, 3].map((i) => suggested[i] ?? ""));
  const [maxOutput, setMaxOutput] = useState("512");
  const [scorer, setScorer] = useState<BenchmarkRequest["scorer"]>("exact");
  const [ignoreCase, setIgnoreCase] = useState(true);
  const [contains, setContains] = useState("");
  const [excludes, setExcludes] = useState("");
  const [isJson, setIsJson] = useState(false);
  const [judge, setJudge] = useState("");
  const [criteria, setCriteria] = useState("");
  const [cap, setCap] = useState("");
  const [estimated, setEstimated] = useState("");

  const configs = smartConfigs(useConfigs().data ?? []);
  const [smart, setSmart] = useState("");
  const options = slugs.data ?? [];
  const missing = slugs.data ? suggested.filter((s) => !slugs.data.includes(s)) : [];
  const rules: BenchmarkRule[] = [
    ...(contains ? [{ type: "contains" as const, value: contains }] : []),
    ...(excludes ? [{ type: "not_contains" as const, value: excludes }] : []),
    ...(isJson ? [{ type: "json" as const }] : []),
  ];
  const body: BenchmarkRequest = {
    dataset_id: dataset,
    key_id: key,
    models: smart ? [] : models.filter((m) => m !== "" && options.includes(m)),
    ...(smart ? { smart_config_id: smart } : {}),
    max_output_tokens: Number(maxOutput) || 0,
    scorer,
    ...(scorer === "exact" ? { ignore_case: ignoreCase } : {}),
    ...(scorer === "rules" ? { rules } : {}),
    ...(scorer === "judge" ? { judge_model: judge, criteria } : {}),
  };
  const signature = JSON.stringify(body);
  const fresh = estimate.data !== undefined && estimated === signature;

  const ask = (ev: FormEvent) => {
    ev.preventDefault();
    estimate.mutate(body, {
      onSuccess: (e) => {
        setEstimated(signature);
        setCap((Math.max(e.worst_usd, 0.01) * 1.05).toFixed(2));
      },
    });
  };

  return (
    <form noValidate onSubmit={ask} aria-label="New benchmark" className="space-y-4">
      <Step n={1} title="What to test">
        <label className="flex flex-col gap-1 text-sm">
          Dataset
          <Select value={dataset} onChange={(e) => setDataset(e.target.value)}>
            <option value="">Choose</option>
            {(datasets.data ?? []).map((d) => (
              <option key={d.id} value={d.id}>
                {d.name}
              </option>
            ))}
          </Select>
        </label>
        {configs.length > 0 && (
          <label className="flex flex-col gap-1 text-sm">
            Test a smart routing config (optional)
            <Select value={smart} onChange={(e) => setSmart(e.target.value)}>
              <option value="">No, choose models</option>
              {configs.map((c) => (
                <option key={c.id} value={c.id}>
                  {c.name}
                </option>
              ))}
            </Select>
          </label>
        )}
        {smart ? (
          <p className="text-sm text-muted">The first model of each of its targets is tested, and every row is also read by its decision model.</p>
        ) : (
          (["Current model", "Compare with", "And with", "And also with"] as const).map((label, i) => (
            <Pick key={label} label={label} value={models[i] ?? ""} options={options} onChange={(v) => setModels(models.map((m, j) => (j === i ? v : m)))} />
          ))
        )}
        {missing.length > 0 && <p className="text-sm text-warning">Not set up on this gateway, so left out: {missing.join(", ")}. Add it under Models to compare it.</p>}
      </Step>
      <Step n={2} title="Who pays and how to score">
        <label className="flex flex-col gap-1 text-sm">
          Paid by key
          <Select value={key} onChange={(e) => setKey(e.target.value)}>
            <option value="">Choose</option>
            {(keys.data ?? []).map((k) => (
              <option key={k.id} value={k.id}>
                {k.name}
              </option>
            ))}
          </Select>
        </label>
        <label className="flex flex-col gap-1 text-sm">
          Most output tokens per answer
          <Input type="number" min={1} max={16384} value={maxOutput} onChange={(e) => setMaxOutput(e.target.value)} />
        </label>
        <label className="flex flex-col gap-1 text-sm">
          Score by
          <Select value={scorer} onChange={(e) => setScorer(e.target.value as BenchmarkRequest["scorer"])}>
            <option value="exact">Exact match with the expected answer</option>
            <option value="rules">Simple rules</option>
            <option value="judge">An AI judge</option>
          </Select>
        </label>
        {scorer === "exact" && (
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={ignoreCase} onChange={(e) => setIgnoreCase(e.target.checked)} />
            Ignore capital letters
          </label>
        )}
        {scorer === "rules" && (
          <>
            <label className="flex flex-col gap-1 text-sm">
              Answer must contain
              <Input value={contains} onChange={(e) => setContains(e.target.value)} />
            </label>
            <label className="flex flex-col gap-1 text-sm">
              Answer must not contain
              <Input value={excludes} onChange={(e) => setExcludes(e.target.value)} />
            </label>
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={isJson} onChange={(e) => setIsJson(e.target.checked)} />
              Answer must be JSON
            </label>
          </>
        )}
        {scorer === "judge" && (
          <>
            <Pick label="Judge model" value={judge} options={options} onChange={setJudge} />
            <label className="flex flex-col gap-1 text-sm">
              What a good answer does (optional)
              <textarea className={textarea} rows={3} value={criteria} onChange={(e) => setCriteria(e.target.value)} />
            </label>
          </>
        )}
      </Step>
      <ErrorNotice error={estimate.error} />
      <Button type="submit" variant="outline" disabled={estimate.isPending || dataset === "" || key === "" || (!smart && body.models.length < 2)}>
        Estimate cost
      </Button>
      {fresh && (
        <Step n={3} title="Start">
          <p role="status" className="text-sm">
            {estimate.data.calls} calls on {estimate.data.rows} rows. Likely about {dollars(estimate.data.likely_usd)}, at most {dollars(estimate.data.worst_usd)}.
          </p>
          <label className="flex flex-col gap-1 text-sm">
            Stop at this cost (USD)
            <Input type="number" min={0} step="0.01" value={cap} onChange={(e) => setCap(e.target.value)} />
          </label>
          <ErrorNotice error={create.error} />
          <Button
            type="button"
            disabled={create.isPending || !(Number(cap) > 0)}
            onClick={() => create.mutate({ ...body, cost_cap_usd: Number(cap) }, { onSuccess: (b) => onDone(b.id) })}
          >
            Start benchmark
          </Button>
        </Step>
      )}
    </form>
  );
}
