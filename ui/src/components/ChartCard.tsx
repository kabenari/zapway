import type { UsageStats } from "@/api/analytics";
import { type Bar, ColumnChart } from "@/components/BarChart";
import { formatCount, formatMs, formatUsd } from "@/lib/format";

/** ChartCard is a chart over time with the range's totals, as the API reports them, underneath. */
export function ChartCard({ label, bars, totals, extra }: { label: string; bars: Bar[]; totals: UsageStats; extra?: [string, string] }) {
  const usual = [
    ["Cost", formatUsd(totals.cost_nanousd)],
    ["Requests", formatCount(totals.requests)],
    ["Errors", formatCount(totals.errors)],
    ["Tokens", formatCount(totals.input_tokens + totals.output_tokens)],
    ["p95 latency", formatMs(totals.latency_p95_ms)],
  ];
  // The charted metric is added when the usual five do not include it.
  const names = usual.map(([name]) => (name === "p95 latency" ? "p95 latency" : `Total ${name?.toLowerCase()}`));
  const items = usual.map(([, value], i) => [names[i] as string, value as string]);
  if (extra && !names.includes(extra[0]) && extra[0] !== "Total p95 latency") items.push(extra);
  return (
    <div className="card space-y-3">
      <ColumnChart label={label} bars={bars} />
      <ul aria-label={`Totals under ${label}`} className="flex flex-wrap gap-x-6 gap-y-1 border-t border-line pt-3 text-sm">
        {items.map(([name, value]) => (
          <li key={name}>
            <span className="text-muted">{name}</span> <strong>{value}</strong>
          </li>
        ))}
      </ul>
    </div>
  );
}
