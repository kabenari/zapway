import { type FormEvent, useState } from "react";
import { type ModelDeployment, useDeleteModelDeployment, useModelDeployments, useSaveModelDeployment } from "@/api/deploymentQueries";
import { useModelCatalog } from "@/api/modelTest";
import { useModelSlugs } from "@/api/wi24Queries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ModelTest } from "@/components/ModelTest";
import { ModelWatch } from "@/components/ModelWatch";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { number } from "@/lib/configBody";
import { Link } from "@tanstack/react-router";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";
import { SidePanel, Step } from "@/components/SidePanel";
import { useFilter } from "@/components/FilterBar";

interface Row {
  model: string;
  /** Text as typed; "" means the default weight. */
  weight: string;
}

/** ModelEditor adds or changes one public model name and its deployments. */
function ModelEditor({ current, slugs, onClose }: { current?: ModelDeployment | undefined; slugs: string[]; onClose: () => void }) {
  const save = useSaveModelDeployment();
  const [name, setName] = useState(current?.name ?? "");
  const [rows, setRows] = useState<Row[]>(
    () => current?.deployments.map((d) => ({ model: d.model, weight: d.weight === 1 ? "" : String(d.weight) })) ?? [{ model: "", weight: "" }],
  );
  const [problem, setProblem] = useState<string>();
  const change = (i: number, patch: Partial<Row>) => setRows(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    if (name.trim() === "") return setProblem("Enter a model name.");
    if (name.includes("/")) return setProblem('A model name never contains "/".');
    if (rows.some((r) => r.model === "")) return setProblem("Pick a model for every deployment.");
    if (rows.some((r) => r.weight.trim() !== "" && !((number(r.weight) ?? -1) >= 0))) return setProblem("A weight is a number, 0 or more.");
    const deployments = rows.map((r) => {
      const weight = number(r.weight);
      return weight === undefined ? { model: r.model } : { model: r.model, weight };
    });
    save.mutate({ ...(current ? { id: current.id } : {}), name: name.trim(), deployments }, { onSuccess: onClose });
  };

  return (
    <SidePanel open onOpenChange={(o) => !o && onClose()} title={current ? `Edit ${current.name}` : "New model"}>
    <form noValidate onSubmit={submit} aria-label="Model editor" className="space-y-6">
      <Step n={1} title="Name it">
      <div className="space-y-1">
        <Label htmlFor="md-name">Model name</Label>
        <Input id="md-name" value={name} placeholder="gpt-5.6" onChange={(e) => setName(e.target.value)} />
      </div>
      </Step>
      <Step n={2} title="Choose what serves it">
      {rows.map((r, i) => (
        // Rows have no ids; position is their identity.
        <div key={i} className="flex flex-wrap items-center gap-3">
          <Select aria-label={`Deployment ${i + 1}`} className="w-full font-mono sm:w-64" value={r.model} onChange={(e) => change(i, { model: e.target.value })}>
            <option value="">Pick a provider/model</option>
            {slugs.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </Select>
          <Input
            aria-label={`Weight ${i + 1}`}
            className="w-24"
            inputMode="decimal"
            placeholder="weight 1"
            value={r.weight}
            onChange={(e) => change(i, { weight: e.target.value })}
          />
          {rows.length > 1 && (
            <Button variant="outline" size="sm" aria-label={`Remove deployment ${i + 1}`} onClick={() => setRows(rows.filter((_, j) => j !== i))}>
              Remove
            </Button>
          )}
        </div>
      ))}
      <Button variant="outline" size="sm" onClick={() => setRows([...rows, { model: "", weight: "" }])}>
        Add deployment
      </Button>
      </Step>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={save.error} />
      <div className="flex gap-2">
        <Button type="submit" disabled={save.isPending}>
          Save model
        </Button>
        <Button variant="outline" onClick={onClose}>
          Cancel
        </Button>
      </div>
    </form>
    </SidePanel>
  );
}

/** ModelsPage lists the public model names and the deployments behind each. */
export function ModelsPage() {
  const models = useModelDeployments();
  const slugs = useModelSlugs();
  const catalog = useModelCatalog();
  const del = useDeleteModelDeployment();
  // undefined: closed; null: a new model.
  const [editing, setEditing] = useState<ModelDeployment | null>();
  const [deleting, setDeleting] = useState<ModelDeployment>();
  const rows = models.data ?? [];
  const filter = useFilter(rows, "models", (m) => `${m.name} ${m.deployments.map((d) => d.model).join(" ")}`);
  return (
    <section className="space-y-4">
      <PageHeader
        title="Models"
        purpose="Names clients call, each served by one or more deployments in turn. One that fails or is rate limited rests briefly and another takes the request."
        action={<Button onClick={() => setEditing(null)}>New model</Button>}
      />
      <ErrorNotice error={models.error ?? slugs.error ?? del.error} />
      {models.isSuccess && rows.length === 0 && (
        <EmptyState
          title="No models yet."
          action={
            slugs.isSuccess && slugs.data.length === 0 ? (
              <Button asChild variant="outline">
                <Link to="/providers">Add a provider and its models</Link>
              </Button>
            ) : (
              <Button variant="outline" onClick={() => setEditing(null)}>
                Name your first model
              </Button>
            )
          }
        >
          Optional: clients can already call a provider&apos;s models as provider/model. A name here spreads requests over several.
        </EmptyState>
      )}
      {filter.bar}
      {rows.length > 0 && (
        <Table aria-label="Models">
          <THead>
            <TR>
              <TH>Name</TH>
              <TH>Deployments</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {filter.shown.map((m) => (
              <TR key={m.id}>
                <TD className="font-mono">{m.name}</TD>
                <TD className="space-y-2">
                  <p className="font-mono">{m.deployments.map((d) => (d.weight === 1 ? d.model : `${d.model} (weight ${d.weight})`)).join(", ")}</p>
                  <div className="flex flex-wrap items-start gap-2">
                    {(catalog.data ?? [])
                      .filter((x) => m.deployments.some((d) => d.model === x.slug))
                      .map((x) => (
                        <div key={x.id} className="flex items-start gap-1">
                          <span className="font-mono text-xs leading-8">{x.slug}</span>
                          <ModelTest modelId={x.id} slug={x.slug} />
                        </div>
                      ))}
                  </div>
                </TD>
                <TD className="space-x-2 whitespace-nowrap">
                  <Button variant="outline" size="sm" aria-label={`Edit ${m.name}`} onClick={() => setEditing(m)}>
                    Edit
                  </Button>
                  <Button variant="outline" size="sm" aria-label={`Delete ${m.name}`} onClick={() => setDeleting(m)}>
                    Delete
                  </Button>
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
      <ModelWatch />
      <ConfirmDialog
        open={deleting !== undefined}
        title={`Delete model ${deleting?.name ?? ""}?`}
        description="Requests for this name fail after it is deleted."
        pending={del.isPending}
        onCancel={() => setDeleting(undefined)}
        onConfirm={() => deleting && del.mutate(deleting.id, { onSettled: () => setDeleting(undefined) })}
      />
      {editing !== undefined && (
        <ModelEditor key={editing?.id ?? "new"} current={editing ?? undefined} slugs={slugs.data ?? []} onClose={() => setEditing(undefined)} />
      )}
    </section>
  );
}
