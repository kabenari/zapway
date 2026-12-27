import { useState } from "react";
import { type UsageReport, useBudgetStatus, useUsage } from "@/api/analytics";
import { BarList } from "@/components/BarChart";
import { ErrorNotice } from "@/components/ErrorNotice";
import { formatCount, formatMs, formatPercent, formatUsd } from "@/lib/format";
import { PageHeader } from "@/components/PageHeader";
import { Link } from "@tanstack/react-router";
import { SetupGuide } from "@/components/SetupGuide";
import { CreateKeyDialog } from "@/pages/KeysPage";

function Tile({ label, value }: { label: string; value: string }) {
  return (
    <div className="card">
      <dt className="text-sm text-muted">{label}</dt>
      <dd className="text-2xl font-semibold">{value}</dd>
    </div>
  );
}

function Top({ title, report }: { title: string; report: UsageReport | undefined }) {
  const bars = (report?.groups ?? []).map((g) => ({
    label: g.dimensions[0]?.label ?? "",
    value: g.stats.cost_nanousd,
    text: `${formatUsd(g.stats.cost_nanousd)} · ${formatCount(g.stats.requests)} req`,
  }));
  return (
    <section className="space-y-2 card">
      <h2 className="font-medium">{title}</h2>
      {report && bars.length === 0 ? (
        <p className="text-sm text-muted">
          No usage yet.{" "}
          <Link to="/playground" className="link">
            Send a request
          </Link>
        </p>
      ) : (
        <BarList label={title} bars={bars} />
      )}
    </section>
  );
}

function Budgets() {
  const q = useBudgetStatus();
  return (
    <section className="space-y-2 card">
      <h2 className="font-medium">Budget burn</h2>
      <ErrorNotice error={q.error} />
      {q.data?.length === 0 && (
        <p className="text-sm text-muted">
          No budgets are set.{" "}
          <Link to="/policies" className="link">
            Set one in a policy
          </Link>
        </p>
      )}
      {q.data?.map((b) => (
        <div key={`${b.scope_type}-${b.scope_id}-${b.period}`} className="text-sm">
          <div className="flex justify-between">
            <span>
              {b.label} ({b.period})
            </span>
            <span className="tabular-nums">
              {formatUsd(b.spent_nanousd)} of {formatUsd(b.limit_nanousd)} · {formatPercent(b.spent_nanousd, b.limit_nanousd)}
            </span>
          </div>
          <meter
            className="w-full"
            aria-label={`${b.label} ${b.period} budget`}
            min={0}
            max={Math.max(1, b.limit_nanousd)}
            high={b.limit_nanousd * 0.8}
            value={b.spent_nanousd}
          />
        </div>
      ))}
    </section>
  );
}

/** OverviewPage shows spend, traffic, the top spenders and budget burn. Days and months are UTC. */
export function OverviewPage() {
  const [starts] = useState(() => {
    const now = new Date();
    return {
      day: new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate())).toISOString(),
      month: new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1)).toISOString(),
    };
  });
  const today = useUsage({ from: starts.day });
  const month = useUsage({ from: starts.month });
  const models = useUsage({ from: starts.month, group_by: "model", limit: 5 });
  const teams = useUsage({ from: starts.month, group_by: "team", limit: 5 });
  const keys = useUsage({ from: starts.month, group_by: "key", limit: 5 });
  const t = month.data?.totals;
  return (
    <div className="space-y-4">
      <PageHeader title="Overview" purpose="What the gateway is spending and serving." action={<CreateKeyDialog />} />
      <SetupGuide />
      <ErrorNotice error={today.error ?? month.error ?? models.error ?? teams.error ?? keys.error} />
      <dl className="grid grid-cols-2 gap-3 md:grid-cols-5">
        <Tile label="Spend today" value={today.data ? formatUsd(today.data.totals.cost_nanousd) : "…"} />
        <Tile label="Spend this month" value={t ? formatUsd(t.cost_nanousd) : "…"} />
        <Tile label="Requests this month" value={t ? formatCount(t.requests) : "…"} />
        <Tile label="Error rate this month" value={t ? formatPercent(t.errors, t.requests) : "…"} />
        <Tile label="p95 latency this month" value={t ? formatMs(t.latency_p95_ms) : "…"} />
      </dl>
      <p className="text-xs text-muted">Days and months are UTC.</p>
      <div className="grid gap-3 lg:grid-cols-2">
        <Top title="Top models" report={models.data} />
        <Top title="Top teams" report={teams.data} />
        <Top title="Top keys" report={keys.data} />
        <Budgets />
      </div>
    </div>
  );
}
