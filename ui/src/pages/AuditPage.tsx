import { type FormEvent, useState } from "react";
import { type AuditEvent, type AuditFilter, useAuditEvents } from "@/api/audit";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";

const none: AuditFilter = { action: "", resource_id: "" };

const text = (v: unknown) => (typeof v === "string" ? v : "");

/** who names the actor: the email recorded with the event, else the id. */
function who(e: AuditEvent): string {
  if (e.actor_type === "system") return "system";
  return text(e.detail.actor_email) || e.actor_id || "unknown";
}

/** AuditPage lists who changed what, newest first. */
export function AuditPage() {
  const [draft, setDraft] = useState<AuditFilter>(none);
  const [filter, setFilter] = useState<AuditFilter>(none);
  const q = useAuditEvents(filter);
  const rows: AuditEvent[] = q.data?.pages.flatMap((p) => p.data) ?? [];

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setFilter({ action: draft.action.trim(), resource_id: draft.resource_id.trim() });
    void q.refetch();
  };

  return (
    <section className="space-y-4">
      <PageHeader title="Audit log" purpose="Admin changes and logins from the last 90 days. Secrets and passwords are never recorded." />
      <ErrorNotice error={q.error} />
      <form onSubmit={submit} className="flex flex-wrap items-end gap-3 rounded-xl border border-line px-3 py-2">
        <div className="space-y-1">
          <Label htmlFor="audit-action">Action</Label>
          <Input id="audit-action" placeholder="key.create" value={draft.action} onChange={(e) => setDraft({ ...draft, action: e.target.value })} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="audit-resource">Resource id</Label>
          <Input id="audit-resource" value={draft.resource_id} onChange={(e) => setDraft({ ...draft, resource_id: e.target.value })} />
        </div>
        <Button type="submit" variant="outline">
          Search
        </Button>
      </form>
      {q.data && rows.length === 0 ? (
        <EmptyState
          title="No events."
          action={
            <Button
              variant="outline"
              onClick={() => {
                setDraft(none);
                setFilter(none);
              }}
            >
              Clear filters
            </Button>
          }
        />
      ) : (
        <Table>
          <THead>
            <TR>
              <TH>Time</TH>
              <TH>Who</TH>
              <TH>Action</TH>
              <TH>Resource</TH>
              <TH>Address</TH>
              <TH>Detail</TH>
            </TR>
          </THead>
          <TBody>
            {rows.map((e) => (
              <TR key={e.id}>
                <TD className="whitespace-nowrap">{new Date(e.time).toLocaleString()}</TD>
                <TD>{who(e)}</TD>
                <TD>
                  <span className="mr-1">{e.action}</span>
                  {e.detail.outcome === "failed" && <Badge tone="red">failed</Badge>}
                </TD>
                <TD className="break-all">
                  {e.resource_type} {e.resource_id}
                </TD>
                <TD>{e.ip}</TD>
                <TD>
                  <details>
                    <summary aria-label={`Detail of ${e.action}`}>Show</summary>
                    <pre className="max-w-xs overflow-auto text-xs whitespace-pre-wrap break-all">
                      {JSON.stringify(e.detail, null, 2)}
                    </pre>
                  </details>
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
    </section>
  );
}
