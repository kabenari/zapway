import { type FormEvent, useState } from "react";
import { type LogEntry, type LogFilter, useLog, useLogs } from "@/api/logs";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { formatCount, formatMs, formatUsd } from "@/lib/format";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";
import { Link } from "@tanstack/react-router";

const none: LogFilter = { trace_id: "", model: "", outcome: "" };
const reasons = {
  "": "",
  budget_saver: "Saver model: the budget was nearly used",
  commitment: "Provider with committed money",
  room: "Room left under the limits",
  weights: "Weights only: no limit was known",
} as const;
const cost = (usd: number | null) => (usd === null ? "" : formatUsd(usd * 1e9));

/** pretty indents a JSON body; anything else (a stream, a cut body) is shown as it was stored. */
function pretty(body: string): string {
  try {
    return JSON.stringify(JSON.parse(body), null, 2);
  } catch {
    return body;
  }
}

function Body({ title, text }: { title: string; text: string }) {
  return (
    <section className="space-y-1">
      <h3 className="text-sm font-medium">{title}</h3>
      <pre
        aria-label={title}
        className="max-h-64 overflow-auto rounded-md bg-soft p-2 text-xs whitespace-pre-wrap break-all"
      >
        {pretty(text)}
      </pre>
    </section>
  );
}

function Detail({ traceId }: { traceId: string }) {
  const q = useLog(traceId);
  if (q.error) return <ErrorNotice error={q.error} />;
  if (!q.data) return <p>Loading…</p>;
  const d = q.data;
  const facts: [string, string][] = [
    ["Time", new Date(d.time).toLocaleString()],
    ["Model", d.model ? `${d.provider}/${d.model}` : "not routed"],
    ["Status", `${d.status} ${d.outcome}${d.error_kind ? ` (${d.error_kind})` : ""}`],
    ["Tokens in / out", `${formatCount(d.input_tokens)} / ${formatCount(d.output_tokens)}`],
    ["Cost", cost(d.cost_usd) || "unpriced"],
    ["Latency", formatMs(d.latency_ms)],
    ["Attempts / fallbacks", `${d.attempts} / ${d.fallbacks}`],
    ["Key", d.key_id || "none"],
  ];
  if (d.route_reason) facts.push(["Why this model", reasons[d.route_reason]]);
  return (
    <>
      <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-sm">
        {facts.map(([k, v]) => (
          <div key={k} className="flex gap-2">
            <dt className="text-muted">{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
      <Body title="Request" text={d.request} />
      <Body title="Response" text={d.response} />
    </>
  );
}

/** HowTo explains why there may be nothing to show. */
function HowTo() {
  return (
    <p className="text-sm text-muted">
      Request and response bodies are logged only when tracing is on. To turn it on for one key, open Keys, choose
      Settings and set Request logging to On. For the organisation or a team, set <code>{'{"tracing": true}'}</code> with
      the admin API at <code>/api/v1/org/policy</code> or <code>/api/v1/teams/{"{id}"}/policy</code>; that call replaces
      the whole policy. Zero retention at any level turns logging off.
    </p>
  );
}

/** LogsPage lists traced requests and opens one with its bodies. */
export function LogsPage() {
  const [draft, setDraft] = useState<LogFilter>(none);
  const [filter, setFilter] = useState<LogFilter>(none);
  const [open, setOpen] = useState<string>();
  const q = useLogs(filter);
  const rows: LogEntry[] = q.data?.pages.flatMap((p) => p.data) ?? [];
  const off = q.data?.pages[0]?.sink_configured === false;
  const filtered = Object.values(filter).some(Boolean);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setFilter({ trace_id: draft.trace_id.trim(), model: draft.model.trim(), outcome: draft.outcome });
    void q.refetch();
  };

  return (
    <section className="space-y-4">
      <PageHeader title="Logs" purpose="Requests whose bodies were kept, for debugging what was sent and returned." />
      <ErrorNotice error={q.error} />
      {off ? (
        <>
          <Alert>
            The request log is off: this gateway has no log database. Set GW_LOG_DATABASE_URL (or GW_DATABASE_URL) to a
            Postgres server and restart. Nothing is stored until then.
          </Alert>
          <Button asChild variant="outline">
            <Link to="/analytics">See recent requests in Analytics</Link>
          </Button>
        </>
      ) : (
        <>
          <form onSubmit={submit} className="flex flex-wrap items-end gap-3 rounded-xl border border-line px-3 py-2">
            <div className="space-y-1">
              <Label htmlFor="log-trace">Trace id</Label>
              <Input id="log-trace" value={draft.trace_id} onChange={(e) => setDraft({ ...draft, trace_id: e.target.value })} />
            </div>
            <div className="space-y-1">
              <Label htmlFor="log-model">Model</Label>
              <Input id="log-model" value={draft.model} onChange={(e) => setDraft({ ...draft, model: e.target.value })} />
            </div>
            <div className="space-y-1">
              <Label htmlFor="log-outcome">Outcome</Label>
              <Select id="log-outcome" value={draft.outcome} onChange={(e) => setDraft({ ...draft, outcome: e.target.value })}>
                <option value="">Any</option>
                <option value="ok">ok</option>
                <option value="error">error</option>
                <option value="stream_error">stream_error</option>
                <option value="client_closed">client_closed</option>
              </Select>
            </div>
            <Button type="submit" variant="outline">
              Search
            </Button>
          </form>
          {q.data && rows.length === 0 ? (
            <EmptyState
              title={filtered ? "No logged request matches." : "Nothing has been logged."}
              action={
                filtered ? (
                  <Button
                    variant="outline"
                    onClick={() => {
                      setDraft(none);
                      setFilter(none);
                    }}
                  >
                    Clear filters
                  </Button>
                ) : (
                  <Button asChild variant="outline">
                    <Link to="/keys">Turn logging on for a key</Link>
                  </Button>
                )
              }
            >
              <HowTo />
            </EmptyState>
          ) : (
            <Table>
              <THead>
                <TR>
                  <TH>Time</TH>
                  <TH>Model</TH>
                  <TH>Status</TH>
                  <TH>Tokens</TH>
                  <TH>Cost</TH>
                  <TH>Latency</TH>
                  <TH>Trace</TH>
                </TR>
              </THead>
              <TBody>
                {rows.map((r) => (
                  <TR key={`${r.time} ${r.trace_id}`}>
                    <TD className="whitespace-nowrap">{new Date(r.time).toLocaleString()}</TD>
                    <TD>{r.model ? `${r.provider}/${r.model}` : ""}</TD>
                    <TD>
                      <Badge tone={r.outcome === "ok" ? "green" : "red"}>
                        {r.status} {r.outcome}
                      </Badge>
                    </TD>
                    <TD>{formatCount(r.input_tokens + r.output_tokens)}</TD>
                    <TD>{cost(r.cost_usd)}</TD>
                    <TD>{formatMs(r.latency_ms)}</TD>
                    <TD>
                      <Button variant="outline" size="sm" aria-label={`Open ${r.trace_id}`} onClick={() => setOpen(r.trace_id)}>
                        {r.trace_id.slice(0, 8)}
                      </Button>
                    </TD>
                  </TR>
                ))}
              </TBody>
            </Table>
          )}
          {q.hasNextPage && (
            <Button variant="outline" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
              Load more
            </Button>
          )}
        </>
      )}
      <Dialog open={open !== undefined} onOpenChange={(o) => !o && setOpen(undefined)}>
        <DialogContent className="max-h-[90vh] max-w-3xl overflow-y-auto">
          <DialogTitle>Request {open}</DialogTitle>
          <DialogDescription>Bodies are cut at 256 KiB.</DialogDescription>
          {open !== undefined && <Detail traceId={open} />}
        </DialogContent>
      </Dialog>
    </section>
  );
}
