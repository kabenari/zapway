import { Link } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import {
  type ServiceAccount,
  useCreateServiceAccount,
  useDeleteServiceAccount,
  useServiceAccounts,
  useUpdateServiceAccount,
} from "@/api/serviceAccountQueries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { SidePanel, Step } from "@/components/SidePanel";

function AccountRow({ a }: { a: ServiceAccount }) {
  const update = useUpdateServiceAccount();
  const del = useDeleteServiceAccount();
  const [confirming, setConfirming] = useState(false);
  return (
    <TR>
      <TD>
        <Link to="/service-accounts/$accountId" params={{ accountId: a.id }} className="link">
          {a.name}
        </Link>
      </TD>
      <TD>
        <Badge tone={a.disabled ? "gray" : "green"}>{a.disabled ? "Disabled" : "Active"}</Badge>
      </TD>
      <TD className="space-x-2 whitespace-nowrap">
        <Button
          variant="outline"
          size="sm"
          aria-label={`${a.disabled ? "Enable" : "Disable"} ${a.name}`}
          disabled={update.isPending}
          onClick={() => update.mutate({ id: a.id, disabled: !a.disabled })}
        >
          {a.disabled ? "Enable" : "Disable"}
        </Button>
        <Button variant="outline" size="sm" aria-label={`Delete ${a.name}`} onClick={() => setConfirming(true)}>
          Delete
        </Button>
        <ConfirmDialog
          open={confirming}
          title={`Delete service account ${a.name}?`}
          description="Its budgets and policy are removed. An account that still has keys cannot be deleted."
          pending={del.isPending}
          onCancel={() => setConfirming(false)}
          onConfirm={() => del.mutate(a.id, { onSettled: () => setConfirming(false) })}
        />
        <ErrorNotice error={update.error ?? del.error} />
      </TD>
    </TR>
  );
}

/** ServiceAccounts lists and creates a team's non-human identities. */
export function ServiceAccounts({ teamId }: { teamId: string }) {
  const q = useServiceAccounts();
  const create = useCreateServiceAccount();
  const [name, setName] = useState("");
  const [open, setOpen] = useState(false);
  const rows = q.data?.filter((a) => a.team_id === teamId) ?? [];

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    create.mutate({ team_id: teamId, name: name.trim() }, {
      onSuccess: () => {
        setName("");
        setOpen(false);
      },
    });
  };

  return (
    <>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="text-lg font-semibold">Service accounts</h2>
        <SidePanel
          open={open}
          onOpenChange={setOpen}
          title="Create service account"
          trigger={<Button variant="outline">New service account</Button>}
        >
          <form noValidate onSubmit={submit} className="space-y-6">
            <Step n={1} title="Name it">
              <div className="space-y-1">
                <Label htmlFor="sa-name">Service account name</Label>
                <Input id="sa-name" value={name} onChange={(e) => setName(e.target.value)} />
              </div>
            </Step>
            <ErrorNotice error={create.error} />
            <div className="flex items-center justify-between gap-3">
              <p className="text-sm text-muted">Next: open it and create its key.</p>
              <Button type="submit" disabled={name.trim() === "" || create.isPending}>
                Create service account
              </Button>
            </div>
          </form>
        </SidePanel>
      </div>
      <p className="text-sm text-muted">Identities for programs. They cannot sign in, and their keys keep working when a person leaves.</p>
      {q.isSuccess && rows.length === 0 && <p className="text-sm text-muted">No service accounts yet. Press New service account.</p>}
      <ErrorNotice error={q.error ?? create.error} />
      {rows.length > 0 && (
        <Table aria-label="Service accounts">
          <THead>
            <TR>
              <TH>Name</TH>
              <TH>Status</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {rows.map((a) => (
              <AccountRow key={a.id} a={a} />
            ))}
          </TBody>
        </Table>
      )}
    </>
  );
}
