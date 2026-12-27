import { Link } from "@tanstack/react-router";
import { type FormEvent, useMemo, useState } from "react";
import { csvHref, type UsageParams, type UsageStats, useUsage } from "@/api/analytics";
import { BarList, ColumnChart } from "@/components/BarChart";
import { ErrorNotice } from "@/components/ErrorNotice";
import { RecentRequests } from "@/components/RecentRequests";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { formatCount, formatMs, formatUsd } from "@/lib/format";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";

const METRICS = {
  cost: { name: "Cost", value: (s: UsageStats) => s.cost_nanousd, text: formatUsd },
  requests: { name: "Requests", value: (s: UsageStats) => s.requests, text: formatCount },
  tokens: { name: "Tokens", value: (s: UsageStats) => s.input_tokens + s.output_tokens, text: formatCount },
  latency: { name: "p95 latency", value: (s: UsageStats) => s.latency_p95_ms ?? 0, text: formatMs },
  errors: { name: "Errors", value: (s: UsageStats) => s.errors, text: formatCount },
  input: { name: "Input tokens", value: (s: UsageStats) => s.input_tokens, text: formatCount },
  output: { name: "Output tokens", value: (s: UsageStats) => s.output_tokens, text: formatCount },
  cached: { name: "Cached tokens", value: (s: UsageStats) => s.cached_tokens, text: formatCount },
  rejections: { name: "Limit rejections", value: (s: UsageStats) => s.limit_rejections, text: formatCount },
};
type Metric = keyof typeof METRICS;

const DIMENSIONS = ["model", "provider", "team", "key", "user", "status", "tag", "service_account"] as const;
type Dimension = (typeof DIMENSIONS)[number];
/** The dimensions that still split one key's usage. */
const KEY_DIMENSIONS: readonly Dimension[] = ["model", "provider", "status", "tag"];

const RANGES = { "24h": "Last 24 hours", "7d": "Last 7 days", "30d": "Last 30 days", month: "Month to date" };
type Range = keyof typeof RANGES;

const HOUR = 3_600_000;

function rangeStart(range: Range): string {
  const now = new Date();
  if (range === "month") return new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1)).toISOString();
  const hours = { "24h": 24, "7d": 24 * 7, "30d": 24 * 30 }[range];
  return new Date(now.getTime() - hours * HOUR).toISOString();
}

interface Filter {
  dim: Dimension;
  value: string;
  text: string;
}

/** AnalyticsPage is the organisation's usage explorer. */
export function AnalyticsPage() {
  return (
    <section className="space-y-4">
      <UsageExplorer />
    </section>
  );
}

/**
 * UsageExplorer shows a metric, grouped and filtered over a time range, and the
 * newest requests under the same filters. With keyId it covers that key only.
 */
export function UsageExplorer({ keyId }: { keyId?: string }) {
  const dimensions: readonly Dimension[] = keyId ? KEY_DIMENSIONS : DIMENSIONS;
  const [metric, setMetric] = useState<Metric>("cost");
  const [range, setRange] = useState<Range>("7d");
  const [group, setGroup] = useState<Dimension>("model");
  const [then, setThen] = useState<Dimension | "">("");
  const [tagKey, setTagKey] = useState("");
  const [filters, setFilters] = useState<Filter[]>([]);
  const [filterDim, setFilterDim] = useState<Dimension>("model");
  const [filterValue, setFilterValue] = useState("");
  const from = useMemo(() => rangeStart(range), [range]);

  const dims = [group, ...(then && then !== group ? [then] : [])];
  const byTag = dims.includes("tag");
  // Grouping by tag needs a key: wait until one is chosen.
  const ready = !byTag || tagKey !== "";
  const params: UsageParams = {
    from,
    interval: range === "24h" ? "hour" : "day",
    ...(ready ? { group_by: dims.join(","), ...(byTag ? { tag_key: tagKey } : {}) } : {}),
    ...(filters.length ? { filter: filters.map((f) => `${f.dim}:${f.value}`) } : {}),
  };
  const q = useUsage(params, keyId);
  const report = q.data;
  const m = METRICS[metric];
  const groups = ready ? (report?.groups ?? []) : [];
  // The server orders by cost; the chart and table follow the chosen metric.
  const rows = [...groups].sort((a, b) => m.value(b.stats) - m.value(a.stats));
  const name = (g: (typeof rows)[number]) => g.dimensions.map((d) => d.label).join(" · ");
  const points = (report?.series ?? []).map((p) => ({
    label: p.time.slice(0, range === "24h" ? 16 : 10).replace("T", " "),
    value: m.value(p.stats),
    text: m.text(m.value(p.stats)),
  }));

  const addFilter = (f: Filter) => {
    setFilters((all) => {
      // The API takes one tag filter; a new one replaces it.
      const kept = all.filter((x) => !(x.dim === f.dim && (f.dim === "tag" || x.value === f.value)));
      return [...kept, f];
    });
  };
  const submitFilter = (ev: FormEvent) => {
    ev.preventDefault();
    const value = filterValue.trim();
    if (value === "" || (filterDim === "tag" && !value.includes("="))) return;
    addFilter({ dim: filterDim, value, text: `${filterDim}: ${value}` });
    setFilterValue("");
  };

  return (
    <>
      <div className="flex items-center justify-between">
        {keyId ? (
          <h2 className="text-lg font-semibold">Activity</h2>
        ) : (
          <PageHeader title="Analytics" purpose="Usage and cost over time: group it, filter it and export it." />
        )}
        {ready && !keyId && (
          <a className="link text-sm" href={csvHref(params)} download>
            Export CSV
          </a>
        )}
      </div>

      <div className="flex flex-wrap items-end gap-3">
        <div>
          <Label htmlFor="a-metric">Metric</Label>
          <Select id="a-metric" value={metric} onChange={(e) => setMetric(e.target.value as Metric)}>
            {Object.entries(METRICS).map(([id, v]) => (
              <option key={id} value={id}>
                {v.name}
              </option>
            ))}
          </Select>
        </div>
        <div>
          <Label htmlFor="a-group">Group by</Label>
          <Select id="a-group" value={group} onChange={(e) => setGroup(e.target.value as Dimension)}>
            {dimensions.map((d) => (
              <option key={d}>{d}</option>
            ))}
          </Select>
        </div>
        <div>
          <Label htmlFor="a-then">Then by</Label>
          <Select id="a-then" value={then} onChange={(e) => setThen(e.target.value as Dimension | "")}>
            <option value="">nothing</option>
            {dimensions.filter((d) => d !== group).map((d) => (
              <option key={d}>{d}</option>
            ))}
          </Select>
        </div>
        {byTag && (
          <div>
            <Label htmlFor="a-tag">Tag key</Label>
            <Select id="a-tag" value={tagKey} onChange={(e) => setTagKey(e.target.value)}>
              <option value="">choose…</option>
              {[...new Set([...(report?.tag_keys ?? []), ...(tagKey ? [tagKey] : [])])].map((k) => (
                <option key={k}>{k}</option>
              ))}
            </Select>
          </div>
        )}
        <div>
          <Label htmlFor="a-range">Time range</Label>
          <Select id="a-range" value={range} onChange={(e) => setRange(e.target.value as Range)}>
            {Object.entries(RANGES).map(([id, text]) => (
              <option key={id} value={id}>
                {text}
              </option>
            ))}
          </Select>
        </div>
      </div>

      <form className="flex flex-wrap items-end gap-3" onSubmit={submitFilter}>
        <div>
          <Label htmlFor="a-fdim">Filter</Label>
          <Select id="a-fdim" value={filterDim} onChange={(e) => setFilterDim(e.target.value as Dimension)}>
            {dimensions.map((d) => (
              <option key={d}>{d}</option>
            ))}
          </Select>
        </div>
        <div>
          <Label htmlFor="a-fvalue">Value</Label>
          <Input
            id="a-fvalue"
            value={filterValue}
            onChange={(e) => setFilterValue(e.target.value)}
            placeholder={filterDim === "tag" ? "env=prod" : filterDim === "model" ? "provider/model" : "value or id"}
          />
        </div>
        <Button type="submit" variant="outline">
          Add filter
        </Button>
        {filters.map((f) => (
          <Button
            key={`${f.dim}:${f.value}`}
            variant="outline"
            size="sm"
            aria-label={`Remove filter ${f.text}`}
            onClick={() => setFilters((all) => all.filter((x) => x !== f))}
          >
            {f.text} ×
          </Button>
        ))}
      </form>

      <ErrorNotice error={q.error} />
      {!ready && <p className="text-muted">Choose a tag key to group by.</p>}
      {report && (
        <>
          <p className="text-sm">
            Total {m.name.toLowerCase()}: <strong>{m.text(m.value(report.totals))}</strong>
          </p>
          <ColumnChart label={`${m.name} over time (UTC)`} bars={points} />
        </>
      )}
      {report && ready && rows.length === 0 && (
        <EmptyState
          title="No usage in this range"
          action={
            <Button asChild variant="outline">
              {keyId ? <Link to="/keys">Back to keys</Link> : <Link to="/playground">Send a request in the playground</Link>}
            </Button>
          }
        >
          Choose a longer time range, or send a request.
        </EmptyState>
      )}
      {rows.length > 0 && (
        <>
          <BarList
            label={`${m.name} by ${dims.join(" and ")}`}
            bars={rows.slice(0, 10).map((g) => ({ label: name(g), value: m.value(g.stats), text: m.text(m.value(g.stats)) }))}
          />
          <Table aria-label="Usage">
            <THead>
              <TR>
                {dims.map((d) => (
                  <TH key={d}>{d === "tag" ? `tag ${tagKey}` : d}</TH>
                ))}
                <TH>Requests</TH>
                <TH>Errors</TH>
                <TH>Input tokens</TH>
                <TH>Output tokens</TH>
                <TH>Cost</TH>
                <TH>p95 latency</TH>
                <TH>Cached tokens</TH>
                <TH>Limit rejections</TH>
                {!keyId && <TH>Drill down</TH>}
              </TR>
            </THead>
            <TBody>
              {rows.map((g) => (
                <TR key={JSON.stringify(g.dimensions)}>
                  {g.dimensions.map((d, i) => {
                    const dim = dims[i] ?? "model";
                    // Untagged and empty values cannot be filtered on.
                    const value = dim === "tag" && d.value !== "" ? `${tagKey}=${d.value}` : d.value;
                    return (
                      <TD key={d.name}>
                        {dim === "key" && d.value !== "" ? (
                          <Link className="link" to="/keys/$keyId" params={{ keyId: d.value }}>
                            {d.label}
                          </Link>
                        ) : value === "" ? (
                          d.label
                        ) : (
                          <button
                            type="button"
                            className="link"
                            aria-label={`Filter by ${dim} ${d.label}`}
                            onClick={() => addFilter({ dim, value, text: `${dim}: ${dim === "tag" ? value : d.label}` })}
                          >
                            {d.label}
                          </button>
                        )}
                      </TD>
                    );
                  })}
                  <TD>{formatCount(g.stats.requests)}</TD>
                  <TD>{formatCount(g.stats.errors)}</TD>
                  <TD>{formatCount(g.stats.input_tokens)}</TD>
                  <TD>{formatCount(g.stats.output_tokens)}</TD>
                  <TD>{formatUsd(g.stats.cost_nanousd)}</TD>
                  <TD>{formatMs(g.stats.latency_p95_ms)}</TD>
                  <TD>{formatCount(g.stats.cached_tokens)}</TD>
                  <TD>{formatCount(g.stats.limit_rejections)}</TD>
                  {!keyId && (
                    <TD>
                      {g.dimensions.map((d, i) => {
                        const dim = dims[i];
                        if (d.value === "" || (dim !== "team" && dim !== "model" && dim !== "provider")) return null;
                        return (
                          <button
                            key={d.name}
                            type="button"
                            className="link mr-2"
                            aria-label={`Keys of ${dim} ${d.label}`}
                            onClick={() => {
                              addFilter({ dim, value: d.value, text: `${dim}: ${d.label}` });
                              setGroup("key");
                              setThen("");
                            }}
                          >
                            Keys
                          </button>
                        );
                      })}
                    </TD>
                  )}
                </TR>
              ))}
            </TBody>
          </Table>
          {report?.truncated && <p className="text-sm text-muted">Showing the 100 costliest groups.</p>}
          {rows
            .filter((g) => (g.series?.length ?? 0) > 0)
            .slice(0, 5)
            .map((g) => (
              <ColumnChart
                key={JSON.stringify(g.dimensions)}
                label={`${m.name} over time: ${name(g)}`}
                bars={g.series.map((p) => ({
                  label: p.time.slice(0, range === "24h" ? 16 : 10).replace("T", " "),
                  value: m.value(p.stats),
                  text: m.text(m.value(p.stats)),
                }))}
              />
            ))}
        </>
      )}
      <RecentRequests keyId={keyId} params={{ from, ...(params.filter ? { filter: params.filter } : {}) }} />
    </>
  );
}
