import { type FormEvent, useState } from "react";
import {
  useCreateMCPServer,
  useDeleteMCPServer,
  useKeyMCPServers,
  useMCPServers,
  useSetKeyMCPServers,
  useSetMCPServerEnabled,
  type MCPServer,
} from "@/api/mcpQueries";
import { usePlaygroundKeys } from "@/api/playground";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { MCPTryTools } from "@/components/MCPTryTools";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const empty = { slug: "", url: "", auth_header: "", secret: "" };

function Register() {
  const create = useCreateMCPServer();
  const [form, setForm] = useState(empty);
  const field = (name: keyof typeof empty, label: string, type = "text") => (
    <div className="space-y-1">
      <Label htmlFor={`mcp-${name}`}>{label}</Label>
      <Input id={`mcp-${name}`} type={type} autoComplete="off" value={form[name]} onChange={(e) => setForm({ ...form, [name]: e.target.value })} />
    </div>
  );

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    create.mutate(
      {
        slug: form.slug.trim(),
        url: form.url.trim(),
        ...(form.secret !== "" && { secret: form.secret, auth_header: form.auth_header.trim() }),
      },
      { onSuccess: () => setForm(empty) },
    );
  };

  return (
    <form noValidate onSubmit={submit} aria-label="Register server" className="flex flex-wrap items-end gap-3">
      {field("slug", "Short name")}
      {field("url", "Server URL")}
      {field("auth_header", "Credential header (default Authorization)")}
      {field("secret", "Credential, for example Bearer and a token", "password")}
      <Button type="submit" disabled={create.isPending || form.slug === "" || form.url === ""}>
        Register server
      </Button>
      <ErrorNotice error={create.error} />
    </form>
  );
}

function Servers({ servers }: { servers: MCPServer[] }) {
  const enable = useSetMCPServerEnabled();
  const remove = useDeleteMCPServer();
  const [removing, setRemoving] = useState<MCPServer | null>(null);
  return (
    <>
      <ErrorNotice error={enable.error ?? remove.error} />
      <Table aria-label="MCP servers">
        <THead>
          <TR>
            <TH>Name</TH>
            <TH>URL</TH>
            <TH>Credential</TH>
            <TH>Enabled</TH>
            <TH>Actions</TH>
          </TR>
        </THead>
        <TBody>
          {servers.map((s) => (
            <TR key={s.id}>
              <TD className="font-mono">{s.slug}</TD>
              <TD className="break-all font-mono">{s.url}</TD>
              <TD>{s.has_secret ? "stored" : "none"}</TD>
              <TD>
                <input
                  type="checkbox"
                  aria-label={`Enable ${s.slug}`}
                  checked={s.enabled}
                  onChange={(e) => enable.mutate({ id: s.id, enabled: e.target.checked })}
                />
              </TD>
              <TD>
                <Button type="button" onClick={() => setRemoving(s)}>
                  Delete {s.slug}
                </Button>
              </TD>
            </TR>
          ))}
        </TBody>
      </Table>
      <ConfirmDialog
        open={removing !== null}
        title={`Delete ${removing?.slug ?? ""}?`}
        description="Every key loses access to this server."
        onCancel={() => setRemoving(null)}
        onConfirm={() => {
          if (removing) remove.mutate(removing.id);
          setRemoving(null);
        }}
      />
    </>
  );
}

function Grants({ keyId, servers }: { keyId: string; servers: MCPServer[] }) {
  const granted = useKeyMCPServers(keyId);
  const save = useSetKeyMCPServers(keyId);
  const ids = granted.data?.map((s) => s.id) ?? [];
  return (
    <fieldset className="space-y-1" disabled={!granted.data || save.isPending}>
      <legend className="text-sm font-medium">Servers this key may use</legend>
      {servers.map((s) => (
        <label key={s.id} className="flex items-center gap-2 text-sm">
          <input
            type="checkbox"
            checked={ids.includes(s.id)}
            onChange={(e) => save.mutate(e.target.checked ? [...ids, s.id] : ids.filter((id) => id !== s.id))}
          />
          {s.slug}
        </label>
      ))}
      <ErrorNotice error={granted.error ?? save.error} />
    </fieldset>
  );
}

/** MCPPage registers remote MCP servers, gives keys access and tries tools. */
export function MCPPage() {
  const servers = useMCPServers();
  const keys = usePlaygroundKeys();
  const [keyId, setKeyId] = useState("");
  return (
    <section className="space-y-4">
      <h1 className="text-xl font-semibold">MCP servers</h1>
      <p className="text-sm text-slate-600">
        Clients connect to <code>/mcp</code> on the gateway with their virtual key. A server's credential stays in the gateway.
      </p>
      <Register />
      <ErrorNotice error={servers.error} />
      {servers.data?.length === 0 && <p className="text-slate-600">No MCP servers yet.</p>}
      {servers.data && servers.data.length > 0 && (
        <>
          <Servers servers={servers.data} />
          <h2 className="pt-4 text-lg font-semibold">Access</h2>
          <label className="flex w-fit flex-col gap-1 text-sm">
            Key
            <select className="rounded-md border border-slate-300 bg-white px-2 py-1" value={keyId} onChange={(e) => setKeyId(e.target.value)}>
              <option value="">Choose</option>
              {(keys.data ?? []).map((k) => (
                <option key={k.id} value={k.id}>
                  {k.name}
                </option>
              ))}
            </select>
          </label>
          {keyId !== "" && <Grants key={keyId} keyId={keyId} servers={servers.data} />}
          <h2 className="pt-4 text-lg font-semibold">Try tools</h2>
          <MCPTryTools />
        </>
      )}
    </section>
  );
}
