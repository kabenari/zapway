import { Link } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { type Key, useCreateKey, useDeleteKey, useKeys, useMe, useUpdateKey } from "@/api/queries";
import { useServiceAccounts } from "@/api/serviceAccountQueries";
import { useConfigs } from "@/api/wi24Queries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { NoLimit } from "@/components/fields";
import { KeySettings } from "@/components/KeySettings";
import { PolicyCards } from "@/components/PolicyCards";
import { SecretOnce } from "@/components/SecretOnce";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";
import { SidePanel, Step } from "@/components/SidePanel";
import { SetupNext } from "@/components/SetupGuide";
import { useFilter } from "@/components/FilterBar";

type Status = "Active" | "Disabled" | "Expired";

/** keyStatus is computed in the browser from disabled and expires_at. */
function keyStatus(k: Key, now: number): Status {
  if (k.disabled) return "Disabled";
  if (k.expires_at && Date.parse(k.expires_at) <= now) return "Expired";
  return "Active";
}

const tone = { Active: "green", Disabled: "gray", Expired: "red" } as const;
const fmt = (iso: string | null) => (iso ? new Date(iso).toLocaleString() : "Never");

function KeyRow({ k, me, now, readOnly }: { k: Key; me: string | undefined; now: number; readOnly: boolean }) {
  const update = useUpdateKey();
  const del = useDeleteKey();
  const accounts = useServiceAccounts();
  const [confirming, setConfirming] = useState(false);
  const status = keyStatus(k, now);
  return (
    <TR>
      <TD className="font-medium">
        <Link className="link" to="/keys/$keyId" params={{ keyId: k.id }}>
          {k.name}
        </Link>
      </TD>
      <TD className="font-mono">{k.prefix}</TD>
      <TD>
        {k.service_account_id
          ? `${accounts.data?.find((a) => a.id === k.service_account_id)?.name ?? k.service_account_id} (service account)`
          : k.user_id === null
            ? ""
            : k.user_id === me
              ? "you"
              : k.user_id}
      </TD>
      <TD>
        <Badge tone={tone[status]}>{status}</Badge>
        {!k.has_limits && (
          <Badge tone="red" className="ml-1">
            No limits: refused
          </Badge>
        )}
      </TD>
      <TD>{fmt(k.expires_at)}</TD>
      <TD>{fmt(k.created_at)}</TD>
      {!readOnly && (
        <TD className="space-x-2 whitespace-nowrap">
          <KeySettings k={k} />
          <Button
            variant="outline"
            size="sm"
            aria-label={`${k.disabled ? "Enable" : "Disable"} ${k.name}`}
            disabled={update.isPending}
            onClick={() => update.mutate({ id: k.id, body: { disabled: !k.disabled } })}
          >
            {k.disabled ? "Enable" : "Disable"}
          </Button>
          <Button variant="outline" size="sm" aria-label={`Delete ${k.name}`} onClick={() => setConfirming(true)}>
            Delete
          </Button>
          <ConfirmDialog
            open={confirming}
            title={`Delete key ${k.name}?`}
            description="Clients using this key stop working. This cannot be undone."
            pending={del.isPending}
            onCancel={() => setConfirming(false)}
            onConfirm={() => del.mutate(k.id, { onSuccess: () => setConfirming(false) })}
          />
          <ErrorNotice error={update.error} />
        </TD>
      )}
    </TR>
  );
}

export function CreateKeyDialog({
  teamId,
  accountId,
  label = "Create key",
  variant = "default",
}: {
  teamId?: string;
  accountId?: string;
  label?: string;
  variant?: "default" | "outline";
}) {
  const create = useCreateKey();
  const configs = useConfigs();
  const [configId, setConfigId] = useState("");
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [expiry, setExpiry] = useState("");
  const [neverExpires, setNeverExpires] = useState(false);
  const [policyId, setPolicyId] = useState("");
  const [problem, setProblem] = useState<string>();
  // The plaintext lives only here. Closing the dialog drops it.
  const [plaintext, setPlaintext] = useState<string>();

  const close = () => {
    setPlaintext(undefined);
    create.reset();
  };

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const n = name.trim();
    if (n === "") return setProblem("Enter a name.");
    if (n.length > 120) return setProblem("The name is at most 120 characters.");
    if (policyId === "") return setProblem("Pick a policy.");
    let expires_at: string | null = null;
    if (!neverExpires) {
      if (expiry === "") return setProblem("Expiry: pick a date, or tick No limit.");
      const t = new Date(expiry);
      if (Number.isNaN(t.getTime())) return setProblem("The expiry is not a valid date.");
      expires_at = t.toISOString();
    }
    create.mutate(
      { name: n, policy_id: policyId, expires_at, ...(configId ? { config_id: configId } : {}), ...(teamId ? { team_id: teamId } : {}), ...(accountId ? { service_account_id: accountId } : {}) },
      {
        onSuccess: (k) => {
          setPlaintext(k.key);
          setOpen(false);
          setName("");
          setExpiry("");
          setNeverExpires(false);
          setPolicyId("");
          setConfigId("");
        },
      },
    );
  };

  return (
    <>
      <SidePanel
        open={open}
        onOpenChange={(o) => {
          setOpen(o);
          if (!o) {
            setProblem(undefined);
            create.reset();
          }
        }}
        title="Create key"
        description={`The key is shown once, right after it is created.${
          accountId ? " It belongs to the service account; the account's, team's and organisation's budgets apply to it too." : ""
        }${teamId ? " It belongs to the team, and the team's and organisation's budgets apply to it too." : ""}`}
        trigger={<Button variant={variant}>{label}</Button>}
      >
          <form noValidate onSubmit={submit} className="space-y-6">
            <Step n={1} title="Name it">
            <div className="space-y-1">
              <Label htmlFor="k-name">Name</Label>
              <Input id="k-name" value={name} onChange={(e) => setName(e.target.value)} />
            </div>
            <div className="space-y-1">
              <Label htmlFor="k-expiry">Expires</Label>
              <Input
                id="k-expiry"
                type="datetime-local"
                disabled={neverExpires}
                value={expiry}
                onChange={(e) => setExpiry(e.target.value)}
              />
              <NoLimit what="expiry" checked={neverExpires} onChange={setNeverExpires} />
            </div>
            </Step>
            <Step n={2} title="Pick a policy">
            <PolicyCards value={policyId} onChange={setPolicyId} />
            {(configs.data?.length ?? 0) > 0 && (
              <div className="space-y-1">
                <Label htmlFor="k-config">Routing config (optional)</Label>
                <Select id="k-config" value={configId} onChange={(e) => setConfigId(e.target.value)}>
                  <option value="">None</option>
                  {configs.data?.map((c) => (
                    <option key={c.id} value={c.id}>
                      {c.name}
                    </option>
                  ))}
                </Select>
              </div>
            )}
            </Step>
            {problem && <Alert>{problem}</Alert>}
            <ErrorNotice error={create.error} />
            <div className="flex items-center justify-between gap-3">
              <p className="text-sm text-muted">Next: copy the key, then send a request with it.</p>
              <Button type="submit" disabled={create.isPending}>
                Create
              </Button>
            </div>
          </form>
      </SidePanel>
      {plaintext !== undefined && <SecretOnce secret={plaintext} onClose={close} />}
    </>
  );
}

/** KeyTable lists keys with their settings, disable and delete actions. */
export function KeyTable({ label, rows, me, now, readOnly = false }: { label: string; rows: Key[]; me: string | undefined; now: number; readOnly?: boolean }) {
  return (
    <Table aria-label={label}>
      <THead>
        <TR>
          <TH>Name</TH>
          <TH>Prefix</TH>
          <TH>Owner</TH>
          <TH>Status</TH>
          <TH>Expires</TH>
          <TH>Created</TH>
          {!readOnly && <TH>Actions</TH>}
        </TR>
      </THead>
      <TBody>
        {rows.map((k) => (
          <KeyRow key={k.id} k={k} me={me} now={now} readOnly={readOnly} />
        ))}
      </TBody>
    </Table>
  );
}

/** KeysPage lists virtual keys and creates, disables and deletes them. */
export function KeysPage() {
  const q = useKeys();
  const me = useMe();
  const admin = me.data?.role === "admin";
  const rows = q.data?.pages.flatMap((p) => p.data) ?? [];
  const filter = useFilter(rows, "keys", (k) => `${k.name} ${k.prefix} ${keyStatus(k, q.dataUpdatedAt)}`, q.hasNextPage);
  return (
    <section className="space-y-4">
      <PageHeader
        title="Keys"
        purpose="What your programs send instead of a provider's key. Each has its own limits."
        action={admin ? <CreateKeyDialog /> : undefined}
      />
      <SetupNext />
      <ErrorNotice error={q.error} />
      {q.isSuccess &&
        rows.length === 0 &&
        (admin ? (
          <EmptyState title="No keys yet" action={<CreateKeyDialog label="Create your first key" variant="outline" />}>
            Create one for your first client.
          </EmptyState>
        ) : (
          <EmptyState
            title="No keys yet"
            action={
              <Button asChild variant="outline">
                <Link to="/skills">Browse skills</Link>
              </Button>
            }
          >
            An administrator creates keys: ask one for a key of your own.
          </EmptyState>
        ))}
      {filter.bar}
      {rows.length > 0 && (
        <KeyTable label="Keys" rows={filter.shown} me={me.data?.id} now={q.dataUpdatedAt} readOnly={!admin} />
      )}
      {q.hasNextPage && (
        <Button variant="outline" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
          Load more
        </Button>
      )}
    </section>
  );
}
