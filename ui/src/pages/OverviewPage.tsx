import { useMemo, useState } from "react";
import { type UsageReport, type UsageStats, useBudgetStatus, useUsage } from "@/api/analytics";
import { BarList } from "@/components/BarChart";
import { ErrorNotice } from "@/components/ErrorNotice";
import { formatCount, formatMs, formatPercent, formatUsd } from "@/lib/format";
import { PageHeader } from "@/components/PageHeader";
import { Link } from "@tanstack/react-router";
import { SetupGuide } from "@/components/SetupGuide";
import { CreateKeyDialog } from "@/pages/KeysPage";
import { ChartCard } from "@/components/ChartCard";
import { LiveMap } from "@/components/LiveMap";
import { Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { pointLabel, type Range, RANGES, rangeStart } from "@/lib/range";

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
            low={b.limit_nanousd * 0.8}
            high={b.limit_nanousd * 0.99}
            optimum={0}
            value={b.spent_nanousd}
          />
        </div>
      ))}
    </section>
  );
}

/** OverviewPage shows live traffic, spend, the top spenders and budget burn. Days and months are UTC. */
export function OverviewPage() {
  const [range, setRange] = useState<Range>("month");
  const from = useMemo(() => rangeStart(range), [range]);
  const [day] = useState(() => {
    const now = new Date();
    return new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate())).toISOString();
  });
  const today = useUsage({ from: day });
  const period = useUsage({ from, interval: range === "24h" ? "hour" : "day" });
  const models = useUsage({ from, group_by: "model", limit: 5 });
  const teams = useUsage({ from, group_by: "team", limit: 5 });
  const keys = useUsage({ from, group_by: "key", limit: 5 });
  const t = period.data?.totals;
  const when = range === "month" ? "this month" : `in the ${RANGES[range].toLowerCase()}`;
  const points = (value: (s: UsageStats) => number, text: (n: number) => string) =>
    (period.data?.series ?? []).map((p) => ({ label: pointLabel(p.time, range), value: value(p.stats), text: text(value(p.stats)) }));
  return (
    <div className="space-y-4">
      <PageHeader title="Overview" purpose="What the gateway is spending and serving." action={<CreateKeyDialog />} />
      <SetupGuide />
      <LiveMap />
      <div className="card flex flex-wrap items-center gap-3">
        <Label htmlFor="o-range">Time range</Label>
        <Select id="o-range" className="w-auto" value={range} onChange={(e) => setRange(e.target.value as Range)}>
          {Object.entries(RANGES).map(([id, text]) => (
            <option key={id} value={id}>
              {text}
            </option>
          ))}
        </Select>
        <p className="text-xs text-muted">Days and months are UTC.</p>
      </div>
      <ErrorNotice error={today.error ?? period.error ?? models.error ?? teams.error ?? keys.error} />
      <dl className="grid grid-cols-2 gap-3 md:grid-cols-5">
        <Tile label="Spend today" value={today.data ? formatUsd(today.data.totals.cost_nanousd) : "…"} />
        <Tile label={`Spend ${when}`} value={t ? formatUsd(t.cost_nanousd) : "…"} />
        <Tile label={`Requests ${when}`} value={t ? formatCount(t.requests) : "…"} />
        <Tile label={`Error rate ${when}`} value={t ? formatPercent(t.errors, t.requests) : "…"} />
        <Tile label={`p95 latency ${when}`} value={t ? formatMs(t.latency_p95_ms) : "…"} />
      </dl>
      {period.data && (
        <div className="grid gap-3 lg:grid-cols-2">
          <ChartCard label="Spend over time (UTC)" bars={points((s) => s.cost_nanousd, formatUsd)} totals={period.data.totals} />
          <ChartCard label="Requests over time (UTC)" bars={points((s) => s.requests, formatCount)} totals={period.data.totals} />
        </div>
      )}
      <div className="grid gap-3 lg:grid-cols-2">
        <Top title="Top models" report={models.data} />
        <Top title="Top teams" report={teams.data} />
        <Top title="Top keys" report={keys.data} />
        <Budgets />
      </div>
    </div>
  );
}
