import { useEffect, useState } from "react";
import { LIVE_LIMIT, useLiveRequests } from "@/api/analytics";
import { useKeys } from "@/api/queries";
import { ErrorNotice } from "@/components/ErrorNotice";

const WINDOW_MS = 5 * 60_000;
const MOVING_MS = 60_000;
const LATE_MS = 15_000;
const MAX_NODES = 5;
const ROW = 40;
const UNROUTED = "not sent on";

interface Node {
  name: string;
  total: number;
  failed: number;
  recent: boolean;
}

interface Route {
  key: string;
  provider: string;
  total: number;
  failed: number;
}

function useReducedMotion() {
  const query = "(prefers-reduced-motion: reduce)";
  const [reduced, setReduced] = useState(() => window.matchMedia?.(query).matches ?? false);
  useEffect(() => {
    const m = window.matchMedia?.(query);
    if (!m) return;
    const change = () => setReduced(m.matches);
    m.addEventListener("change", change);
    return () => m.removeEventListener("change", change);
  }, []);
  return reduced;
}

/** useClock is the time, ticking often enough to notice late data. */
function useClock() {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 2000);
    return () => clearInterval(id);
  }, []);
  return now;
}

/** top keeps the busiest nodes and folds the rest into one. */
function top(nodes: Map<string, Node>, rest: string) {
  const all = [...nodes.values()].sort((a, b) => b.total - a.total);
  const shown = all.length > MAX_NODES ? all.slice(0, MAX_NODES - 1) : all;
  const folded = all.slice(shown.length);
  const alias = new Map(shown.map((n) => [n.name, n.name]));
  if (folded.length > 0) {
    const other = `${folded.length} other ${rest}`;
    shown.push(
      folded.reduce<Node>(
        (o, n) => ({ name: other, total: o.total + n.total, failed: o.failed + n.failed, recent: o.recent || n.recent }),
        { name: other, total: 0, failed: 0, recent: false },
      ),
    );
    folded.forEach((n) => alias.set(n.name, other));
  }
  return { shown, alias };
}

function count(map: Map<string, Node>, name: string, failed: boolean, recent: boolean) {
  const n = map.get(name) ?? { name, total: 0, failed: 0, recent: false };
  map.set(name, { name, total: n.total + 1, failed: n.failed + (failed ? 1 : 0), recent: n.recent || recent });
}

const clip = (s: string) => (s.length > 14 ? `${s.slice(0, 13)}…` : s);
const plural = (n: number) => `${n} request${n === 1 ? "" : "s"}`;

/** LiveMap draws the last five minutes of requests, from keys through zapway to providers. */
export function LiveMap() {
  const q = useLiveRequests();
  const keys = useKeys();
  const reduced = useReducedMotion();
  const clock = useClock();
  const names = new Map(keys.data?.pages.flatMap((p) => p.data).map((k) => [k.id, k.name]));

  const late = q.dataUpdatedAt > 0 && (q.isError || clock - q.dataUpdatedAt > LATE_MS);
  const now = q.data ? q.data.now : 0;
  const rows = (q.data?.rows ?? []).filter((r) => now - Date.parse(r.time) <= WINDOW_MS);

  const keyNodes = new Map<string, Node>();
  const providerNodes = new Map<string, Node>();
  for (const r of rows) {
    const recent = !late && now - Date.parse(r.time) <= MOVING_MS;
    count(keyNodes, names.get(r.key_id) ?? r.key_id, r.status >= 400, recent);
    count(providerNodes, r.provider || UNROUTED, r.status >= 400, recent);
  }
  const left = top(keyNodes, "keys");
  const right = top(providerNodes, "providers");
  const routes = new Map<string, Route>();
  for (const r of rows) {
    const keyName = names.get(r.key_id) ?? r.key_id;
    const key = left.alias.get(keyName) ?? keyName;
    const provider = right.alias.get(r.provider || UNROUTED) ?? UNROUTED;
    const id = JSON.stringify([key, provider]);
    const route = routes.get(id) ?? { key, provider, total: 0, failed: 0 };
    routes.set(id, { ...route, total: route.total + 1, failed: route.failed + (r.status >= 400 ? 1 : 0) });
  }

  const height = Math.max(3, left.shown.length, right.shown.length) * ROW;
  const y = (i: number, n: number) => (height / n) * (i + 0.5);
  const mid = height / 2;

  const edge = (node: Node, i: number, n: number, side: "key" | "provider") => {
    const path =
      side === "key"
        ? `M102,${y(i, n)} C128,${y(i, n)} 128,${mid} 150,${mid}`
        : `M210,${mid} C232,${mid} 232,${y(i, n)} 258,${y(i, n)}`;
    const bad = node.failed === node.total;
    return (
      <g key={`${side}-${node.name}`}>
        <path d={path} fill="none" className={bad ? "stroke-danger" : "stroke-accent"} strokeWidth={Math.min(5, 1 + Math.log2(node.total))} opacity="0.55" />
        {node.recent && !reduced && (
          <circle r="3.5" data-testid="dot" className={bad ? "fill-danger" : "fill-accent"}>
            <animateMotion dur="1.8s" begin={side === "key" ? "0s" : "0.9s"} repeatCount="indefinite" path={path} />
          </circle>
        )}
      </g>
    );
  };
  const box = (node: Node, i: number, n: number, x: number) => (
    <g key={node.name}>
      <title>{`${node.name}: ${plural(node.total)}${node.failed ? `, ${node.failed} failed` : ""}`}</title>
      <rect x={x} y={y(i, n) - 17} width="100" height="34" rx="8" className="fill-page stroke-line-strong" />
      <text x={x + 50} y={y(i, n) - 2} textAnchor="middle" className="fill-ink text-[11px]">
        {clip(node.name)}
      </text>
      <text x={x + 50} y={y(i, n) + 11} textAnchor="middle" className={`text-[9px] ${node.failed ? "fill-danger" : "fill-muted"}`}>
        {plural(node.total)}
        {node.failed ? `, ${node.failed} failed` : ""}
      </text>
    </g>
  );

  return (
    <section aria-label="Live traffic" className="card space-y-2">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 className="font-medium">Live traffic</h2>
        <p className="text-xs text-muted">
          Requests made with a key in the last 5 minutes
          {(q.data?.rows.length ?? 0) >= LIVE_LIMIT ? `, newest ${LIVE_LIMIT} only` : ""}.
        </p>
      </div>
      <ErrorNotice error={q.error} />
      {late && (
        <p role="status" className="rounded-lg bg-warning-soft px-3 py-2 text-sm text-warning">
          Data is late: last updated {new Date(q.dataUpdatedAt).toLocaleTimeString()}.
        </p>
      )}
      {q.isPending && <p className="text-sm text-muted">Loading…</p>}
      {q.data && rows.length === 0 && <p className="py-6 text-center text-sm text-muted">No requests in the last 5 minutes.</p>}
      {rows.length > 0 && (
        <>
          <svg viewBox={`0 0 360 ${height}`} aria-hidden="true" className="mx-auto w-full max-w-xl">
            {left.shown.map((n, i) => edge(n, i, left.shown.length, "key"))}
            {right.shown.map((n, i) => edge(n, i, right.shown.length, "provider"))}
            {left.shown.map((n, i) => box(n, i, left.shown.length, 2))}
            {right.shown.map((n, i) => box(n, i, right.shown.length, 258))}
            <rect x="150" y={mid - 18} width="60" height="36" rx="8" className="fill-primary" />
            <text x="180" y={mid + 4} textAnchor="middle" className="fill-primary-ink text-[12px] font-semibold">
              zapway
            </text>
          </svg>
          <details className="text-sm">
            <summary className="cursor-pointer text-muted">Show as a table</summary>
            <table aria-label="Live traffic by route" className="mt-2 w-full text-left">
              <thead>
                <tr>
                  <th>Key</th>
                  <th>Provider</th>
                  <th>Requests</th>
                  <th>Failed</th>
                </tr>
              </thead>
              <tbody>
                {[...routes.values()].map((r) => (
                  <tr key={`${r.key} ${r.provider}`}>
                    <td className="break-all">{r.key}</td>
                    <td>{r.provider}</td>
                    <td>{r.total}</td>
                    <td>{r.failed}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </details>
        </>
      )}
    </section>
  );
}
