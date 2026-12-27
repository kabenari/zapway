import { useNavigate, useParams } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { useMe } from "@/api/queries";
import {
  type Team,
  useAddMember,
  useDeleteTeam,
  useMembers,
  useRemoveMember,
  useSaveTeam,
  useTeam,
  useTeamKeys,
  useUsers,
} from "@/api/teamQueries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ScopeBudgets } from "@/components/ScopeBudgets";
import { ScopePolicy } from "@/components/ScopePolicy";
import { ServiceAccounts } from "@/components/ServiceAccounts";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { CreateKeyDialog, KeyTable } from "@/pages/KeysPage";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";

function TeamHeader({ team }: { team: Team }) {
  const save = useSaveTeam();
  const del = useDeleteTeam();
  const navigate = useNavigate();
  const [slug, setSlug] = useState(team.slug);
  const [name, setName] = useState(team.name);
  const [confirming, setConfirming] = useState(false);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    save.mutate({ id: team.id, slug: slug.trim(), name: name.trim() });
  };

  return (
    <>
      <PageHeader title={`Team ${team.name}`} purpose="Its members, keys, service accounts, budget and policy." />
      <form noValidate onSubmit={submit} className="flex flex-wrap items-end gap-3">
        <div className="space-y-1">
          <Label htmlFor="td-slug">Slug</Label>
          <Input id="td-slug" value={slug} onChange={(e) => setSlug(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="td-name">Name</Label>
          <Input id="td-name" value={name} onChange={(e) => setName(e.target.value)} />
        </div>
        <Button type="submit" variant="outline" disabled={save.isPending}>
          Rename
        </Button>
        <Button variant="outline" onClick={() => setConfirming(true)}>
          Delete team
        </Button>
      </form>
      <ErrorNotice error={save.error ?? del.error} />
      <ConfirmDialog
        open={confirming}
        title={`Delete team ${team.name}?`}
        description="Its memberships, budgets and policy are removed. A team that still owns keys cannot be deleted."
        pending={del.isPending}
        onCancel={() => setConfirming(false)}
        onConfirm={() =>
          del.mutate(team.id, {
            onSuccess: () => void navigate({ to: "/teams" }),
            onSettled: () => setConfirming(false),
          })
        }
      />
    </>
  );
}

function Members({ teamId }: { teamId: string }) {
  const members = useMembers(teamId);
  const users = useUsers();
  const add = useAddMember(teamId);
  const remove = useRemoveMember(teamId);
  const [userId, setUserId] = useState("");
  const candidates = users.data?.filter((u) => !members.data?.some((m) => m.user_id === u.id)) ?? [];

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    add.mutate(userId, { onSuccess: () => setUserId("") });
  };

  return (
    <>
      <form noValidate onSubmit={submit} className="flex items-end gap-3">
        <div className="space-y-1">
          <Label htmlFor="td-user">User</Label>
          <Select id="td-user" value={userId} onChange={(e) => setUserId(e.target.value)}>
            <option value="">Pick a user</option>
            {candidates.map((u) => (
              <option key={u.id} value={u.id}>
                {u.email}
              </option>
            ))}
          </Select>
        </div>
        <Button type="submit" variant="outline" disabled={userId === "" || add.isPending}>
          Add member
        </Button>
      </form>
      <ErrorNotice error={members.error ?? users.error ?? add.error ?? remove.error} />
      {members.data && members.data.length === 0 && <p className="text-sm text-muted">No members yet. Pick a user above and press Add member.</p>}
      {members.data && members.data.length > 0 && (
        <Table aria-label="Members">
          <THead>
            <TR>
              <TH>Email</TH>
              <TH>Name</TH>
              <TH>Role</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {members.data.map((m) => (
              <TR key={m.user_id}>
                <TD>{m.email}</TD>
                <TD>{m.name}</TD>
                <TD>{users.data?.find((u) => u.id === m.user_id)?.role}</TD>
                <TD>
                  <Button
                    variant="outline"
                    size="sm"
                    aria-label={`Remove ${m.email}`}
                    disabled={remove.isPending}
                    onClick={() => remove.mutate(m.user_id)}
                  >
                    Remove
                  </Button>
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
    </>
  );
}

function TeamKeys({ teamId }: { teamId: string }) {
  const q = useTeamKeys(teamId);
  const me = useMe();
  return (
    <>
      <div className="flex items-center justify-between">
        <h2 className="text-lg font-semibold">Keys</h2>
        <CreateKeyDialog teamId={teamId} />
      </div>
      <ErrorNotice error={q.error} />
      {q.isSuccess && q.data.length === 0 && (
        <EmptyState title="This team has no keys yet" action={<CreateKeyDialog teamId={teamId} label="Create a team key" variant="outline" />} />
      )}
      {q.data && q.data.length > 0 && <KeyTable label="Team keys" rows={q.data} me={me.data?.id} now={q.dataUpdatedAt} />}
    </>
  );
}

/** TeamDetailPage manages one team: its members, keys, budgets and policy. */
export function TeamDetailPage() {
  const { teamId } = useParams({ from: "/app/teams/$teamId" });
  const team = useTeam(teamId);
  if (team.error) return <ErrorNotice error={team.error} />;
  if (!team.data) return <p>Loading…</p>;
  // Keyed by team, so no draft survives a move to another one.
  return (
    <section key={teamId} className="space-y-4">
      <TeamHeader team={team.data} />
      <h2 className="text-lg font-semibold">Members</h2>
      <Members teamId={teamId} />
      <TeamKeys teamId={teamId} />
      <ServiceAccounts teamId={teamId} />
      <h2 className="pt-4 text-lg font-semibold">Team budget</h2>
      <p className="text-sm text-muted">All keys of this team spend from it, on top of their own limits.</p>
      <ScopeBudgets teamId={teamId} />
      <h2 className="pt-4 text-lg font-semibold">Team policy</h2>
      <ScopePolicy teamId={teamId} />
    </section>
  );
}
