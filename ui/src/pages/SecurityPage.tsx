import { useState } from "react";
import { type Finding, type FindingFilter, useFindings, useSetFindingStatus } from "@/api/security";
import { AdvisorySettings } from "@/components/AdvisorySettings";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const filters: FindingFilter[] = ["open", "resolved", "dismissed", "all"];
const rank = { high: 0, medium: 1, low: 2 };
const tone = { high: "red", medium: "gray", low: "gray" } as const;

/** SecurityPage lists what the background checks found, worst first. */
export function SecurityPage() {
  const [status, setStatus] = useState<FindingFilter>("open");
  const q = useFindings(status);
  const set = useSetFindingStatus();
  // The server sends last seen first; the sort by severity is stable.
  const rows: Finding[] = [...(q.data?.data ?? [])].sort((a, b) => rank[a.severity] - rank[b.severity]);

  return (
    <>
      <h1 className="text-xl font-semibold">Security</h1>
      <p className="text-sm text-slate-600">
        Fixed checks on usage totals and settings, without AI. They change nothing.
      </p>
      {q.data && !q.data.checks_enabled && <p role="status">Security checks are turned off on this gateway.</p>}
      {q.data?.checks_enabled && (
        <p className="text-sm text-slate-600">
          {q.data.last_scan ? `Last checked ${new Date(q.data.last_scan).toLocaleString()}.` : "Not checked yet."}
        </p>
      )}
      <ErrorNotice error={q.error ?? set.error} />
      <div className="space-y-1">
        <Label htmlFor="finding-status">Show</Label>
        <select
          id="finding-status"
          className="block rounded border border-slate-300 bg-white px-2 py-1 text-sm"
          value={status}
          onChange={(e) => setStatus(e.target.value as FindingFilter)}
        >
          {filters.map((f) => (
            <option key={f} value={f}>
              {f}
            </option>
          ))}
        </select>
      </div>
      {q.data && rows.length === 0 ? (
        <p>No findings.</p>
      ) : (
        <Table>
          <THead>
            <TR>
              <TH>Severity</TH>
              <TH>Finding</TH>
              <TH>Last seen</TH>
              <TH>Evidence</TH>
              <TH>Action</TH>
            </TR>
          </THead>
          <TBody>
            {rows.map((f) => (
              <TR key={f.id}>
                <TD>
                  <Badge tone={tone[f.severity]}>{f.severity}</Badge>
                </TD>
                <TD>
                  <span className="mr-1">{f.title}</span>
                  {f.status !== "open" && <Badge>{f.status}</Badge>}
                </TD>
                <TD className="whitespace-nowrap">{new Date(f.last_seen).toLocaleString()}</TD>
                <TD>
                  <details>
                    <summary aria-label={`Evidence for ${f.title}`}>Show</summary>
                    <pre className="max-w-xs overflow-auto text-xs break-all whitespace-pre-wrap">
                      {JSON.stringify(f.detail, null, 2)}
                    </pre>
                  </details>
                </TD>
                <TD>
                  {f.status !== "resolved" && (
                    <Button
                      variant="outline"
                      size="sm"
                      disabled={set.isPending}
                      onClick={() => set.mutate({ id: f.id, status: f.status === "open" ? "dismissed" : "open" })}
                    >
                      {f.status === "open" ? "Dismiss" : "Reopen"}
                    </Button>
                  )}
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
      <AdvisorySettings />
    </>
  );
}
