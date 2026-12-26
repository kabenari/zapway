import { Link } from "@tanstack/react-router";
import { type RecentParams, useRecentRequests } from "@/api/policies";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { formatCount, formatMs, formatUsd } from "@/lib/format";

/** RecentRequests lists the newest requests' metadata. No prompt or reply text is kept. */
export function RecentRequests({ keyId, params }: { keyId?: string; params: RecentParams }) {
  const q = useRecentRequests({ ...params, limit: 50 }, keyId);
  return (
    <div className="space-y-2">
      <h2 className="font-semibold">Recent requests</h2>
      <ErrorNotice error={q.error} />
      {q.data?.length === 0 && <p className="text-sm text-slate-600">No requests in this range.</p>}
      {(q.data?.length ?? 0) > 0 && (
        <Table aria-label="Recent requests">
          <THead>
            <TR>
              <TH>Time</TH>
              {!keyId && <TH>Key</TH>}
              <TH>Model</TH>
              <TH>Status</TH>
              <TH>Tokens in / out</TH>
              <TH>Cost</TH>
              <TH>Latency</TH>
            </TR>
          </THead>
          <TBody>
            {q.data?.map((r, i) => (
              <TR key={`${r.trace_id}-${i}`}>
                <TD>{new Date(r.time).toLocaleString()}</TD>
                {!keyId && (
                  <TD>
                    <Link className="underline" to="/keys/$keyId" params={{ keyId: r.key_id }}>
                      {r.key_id}
                    </Link>
                  </TD>
                )}
                <TD>{r.model ? `${r.provider ? `${r.provider}/` : ""}${r.model}` : ""}</TD>
                <TD>
                  {r.status}
                  {r.error_kind && ` ${r.error_kind}`}
                </TD>
                <TD>
                  {formatCount(r.input_tokens)} / {formatCount(r.output_tokens)}
                </TD>
                <TD>{formatUsd(r.cost_nanousd)}</TD>
                <TD>{formatMs(r.latency_ms)}</TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
    </div>
  );
}
