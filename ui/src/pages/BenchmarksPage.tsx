import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { useState } from "react";
import { useBenchmarks } from "@/api/benchmarkQueries";
import { BenchmarkStatus } from "@/components/BenchmarkStatus";
import { EmptyState } from "@/components/EmptyState";
import { ErrorNotice } from "@/components/ErrorNotice";
import { useFilter } from "@/components/FilterBar";
import { NewBenchmark } from "@/components/NewBenchmark";
import { PageHeader } from "@/components/PageHeader";
import { SidePanel } from "@/components/SidePanel";
import { Button } from "@/components/ui/button";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

/** BenchmarksPage lists the runs and starts new ones. */
export function BenchmarksPage() {
  const runs = useBenchmarks();
  const navigate = useNavigate();
  const { models } = useSearch({ strict: false }) as { models?: string };
  const [adding, setAdding] = useState(models !== undefined);
  const filter = useFilter(runs.data ?? [], "benchmarks", (b) => `${b.dataset_name} ${b.models.join(" ")} ${b.status}`);

  return (
    <section className="space-y-4">
      <PageHeader
        title="Benchmarks"
        purpose="Compare the model you use with up to three others on a dataset. It only reports: no model, key or config is changed."
        action={
          <Button type="button" onClick={() => setAdding(true)}>
            New benchmark
          </Button>
        }
      />
      <SidePanel wide open={adding} onOpenChange={setAdding} title="New benchmark">
        <NewBenchmark
          suggested={models ? models.split(",").slice(0, 4) : []}
          onDone={(id) => void navigate({ to: "/benchmarks/$benchmarkId", params: { benchmarkId: id } })}
        />
      </SidePanel>
      <ErrorNotice error={runs.error} />
      {runs.data?.length === 0 && (
        <EmptyState
          title="No benchmarks yet"
          action={
            <Button variant="outline" onClick={() => setAdding(true)}>
              Run your first benchmark
            </Button>
          }
        >
          You need a <Link className="link" to="/datasets">dataset</Link> and priced models.
        </EmptyState>
      )}
      {filter.bar}
      {runs.data && runs.data.length > 0 && (
        <Table aria-label="Benchmarks">
          <THead>
            <TR>
              <TH>Dataset</TH>
              <TH>Models</TH>
              <TH>Status</TH>
              <TH>Started</TH>
            </TR>
          </THead>
          <TBody>
            {filter.shown.map((b) => (
              <TR key={b.id}>
                <TD>
                  <Link className="link" to="/benchmarks/$benchmarkId" params={{ benchmarkId: b.id }}>
                    {b.dataset_name} v{b.dataset_version}
                  </Link>
                </TD>
                <TD className="font-mono text-xs">{b.models.join(", ")}</TD>
                <TD>
                  <BenchmarkStatus status={b.status} />
                </TD>
                <TD>{new Date(b.created_at).toLocaleString()}</TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
    </section>
  );
}
