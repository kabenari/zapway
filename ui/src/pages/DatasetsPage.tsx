import { type ChangeEvent, type FormEvent, useState } from "react";
import {
  addDatasetVersion,
  createDataset,
  type Dataset,
  type DatasetInput,
  type DatasetRow,
  deleteDataset,
  useDatasetRows,
  useDatasets,
  useDatasetWrite,
} from "@/api/datasetQueries";
import { useTeams } from "@/api/teamQueries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { DatasetRows } from "@/components/DatasetRows";
import { EmptyState } from "@/components/EmptyState";
import { ErrorNotice } from "@/components/ErrorNotice";
import { useFilter } from "@/components/FilterBar";
import { PageHeader } from "@/components/PageHeader";
import { SidePanel, Step } from "@/components/SidePanel";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

/** readFile turns a picked file into rows input; the name says its format. */
async function readFile(file: File): Promise<DatasetInput> {
  return { format: /\.(jsonl|ndjson)$/i.test(file.name) ? "jsonl" : "csv", content: await file.text() };
}

const latest = (d: Dataset) => d.versions[d.versions.length - 1];

function NewDataset({ onDone }: { onDone: (id: string) => void }) {
  const teams = useTeams();
  const create = useDatasetWrite(createDataset);
  const [name, setName] = useState("");
  const [team, setTeam] = useState("");
  const [file, setFile] = useState<File | null>(null);
  const [rows, setRows] = useState<DatasetRow[]>([{ prompt: "" }]);
  const teamId = team || (teams.data?.[0]?.id ?? "");

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    const input: DatasetInput = file ? await readFile(file) : { format: "rows", rows };
    create.mutate({ ...input, team_id: teamId, name }, { onSuccess: (d) => d && onDone(d.id) });
  };

  return (
    <form noValidate onSubmit={(e) => void submit(e)} aria-label="New dataset" className="space-y-4">
      <Step n={1} title="Name it and choose the team that owns it">
        <label className="flex flex-col gap-1 text-sm">
          Name
          <Input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} />
        </label>
        <label className="flex flex-col gap-1 text-sm">
          Team
          <Select value={teamId} onChange={(e) => setTeam(e.target.value)}>
            {(teams.data ?? []).map((t) => (
              <option key={t.id} value={t.id}>
                {t.name}
              </option>
            ))}
          </Select>
        </label>
        {teams.data?.length === 0 && <p className="text-sm text-warning">A dataset belongs to a team, and you are in none.</p>}
      </Step>
      <Step n={2} title="Upload a file, or type the rows">
        <label className="flex flex-col gap-1 text-sm">
          CSV or JSONL file
          <input type="file" accept=".csv,.jsonl,.ndjson" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
          <span className="text-xs text-muted">CSV needs a prompt column and may have an expected column. At most 1,000 rows and 1 MiB.</span>
        </label>
        {!file && <DatasetRows rows={rows} onChange={setRows} />}
      </Step>
      <ErrorNotice error={create.error} />
      <div className="flex justify-end">
        <Button type="submit" disabled={create.isPending || teamId === "" || name.trim() === ""}>
          Create dataset
        </Button>
      </div>
    </form>
  );
}

function Editor({ dataset, version, rows }: { dataset: Dataset; version: number; rows: DatasetRow[] }) {
  const save = useDatasetWrite(addDatasetVersion);
  const [edited, setEdited] = useState(rows);
  const base = latest(dataset)?.number ?? 0;
  const changed = JSON.stringify(edited) !== JSON.stringify(rows);

  const upload = async (ev: ChangeEvent<HTMLInputElement>) => {
    const file = ev.target.files?.[0];
    ev.target.value = "";
    if (file) save.mutate({ id: dataset.id, body: { ...(await readFile(file)), base_version: base } });
  };

  return (
    <div className="space-y-3">
      <DatasetRows rows={edited} onChange={setEdited} />
      <div className="flex flex-wrap items-end gap-3">
        <Button
          type="button"
          disabled={(!changed && version === base) || save.isPending}
          onClick={() => save.mutate({ id: dataset.id, body: { format: "rows", rows: edited, base_version: base } })}
        >
          Save as version {base + 1}
        </Button>
        <label className="flex flex-col gap-1 text-sm">
          Replace from a file
          <input type="file" accept=".csv,.jsonl,.ndjson" onChange={(e) => void upload(e)} />
        </label>
      </div>
      <ErrorNotice error={save.error} />
    </div>
  );
}

function Detail({ dataset, onDeleted }: { dataset: Dataset; onDeleted: () => void }) {
  const [picked, setPicked] = useState(0);
  const [asking, setAsking] = useState(false);
  const remove = useDatasetWrite(deleteDataset);
  const newest = latest(dataset)?.number ?? 0;
  const version = picked || newest;
  const rows = useDatasetRows(dataset.id, version);

  return (
    <section aria-label={dataset.name} className="space-y-3">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <h2 className="text-lg font-semibold break-words">{dataset.name}</h2>
        <label className="flex flex-col gap-1 text-sm">
          Version
          <Select value={version} onChange={(e) => setPicked(Number(e.target.value))}>
            {dataset.versions.map((v) => (
              <option key={v.number} value={v.number}>
                {v.number} ({v.row_count} rows)
              </option>
            ))}
          </Select>
        </label>
        <Button type="button" variant="outline" onClick={() => setAsking(true)}>
          Delete dataset
        </Button>
      </div>
      <ErrorNotice error={rows.error ?? remove.error} />
      {rows.data && <Editor key={`${version}-${newest}`} dataset={dataset} version={version} rows={rows.data} />}
      <ConfirmDialog
        open={asking}
        title={`Delete ${dataset.name}?`}
        description="Every version and every benchmark report made from it are removed. This cannot be undone."
        onCancel={() => setAsking(false)}
        onConfirm={() => {
          setAsking(false);
          remove.mutate(dataset.id, { onSuccess: onDeleted });
        }}
      />
    </section>
  );
}

/** DatasetsPage keeps the prompts a team benchmarks models on. */
export function DatasetsPage() {
  const datasets = useDatasets();
  const teams = useTeams();
  const [adding, setAdding] = useState(false);
  const [open, setOpen] = useState("");
  const teamName = (id: string) => teams.data?.find((t) => t.id === id)?.name ?? id;
  const filter = useFilter(datasets.data ?? [], "datasets", (d) => `${d.name} ${teamName(d.team_id)}`);
  const opened = datasets.data?.find((d) => d.id === open);

  return (
    <section className="space-y-4">
      <PageHeader
        title="Datasets"
        purpose="Prompts to benchmark models on, with an optional expected answer. Only what you upload or type is kept, encrypted. Your team and administrators can read it."
        action={
          <Button type="button" onClick={() => setAdding(true)}>
            New dataset
          </Button>
        }
      />
      <SidePanel wide open={adding} onOpenChange={setAdding} title="New dataset">
        <NewDataset
          onDone={(id) => {
            setAdding(false);
            setOpen(id);
          }}
        />
      </SidePanel>
      <ErrorNotice error={datasets.error} />
      {datasets.data?.length === 0 && (
        <EmptyState
          title="No datasets yet"
          action={
            <Button variant="outline" onClick={() => setAdding(true)}>
              Add your first dataset
            </Button>
          }
        />
      )}
      {filter.bar}
      {datasets.data && datasets.data.length > 0 && (
        <Table aria-label="Datasets">
          <THead>
            <TR>
              <TH>Name</TH>
              <TH>Team</TH>
              <TH>Version</TH>
              <TH>Rows</TH>
            </TR>
          </THead>
          <TBody>
            {filter.shown.map((d) => (
              <TR key={d.id}>
                <TD>
                  <button type="button" className="link" onClick={() => setOpen(d.id)}>
                    {d.name}
                  </button>
                </TD>
                <TD>{teamName(d.team_id)}</TD>
                <TD>{latest(d)?.number}</TD>
                <TD>{latest(d)?.row_count}</TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
      {opened && <Detail key={opened.id} dataset={opened} onDeleted={() => setOpen("")} />}
    </section>
  );
}
