import { useState } from "react";
import { type Finding, type FindingFilter, useFindings, useSetFindingStatus } from "@/api/security";
import { AdvisorySettings } from "@/components/AdvisorySettings";
import { Protection } from "@/components/Protection";
import { SelfTest } from "@/components/SelfTest";
import { SignInSettings } from "@/components/SignInSettings";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";
import { Link } from "@tanstack/react-router";
import { FilterBox } from "@/components/FilterBar";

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
    <section className="space-y-4">
      <PageHeader title="Security" purpose="Fixed checks on usage totals and settings, without AI. Only auto-protect, when on, changes anything." />
      {q.data && !q.data.checks_enabled && <p role="status">Security checks are turned off on this gateway.</p>}
      {q.data?.checks_enabled && (
        <p className="text-sm text-muted">
          {q.data.last_scan ? `Last checked ${new Date(q.data.last_scan).toLocaleString()}.` : "Not checked yet."}
        </p>
      )}
      <ErrorNotice error={q.error ?? set.error} />
      <FilterBox>
        <Label htmlFor="finding-status">Show</Label>
        <Select
          id="finding-status"
          className="w-40"
          value={status}
          onChange={(e) => setStatus(e.target.value as FindingFilter)}
        >
          {filters.map((f) => (
            <option key={f} value={f}>
              {f}
            </option>
          ))}
        </Select>
      </FilterBox>
      {q.data && rows.length === 0 ? (
        <EmptyState
          title="No findings."
          action={
            status === "all" ? (
              <Button asChild variant="outline">
                <Link to="/keys">Review your keys</Link>
              </Button>
            ) : (
              <Button variant="outline" onClick={() => setStatus("all")}>
                Show all findings
              </Button>
            )
          }
        />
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
      <Protection />
      <SelfTest />
      <SignInSettings />
      <AdvisorySettings />
    </section>
  );
}
