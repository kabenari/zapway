import { useState } from "react";
import {
  type Guardrail,
  type GuardrailTemplate,
  useDeleteGuardrail,
  useGuardrailHits,
  useGuardrails,
  useGuardrailTemplates,
  useUpdateGuardrail,
} from "@/api/guardrailQueries";
import { ColumnChart } from "@/components/BarChart";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { EmptyState } from "@/components/EmptyState";
import { ErrorNotice } from "@/components/ErrorNotice";
import { useFilter } from "@/components/FilterBar";
import { actionNames, GuardrailForm } from "@/components/GuardrailForm";
import { PageHeader } from "@/components/PageHeader";
import { SidePanel } from "@/components/SidePanel";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

/** What is open in the side panel. */
type Open = { guardrail: Guardrail } | { template?: GuardrailTemplate } | null;

const actionsOf = (g: Guardrail) =>
  [...new Set(g.rules.map((r) => actionNames[String((r as { action?: unknown }).action)] ?? ""))].join(", ");

function Hits({ id }: { id: string }) {
  const hits = useGuardrailHits(id);
  const bars = (hits.data ?? []).map((d) => {
    const value = (d.blocked ?? 0) + (d.redacted ?? 0) + (d.recorded ?? 0);
    return { label: d.date, value, text: `${value} (${d.blocked} blocked, ${d.redacted} hidden, ${d.recorded} recorded)` };
  });
  return (
    <div className="card">
      <ErrorNotice error={hits.error} />
      {hits.data && <ColumnChart label="Requests it matched, last 30 days" bars={bars} />}
    </div>
  );
}

/** GuardrailsPage lists the guardrails set up and the ready-made ones. */
export function GuardrailsPage() {
  const q = useGuardrails();
  const templates = useGuardrailTemplates();
  const update = useUpdateGuardrail();
  const remove = useDeleteGuardrail();
  const [open, setOpen] = useState<Open>(null);
  const [removing, setRemoving] = useState<Guardrail | null>(null);
  const rows = q.data ?? [];
  const filter = useFilter(rows, "guardrails", (g) => g.name);
  const does = (g: Guardrail) => templates.data?.find((t) => t.id === g.template)?.does ?? "Your own rule.";
  const editing = open && "guardrail" in open ? open.guardrail : undefined;
  // One being changed still says what its ready-made kind does and misses.
  const template = open && "template" in open ? open.template : templates.data?.find((t) => t.id === editing?.template);
  return (
    <section className="space-y-4">
      <PageHeader
        title="Guardrails"
        purpose="Checks on what is sent to models and what they reply. Each starts off; switch it on and choose which keys it covers."
        action={<Button onClick={() => setOpen({})}>New guardrail</Button>}
      />
      <ErrorNotice error={q.error ?? templates.error ?? update.error ?? remove.error} />
      {q.isSuccess && rows.length === 0 && <EmptyState title="No guardrails set up">Pick a ready-made one below, or make your own.</EmptyState>}
      {filter.bar}
      {rows.length > 0 && (
        <Table aria-label="Guardrails">
          <THead>
            <TR>
              <TH>Name</TH>
              <TH>What it does</TH>
              <TH>Where</TH>
              <TH>Action</TH>
              <TH>Hits, 7 days</TH>
              <TH>On</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {filter.shown.map((g) => (
              <TR key={g.id}>
                <TD>
                  <button type="button" className="link text-left" onClick={() => setOpen({ guardrail: g })}>
                    {g.name}
                  </button>
                </TD>
                <TD>{does(g)}</TD>
                <TD>{g.targets.map((t) => (t.scope === "org" ? "Whole organisation" : `${t.name} (${t.scope})`)).join(", ") || "Nowhere yet"}</TD>
                <TD>{actionsOf(g)}</TD>
                <TD className="tabular-nums">{g.hits_7d}</TD>
                <TD>
                  <input
                    type="checkbox"
                    role="switch"
                    aria-label={`Switch on ${g.name}`}
                    checked={g.enabled}
                    disabled={update.isPending}
                    onChange={(e) => update.mutate({ id: g.id, body: { enabled: e.target.checked } })}
                  />
                </TD>
                <TD>
                  <Button variant="outline" size="sm" aria-label={`Delete ${g.name}`} onClick={() => setRemoving(g)}>
                    Delete
                  </Button>
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
      <h2 className="pt-4 text-lg font-semibold">Ready-made</h2>
      <ul aria-label="Ready-made guardrails" className="grid gap-3 sm:grid-cols-2">
        {(templates.data ?? []).map((t) => {
          const count = rows.filter((g) => g.template === t.id).length;
          return (
            <li key={t.id} className="card space-y-2">
              <div className="flex items-center justify-between gap-2">
                <h3 className="font-semibold">{t.name}</h3>
                <Badge>{count === 0 ? "Off" : `Set up ${count}`}</Badge>
              </div>
              <p className="text-sm">{t.does}</p>
              <p className="text-xs text-muted">Does not catch: {t.misses}</p>
              <Button variant="outline" size="sm" aria-label={`Set up ${t.name}`} onClick={() => setOpen({ template: t })}>
                {count === 0 ? "Set up" : "Set up another"}
              </Button>
            </li>
          );
        })}
      </ul>
      <SidePanel
        wide
        open={open !== null}
        onOpenChange={(o) => !o && setOpen(null)}
        title={editing?.name ?? template?.name ?? "New guardrail"}
        description={editing ? "What it matched, and how it is set up." : "Four short steps."}
      >
        {editing && <Hits id={editing.id} />}
        {open !== null && (
          <GuardrailForm key={editing?.id ?? template?.id ?? "custom"} guardrail={editing} template={template} onDone={() => setOpen(null)} />
        )}
      </SidePanel>
      <ConfirmDialog
        open={removing !== null}
        title={`Delete ${removing?.name ?? ""}?`}
        description="The keys it covers are no longer checked by it, and its counts are removed."
        onCancel={() => setRemoving(null)}
        onConfirm={() => {
          if (removing) remove.mutate(removing.id);
          setRemoving(null);
        }}
      />
    </section>
  );
}
