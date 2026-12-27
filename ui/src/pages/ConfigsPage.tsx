import { type FormEvent, useState } from "react";
import { Link } from "@tanstack/react-router";
import {
  type Alias,
  type Config,
  useAliases,
  useConfigs,
  useCreateAlias,
  useDeleteAlias,
  useDeleteConfig,
  useModelSlugs,
  useSaveConfig,
} from "@/api/wi24Queries";
import { ConfigBuilder } from "@/components/ConfigBuilder";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { parseBody } from "@/lib/configBody";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";
import { SidePanel, Step } from "@/components/SidePanel";

const template = JSON.stringify({ strategy: { mode: "fallback" }, targets: [{ model: "" }] }, null, 2);

/** ConfigEditor holds one JSON document; the builder tab and the JSON tab both edit it. */
function ConfigEditor({ config, onClose }: { config?: Config | undefined; onClose: () => void }) {
  const save = useSaveConfig();
  const slugs = useModelSlugs();
  const [name, setName] = useState(config?.name ?? "");
  const [text, setText] = useState(() => (config ? JSON.stringify(config.body, null, 2) : template));
  const [tab, setTab] = useState<"builder" | "json">("builder");
  const [problem, setProblem] = useState<string>();
  const parsed = parseBody(text);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    if (name.trim() === "") return setProblem("Enter a name.");
    if (!parsed.body) return setProblem(parsed.problem);
    save.mutate({ ...(config ? { id: config.id } : {}), name: name.trim(), body: parsed.body }, { onSuccess: onClose });
  };

  return (
    <SidePanel wide open onOpenChange={(o) => !o && onClose()} title={config ? `Edit ${config.name}` : "New config"}>
    <form noValidate onSubmit={submit} aria-label="Config editor" className="space-y-6">
      <Step n={1} title="Name it">
      <div className="space-y-1">
        <Label htmlFor="cfg-name">Name</Label>
        <Input id="cfg-name" value={name} onChange={(e) => setName(e.target.value)} />
      </div>
      </Step>
      <Step n={2} title="Say how requests are routed">
      <div role="tablist" className="flex gap-1">
        {(["builder", "json"] as const).map((t) => (
          <Button key={t} role="tab" aria-selected={tab === t} size="sm" variant="outline" className="aria-selected:border-accent aria-selected:bg-accent-soft aria-selected:text-accent-ink" onClick={() => setTab(t)}>
            {t === "builder" ? "Builder" : "JSON"}
          </Button>
        ))}
      </div>
      {tab === "json" ? (
        <textarea
          aria-label="Config JSON"
          rows={18}
          spellCheck={false}
          className="w-full rounded-lg border border-line-strong bg-page px-3 py-2 font-mono text-xs"
          value={text}
          onChange={(e) => setText(e.target.value)}
        />
      ) : parsed.body ? (
        <ConfigBuilder body={parsed.body} slugs={slugs.data ?? []} onChange={(n) => setText(JSON.stringify(n, null, 2))} />
      ) : (
        <Alert>{parsed.problem} Fix it in the JSON tab.</Alert>
      )}
      </Step>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={save.error} />
      <div className="flex gap-2">
        <Button type="submit" disabled={save.isPending}>
          Save config
        </Button>
        <Button variant="outline" onClick={onClose}>
          Cancel
        </Button>
      </div>
    </form>
    </SidePanel>
  );
}

function ConfigRow({ c, aliases, onEdit }: { c: Config; aliases: Alias[]; onEdit: () => void }) {
  const del = useDeleteConfig();
  const [confirming, setConfirming] = useState(false);
  return (
    <TR>
      <TD className="font-medium">{c.name}</TD>
      <TD>{c.version}</TD>
      <TD>
        {aliases
          .filter((a) => a.config_id === c.id)
          .map((a) => a.name)
          .join(", ")}
      </TD>
      <TD className="space-x-2 whitespace-nowrap">
        <Button variant="outline" size="sm" aria-label={`Edit ${c.name}`} onClick={onEdit}>
          Edit
        </Button>
        <Button variant="outline" size="sm" aria-label={`Delete ${c.name}`} onClick={() => setConfirming(true)}>
          Delete
        </Button>
        <Button asChild variant="outline" size="sm">
          <Link to="/playground" search={{ config: c.id }} aria-label={`Try ${c.name} in playground`}>
            Try in playground
          </Link>
        </Button>
        <ConfirmDialog
          open={confirming}
          title={`Delete config ${c.name}?`}
          description="A config that a key or alias uses cannot be deleted."
          pending={del.isPending}
          onCancel={() => {
            setConfirming(false);
            del.reset();
          }}
          onConfirm={() => del.mutate(c.id, { onSuccess: () => setConfirming(false), onError: () => setConfirming(false) })}
        />
        <ErrorNotice error={del.error} />
      </TD>
    </TR>
  );
}

function Aliases({ aliases, configs }: { aliases: Alias[]; configs: Config[] }) {
  const create = useCreateAlias();
  const del = useDeleteAlias();
  const [name, setName] = useState("");
  const [configId, setConfigId] = useState("");
  const [problem, setProblem] = useState<string>();
  const [deleting, setDeleting] = useState<Alias>();
  const [adding, setAdding] = useState(false);
  const target = configId || configs[0]?.id;

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    if (name.trim() === "") return setProblem("Enter an alias name.");
    if (name.includes("/")) return setProblem('An alias name never contains "/".');
    if (!target) return setProblem("Create a config first.");
    create.mutate({ name: name.trim(), config_id: target }, {
      onSuccess: () => {
        setName("");
        setAdding(false);
      },
    });
  };

  return (
    <section className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-lg font-semibold">Aliases</h2>
        <SidePanel open={adding} onOpenChange={setAdding} title="Add alias" trigger={<Button variant="outline">New alias</Button>}>
          <form noValidate onSubmit={submit} aria-label="Add alias" className="space-y-6">
            <Step n={1} title="Name it">
              <div className="space-y-1">
                <Label htmlFor="al-name">Alias name</Label>
                <Input id="al-name" value={name} placeholder="team-default" onChange={(e) => setName(e.target.value)} />
              </div>
            </Step>
            <Step n={2} title="Point it at a config">
              <div className="space-y-1">
                <Label htmlFor="al-config">Routes through</Label>
                <Select id="al-config" value={target ?? ""} onChange={(e) => setConfigId(e.target.value)}>
                  {configs.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}
                    </option>
                  ))}
                </Select>
              </div>
            </Step>
            {problem && <Alert>{problem}</Alert>}
            <ErrorNotice error={create.error} />
            <div className="flex justify-end">
              <Button type="submit" disabled={create.isPending}>
                Add alias
              </Button>
            </div>
          </form>
        </SidePanel>
      </div>
      <p className="text-sm text-muted">A name clients call instead of a model slug. It routes through a config.</p>
      {aliases.length === 0 && <p className="text-sm text-muted">No aliases yet. Press New alias to add one.</p>}
      {aliases.length > 0 && (
        <Table aria-label="Aliases">
          <THead>
            <TR>
              <TH>Alias</TH>
              <TH>Config</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {aliases.map((a) => (
              <TR key={a.id}>
                <TD className="font-mono">{a.name}</TD>
                <TD>{configs.find((c) => c.id === a.config_id)?.name ?? a.config_id}</TD>
                <TD>
                  <Button variant="outline" size="sm" aria-label={`Delete alias ${a.name}`} onClick={() => setDeleting(a)}>
                    Delete
                  </Button>
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
      <ConfirmDialog
        open={deleting !== undefined}
        title={`Delete alias ${deleting?.name ?? ""}?`}
        description="Requests for this name fail after it is deleted."
        pending={del.isPending}
        onCancel={() => setDeleting(undefined)}
        onConfirm={() => deleting && del.mutate(deleting.id, { onSettled: () => setDeleting(undefined) })}
      />
      <ErrorNotice error={del.error} />
    </section>
  );
}

/** ConfigsPage lists and edits routing configs and the aliases that point at them. */
export function ConfigsPage() {
  const configs = useConfigs();
  const aliases = useAliases();
  // undefined: closed; null: a new config.
  const [editing, setEditing] = useState<Config | null>();
  const rows = configs.data ?? [];
  return (
    <div className="space-y-8">
      <section className="space-y-4">
        <PageHeader
          title="Configs"
          purpose="Routing rules: fallback, load balancing and retries for a key or an alias."
          action={<Button onClick={() => setEditing(null)}>New config</Button>}
        />
        <ErrorNotice error={configs.error ?? aliases.error} />
        {configs.isSuccess && rows.length === 0 && (
          <EmptyState
            title="No configs yet"
            action={
              <Button variant="outline" onClick={() => setEditing(null)}>
                Write your first config
              </Button>
            }
          >
            A config adds fallback, load balancing and retries.
          </EmptyState>
        )}
        {rows.length > 0 && (
          <Table aria-label="Configs">
            <THead>
              <TR>
                <TH>Name</TH>
                <TH>Version</TH>
                <TH>Aliases</TH>
                <TH>Actions</TH>
              </TR>
            </THead>
            <TBody>
              {rows.map((c) => (
                <ConfigRow key={c.id} c={c} aliases={aliases.data ?? []} onEdit={() => setEditing(c)} />
              ))}
            </TBody>
          </Table>
        )}
        {editing !== undefined && (
          <ConfigEditor key={editing?.id ?? "new"} config={editing ?? undefined} onClose={() => setEditing(undefined)} />
        )}
      </section>
      {configs.isSuccess && <Aliases aliases={aliases.data ?? []} configs={rows} />}
    </div>
  );
}
