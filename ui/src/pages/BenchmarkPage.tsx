import { useMutation } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useState } from "react";
import {
  type BenchmarkDetail,
  cancelBenchmark,
  deleteBenchmark,
  exportBenchmark,
  useBenchmark,
  useBenchmarkWrite,
} from "@/api/benchmarkQueries";
import { useApi, useMe } from "@/api/queries";
import { BenchmarkStatus } from "@/components/BenchmarkStatus";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { PageHeader } from "@/components/PageHeader";
import { Button } from "@/components/ui/button";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { saveBlob } from "@/lib/saveBlob";

const PAGE = 10;
const money = (n: number) => `$${n.toFixed(6)}`;
const percent = (n: number | null) => (n === null ? "not scored" : `${Math.round(n * 100)}%`);

const reasons: Record<string, string> = {
  cost_cap: "it reached its cost cap",
  budget: "the key's budget ran out",
  rate_limited: "the key's rate limit did not lift",
  interrupted: "the gateway stopped in the middle of a call, which is not sent again",
  canceled: "it was canceled",
  all_calls_failed: "every call failed",
};

const scorers: Record<string, string> = { exact: "exact match", rules: "simple rules", judge: "AI judge" };

function Summary({ run }: { run: BenchmarkDetail }) {
  const { report, settings } = run;
  return (
    <>
      <div className="rounded-xl border border-line p-4">
        <p className="text-lg font-semibold">{report.verdict === "no clear winner" ? "No clear winner" : report.verdict}</p>
        <p className="text-sm text-muted">
          Compared on {report.compared_rows} rows that every model finished. Total {money(report.cost_usd + report.judge_cost_usd)} of a{" "}
          {money(run.cost_cap_usd)} cap
          {report.judge_cost_usd > 0 && `, ${money(report.judge_cost_usd)} of it for the judge`}.
          {report.unconfirmed_usd > 0 && ` Up to ${money(report.unconfirmed_usd)} more may have been spent by calls whose usage was lost.`}
        </p>
        <p className="text-sm text-muted">
          Dataset {run.dataset_name} version {run.dataset_version}. Scored by {scorers[run.scorer] ?? run.scorer}
          {settings.judge_model ? ` (${settings.judge_model})` : ""}. At most {settings.max_output_tokens} output tokens per answer.
          {settings.criteria ? ` Criteria: ${settings.criteria}` : ""}
          {settings.ignore_case ? " Capital letters ignored." : ""}
          {settings.rules?.map((r) => ` Rule: ${r.type}${r.value ? ` "${r.value}"` : ""}.`)}
        </p>
      </div>
      <Table aria-label="Models compared">
        <THead>
          <TR>
            <TH>Model</TH>
            <TH>Quality</TH>
            <TH>Cost</TH>
            <TH>Latency (average / p95)</TH>
            <TH>Tokens in / out</TH>
            <TH>Errors</TH>
          </TR>
        </THead>
        <TBody>
          {report.models.map((m) => (
            <TR key={m.model}>
              <TD className="font-mono text-xs">
                {m.model}
                {m.current && <span className="font-sans text-muted"> (current)</span>}
              </TD>
              <TD>{percent(m.quality)}</TD>
              <TD>{money(m.cost_usd)}</TD>
              <TD>
                {m.latency_avg_ms} / {m.latency_p95_ms} ms
              </TD>
              <TD>
                {m.prompt_tokens} / {m.completion_tokens}
              </TD>
              <TD>
                {m.errors} of {m.answered + m.errors}
                {m.interrupted > 0 && `, ${m.interrupted} interrupted`}
              </TD>
            </TR>
          ))}
        </TBody>
      </Table>
    </>
  );
}

const lines: Record<string, string> = {
  smart: "Smart routing",
  default: "Default model only",
  random_at_same_cost: "Random picks at the same cost",
};

/** SmartLines sets smart routing beside the default and beside random picks. */
function SmartLines({ smart }: { smart: NonNullable<BenchmarkDetail["report"]["smart"]> }) {
  return (
    <section aria-label="Smart routing" className="space-y-2">
      <h2 className="text-lg font-semibold">Smart routing</h2>
      <p className="text-sm">
        {smart.verdict === "no clear winner" ? "No clear winner." : `${smart.verdict.charAt(0).toUpperCase()}${smart.verdict.slice(1)}.`}{" "}
        Compared on {smart.compared_rows} rows.
      </p>
      <Table aria-label="Smart routing compared">
        <THead>
          <TR>
            <TH>Choice</TH>
            <TH>Quality</TH>
            <TH>Cost</TH>
            <TH>Latency (average)</TH>
          </TR>
        </THead>
        <TBody>
          {smart.lines.map((l) => {
            const missing = l.name === "random_at_same_cost" && !smart.random_reachable;
            return (
              <TR key={l.name}>
                <TD>{lines[l.name] ?? l.name}</TD>
                <TD>{missing ? "no random mix costs that much" : percent(l.quality)}</TD>
                <TD>{missing ? "-" : money(l.cost_usd)}</TD>
                <TD>{missing ? "-" : `${l.latency_avg_ms} ms`}</TD>
              </TR>
            );
          })}
        </TBody>
      </Table>
    </section>
  );
}

function Rows({ run }: { run: BenchmarkDetail }) {
  const [page, setPage] = useState(0);
  const rows = run.report.rows;
  const pages = Math.max(1, Math.ceil(rows.length / PAGE));
  return (
    <section aria-label="Answers" className="space-y-3">
      <h2 className="text-lg font-semibold">Answers row by row</h2>
      {rows.slice(page * PAGE, (page + 1) * PAGE).map((row, k) => (
        <article key={page * PAGE + k} className="space-y-2 rounded-xl border border-line p-3 text-sm">
          <h3 className="text-xs text-muted">Row {page * PAGE + k + 1}</h3>
          <p className="whitespace-pre-wrap break-words">{row.prompt}</p>
          {row.expected !== "" && <p className="whitespace-pre-wrap break-words text-muted">Expected: {row.expected}</p>}
          <div className="grid gap-2 md:grid-cols-2">
            {row.cells.map((c, m) => (
              <div key={m} className="min-w-0 rounded-lg bg-soft p-2">
                <p className="font-mono text-xs text-muted">{run.models[m]}</p>
                <p className="max-h-48 overflow-auto whitespace-pre-wrap break-words">{c.status === "done" ? c.answer : c.error_code || c.status}</p>
                <p className="text-xs text-muted">
                  {c.score === null ? "not scored" : `score ${Math.round(c.score * 100)}%`}
                  {c.status === "done" && `, ${money(c.cost_usd)}, ${c.latency_ms} ms`}
                  {c.status === "done" && c.error_code !== "" && `, ${c.error_code}`}
                </p>
              </div>
            ))}
          </div>
        </article>
      ))}
      {pages > 1 && (
        <div className="flex items-center gap-3">
          <Button variant="outline" size="sm" disabled={page === 0} onClick={() => setPage(page - 1)}>
            Previous
          </Button>
          <span className="text-sm text-muted">
            Page {page + 1} of {pages}
          </span>
          <Button variant="outline" size="sm" disabled={page === pages - 1} onClick={() => setPage(page + 1)}>
            Next
          </Button>
        </div>
      )}
    </section>
  );
}

/** BenchmarkPage is one run's report. Its address is the link to share. */
export function BenchmarkPage() {
  const { benchmarkId } = useParams({ strict: false }) as { benchmarkId: string };
  const api = useApi();
  const me = useMe().data;
  const navigate = useNavigate();
  const run = useBenchmark(benchmarkId);
  const cancel = useBenchmarkWrite(cancelBenchmark);
  const remove = useBenchmarkWrite(deleteBenchmark);
  const download = useMutation({ mutationFn: async () => saveBlob(await exportBenchmark(api, benchmarkId), `${benchmarkId}.csv`) });
  const [asking, setAsking] = useState(false);
  const [copied, setCopied] = useState(false);
  const data = run.data;
  const mine = me?.role === "admin" || data?.created_by === me?.id;
  const running = data?.status === "queued" || data?.status === "running";

  return (
    <section className="space-y-4">
      <PageHeader
        title={data ? `Benchmark of ${data.dataset_name}` : "Benchmark"}
        purpose={
          <Link className="link" to="/benchmarks">
            All benchmarks
          </Link>
        }
        action={
          data && (
            <div className="flex flex-wrap gap-2">
              <Button
                variant="outline"
                onClick={() => void navigator.clipboard?.writeText(window.location.href).then(() => setCopied(true))}
              >
                {copied ? "Link copied" : "Copy link"}
              </Button>
              <Button variant="outline" disabled={download.isPending} onClick={() => download.mutate()}>
                Export CSV
              </Button>
              {mine && running && (
                <Button variant="outline" disabled={cancel.isPending} onClick={() => cancel.mutate(benchmarkId)}>
                  Cancel run
                </Button>
              )}
              {mine && !running && (
                <Button variant="outline" onClick={() => setAsking(true)}>
                  Delete
                </Button>
              )}
            </div>
          )
        }
      />
      <ErrorNotice error={run.error ?? cancel.error ?? remove.error ?? download.error} />
      {data && (
        <>
          <p className="flex flex-wrap items-center gap-2 text-sm" role="status">
            <BenchmarkStatus status={data.status} />
            <span>
              {data.calls_done} of {data.calls_total} calls done
              {data.stop_reason !== "" && data.status !== "done" && `. Stopped because ${reasons[data.stop_reason] ?? data.stop_reason}`}.
            </span>
          </p>
          <Summary run={data} />
          {data.report.smart && <SmartLines smart={data.report.smart} />}
          <Rows run={data} />
        </>
      )}
      <ConfirmDialog
        open={asking}
        title="Delete this benchmark?"
        description="The report and its answers are removed. This cannot be undone."
        onCancel={() => setAsking(false)}
        onConfirm={() => {
          setAsking(false);
          remove.mutate(benchmarkId, { onSuccess: () => void navigate({ to: "/benchmarks" }) });
        }}
      />
    </section>
  );
}
