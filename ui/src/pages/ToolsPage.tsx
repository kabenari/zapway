import { type FormEvent, useState } from "react";
import { useMe } from "@/api/queries";
import { useDecideTool, useDeleteTool, useProposeTool, useTools, useToolServers, type Tool } from "@/api/toolQueries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/fields";
import { useFilter } from "@/components/FilterBar";
import { PageHeader } from "@/components/PageHeader";
import { SidePanel, Step } from "@/components/SidePanel";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const empty = {
  kind: "web" as "web" | "mcp",
  name: "",
  description: "",
  method: "GET" as "GET" | "POST",
  url: "",
  auth_header: "",
  secret: "",
  input_schema: '{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}',
  mcp_server_id: "",
  mcp_tool: "",
};

function Propose() {
  const propose = useProposeTool();
  const servers = useToolServers();
  const [open, setOpen] = useState(false);
  const [f, setF] = useState(empty);
  const set = (patch: Partial<typeof empty>) => setF({ ...f, ...patch });
  const text = (name: "name" | "description" | "url" | "auth_header" | "secret" | "mcp_tool", label: string, type = "text") => (
    <div className="space-y-1">
      <Label htmlFor={`tool-${name}`}>{label}</Label>
      <Input id={`tool-${name}`} type={type} autoComplete="off" value={f[name]} onChange={(e) => set({ [name]: e.target.value })} />
    </div>
  );
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const name = f.name.trim();
    propose.mutate(
      f.kind === "web"
        ? {
            name,
            kind: "web",
            description: f.description,
            method: f.method,
            url: f.url.trim(),
            input_schema: f.input_schema,
            ...(f.secret !== "" && { secret: f.secret, auth_header: f.auth_header.trim() }),
          }
        : { name, kind: "mcp", description: f.description, mcp_server_id: f.mcp_server_id, mcp_tool: f.mcp_tool.trim() },
      {
        onSuccess: () => {
          setF(empty);
          setOpen(false);
        },
      },
    );
  };
  return (
    <SidePanel wide open={open} onOpenChange={setOpen} title="Propose a tool" trigger={<Button>Propose a tool</Button>}>
      <form noValidate onSubmit={submit} aria-label="Propose a tool" className="space-y-6">
        <Step n={1} title="What it is">
          <label className="flex flex-col gap-1 text-sm">
            Kind
            <Select value={f.kind} onChange={(e) => set({ kind: e.target.value === "mcp" ? "mcp" : "web" })}>
              <option value="web">Call a web address</option>
              <option value="mcp">A tool of an MCP server</option>
            </Select>
          </label>
          {text("name", "Name, as a skill lists it")}
          {text("description", f.kind === "web" ? "Description: when should a model use it" : "Description (default: the server's)")}
        </Step>
        {f.kind === "web" ? (
          <Step n={2} title="Where it goes">
            <label className="flex flex-col gap-1 text-sm">
              Method
              <Select value={f.method} onChange={(e) => set({ method: e.target.value === "POST" ? "POST" : "GET" })}>
                <option>GET</option>
                <option>POST</option>
              </Select>
            </label>
            {text("url", "Address")}
            {text("auth_header", "Credential header (default Authorization)")}
            {text("secret", "Credential, if it needs one", "password")}
            <label className="flex flex-col gap-1 text-sm">
              Input schema (JSON Schema)
              <textarea className={`${textarea} font-mono`} rows={5} value={f.input_schema} onChange={(e) => set({ input_schema: e.target.value })} />
            </label>
          </Step>
        ) : (
          <Step n={2} title="Which tool">
            <label className="flex flex-col gap-1 text-sm">
              MCP server
              <Select value={f.mcp_server_id} onChange={(e) => set({ mcp_server_id: e.target.value })}>
                <option value="">Choose</option>
                {(servers.data ?? []).map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.slug}
                  </option>
                ))}
              </Select>
            </label>
            {text("mcp_tool", "The tool's name on that server")}
          </Step>
        )}
        <ErrorNotice error={propose.error} />
        <div className="flex items-center justify-between gap-3">
          <p className="text-sm text-muted">Next: an administrator approves it.</p>
          <Button type="submit" disabled={propose.isPending || f.name === ""}>
            Send for approval
          </Button>
        </div>
      </form>
    </SidePanel>
  );
}

const tone = { approved: "green", rejected: "red", pending: "gray" } as const;

function target(t: Tool): string {
  if (t.kind === "web" && t.url !== "") return `${t.method} ${t.url}${t.has_secret ? ` with ${t.auth_header}` : ""}`;
  if (t.kind === "mcp" && t.mcp_tool !== "") return `MCP tool ${t.mcp_tool}`;
  return "";
}

/** ToolsPage lists what a skill may do, and lets an administrator approve it. */
export function ToolsPage() {
  const tools = useTools();
  const me = useMe().data;
  const admin = me?.role === "admin";
  const decide = useDecideTool();
  const remove = useDeleteTool();
  const [removing, setRemoving] = useState<Tool | null>(null);
  const filter = useFilter(tools.data ?? [], "tools", (t) => `${t.name} ${t.kind} ${t.status} ${t.description}`);

  return (
    <section className="space-y-4">
      <PageHeader
        title="Skill tools"
        purpose="What a skill may do. A skill uses only the tools its SKILL.md lists under allowed-tools, and only approved ones. Built-in tools only read; model_comparison runs a benchmark that the key pays for."
        action={me?.role === "viewer" ? undefined : <Propose />}
      />
      <ErrorNotice error={tools.error ?? decide.error ?? remove.error} />
      {filter.bar}
      <Table aria-label="Tools">
        <THead>
          <TR>
            <TH>Name</TH>
            <TH>Kind</TH>
            <TH>What it does</TH>
            <TH>Status</TH>
            <TH>Actions</TH>
          </TR>
        </THead>
        <TBody>
          {filter.shown.map((t) => (
            <TR key={t.id}>
              <TD className="font-mono">{t.name}</TD>
              <TD>{t.kind === "builtin" ? "built in" : t.kind}</TD>
              <TD className="min-w-64">
                <p>{t.description}</p>
                {t.kind !== "builtin" && (
                  <>
                    <p className="font-mono text-xs break-all text-muted">{target(t)}</p>
                    <details className="text-xs">
                      <summary>Input schema</summary>
                      <pre className="whitespace-pre-wrap break-all">{t.input_schema}</pre>
                    </details>
                  </>
                )}
              </TD>
              <TD>
                <Badge tone={tone[t.status]}>{t.status}</Badge>
              </TD>
              <TD>
                {t.kind !== "builtin" && (
                  <div className="flex flex-wrap gap-2">
                    {admin && t.status !== "approved" && (
                      <Button type="button" variant="outline" size="sm" disabled={decide.isPending} onClick={() => decide.mutate({ tool: t, approve: true })}>
                        Approve {t.name}
                      </Button>
                    )}
                    {admin && t.status !== "rejected" && (
                      <Button type="button" variant="outline" size="sm" disabled={decide.isPending} onClick={() => decide.mutate({ tool: t, approve: false })}>
                        {t.status === "approved" ? "Withdraw" : "Reject"} {t.name}
                      </Button>
                    )}
                    {(admin || (t.proposed_by === me?.id && t.status !== "approved")) && (
                      <Button type="button" variant="outline" size="sm" onClick={() => setRemoving(t)}>
                        Delete {t.name}
                      </Button>
                    )}
                  </div>
                )}
              </TD>
            </TR>
          ))}
        </TBody>
      </Table>
      <ConfirmDialog
        open={removing !== null}
        title={`Delete ${removing?.name ?? ""}?`}
        description="Skills that list it can no longer use it."
        onCancel={() => setRemoving(null)}
        onConfirm={() => {
          if (removing) remove.mutate(removing.id);
          setRemoving(null);
        }}
      />
    </section>
  );
}
