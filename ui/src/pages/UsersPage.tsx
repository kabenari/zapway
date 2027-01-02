import { type FormEvent, useState } from "react";
import { useResetUserTwoStep } from "@/api/lockdown";
import { useMe } from "@/api/queries";
import { type Account, type UserPatch, useCreateUser, useDeleteUser, useUpdateUser, useUsers } from "@/api/teamQueries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { PageHeader } from "@/components/PageHeader";
import { SidePanel, Step } from "@/components/SidePanel";
import { useFilter } from "@/components/FilterBar";

type Role = Account["role"];
const roles: Role[] = ["admin", "member", "viewer"];
const badPassword = (p: string) => (p.length < 12 || p.length > 256 ? "The password needs 12 to 256 characters." : undefined);

function RoleSelect({ value, onChange }: { value: Role; onChange: (r: Role) => void }) {
  return (
    <div className="space-y-1">
      <Label htmlFor="u-role">Role</Label>
      <Select id="u-role" value={value} onChange={(e) => onChange(e.target.value as Role)}>
        {roles.map((r) => (
          <option key={r} value={r}>
            {r}
          </option>
        ))}
      </Select>
      <p className="text-xs text-muted">Only admins can use this web UI.</p>
    </div>
  );
}

// Mounted only while open, so closing it drops the typed password.
function CreateDialog({ onClose }: { onClose: () => void }) {
  const create = useCreateUser();
  const [email, setEmail] = useState("");
  const [name, setName] = useState("");
  const [role, setRole] = useState<Role>("member");
  const [password, setPassword] = useState("");
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const invalid = email.trim() === "" || name.trim() === "" ? "Enter an email and a name." : badPassword(password);
    setProblem(invalid);
    if (!invalid) create.mutate({ email: email.trim(), name: name.trim(), role, password }, { onSuccess: onClose });
  };

  return (
    <SidePanel open onOpenChange={(o) => !o && onClose()} title="Create user" description="Give the user this password; they can change it after signing in.">
        <form noValidate onSubmit={submit} className="space-y-6">
          <Step n={1} title="Who they are">
          <div className="space-y-1">
            <Label htmlFor="u-email">Email</Label>
            <Input id="u-email" type="email" autoComplete="off" value={email} onChange={(e) => setEmail(e.target.value)} />
          </div>
          <div className="space-y-1">
            <Label htmlFor="u-name">Name</Label>
            <Input id="u-name" autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          </Step>
          <Step n={2} title="What they may do">
          <RoleSelect value={role} onChange={setRole} />
          <div className="space-y-1">
            <Label htmlFor="u-password">Password</Label>
            <Input id="u-password" type="password" autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} />
          </div>
          </Step>
          {problem && <Alert>{problem}</Alert>}
          <ErrorNotice error={create.error} />
          <div className="flex justify-end">
            <Button type="submit" disabled={create.isPending}>
              Create
            </Button>
          </div>
        </form>
    </SidePanel>
  );
}

function EditDialog({ user, self, onClose }: { user: Account; self: boolean; onClose: () => void }) {
  const update = useUpdateUser();
  const [name, setName] = useState(user.name);
  const [role, setRole] = useState<Role>(user.role);
  const [disabled, setDisabled] = useState(user.disabled);
  const [password, setPassword] = useState("");
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const invalid = name.trim() === "" ? "Enter a name." : password !== "" ? badPassword(password) : undefined;
    setProblem(invalid);
    if (invalid) return;
    const body: UserPatch = {
      ...(name.trim() !== user.name ? { name: name.trim() } : {}),
      ...(role !== user.role ? { role } : {}),
      ...(disabled !== user.disabled ? { disabled } : {}),
      ...(password !== "" ? { password } : {}),
    };
    update.mutate({ id: user.id, body }, { onSuccess: onClose });
  };

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogTitle>Edit {user.email}</DialogTitle>
        <DialogDescription>
          {self
            ? "Change your own password with the button in the header. Another admin changes your role."
            : "Disabling the user or setting a password signs them out."}
        </DialogDescription>
        <form noValidate onSubmit={submit} className="space-y-3">
          <div className="space-y-1">
            <Label htmlFor="u-name">Name</Label>
            <Input id="u-name" autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          {!self && (
            <>
              <RoleSelect value={role} onChange={setRole} />
              <div className="space-y-1">
                <Label htmlFor="u-password">New password (optional)</Label>
                <Input
                  id="u-password"
                  type="password"
                  autoComplete="new-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>
              <label className="flex items-center gap-2 text-sm">
                <input type="checkbox" checked={disabled} onChange={(e) => setDisabled(e.target.checked)} />
                Disabled: cannot sign in
              </label>
              {disabled && <p className="text-xs text-muted">Their API keys keep working. Disable those on the Keys page.</p>}
            </>
          )}
          {problem && <Alert>{problem}</Alert>}
          <ErrorNotice error={update.error} />
          <div className="flex justify-end">
            <Button type="submit" disabled={update.isPending}>
              Save
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function UserRow({ user, self }: { user: Account; self: boolean }) {
  const del = useDeleteUser();
  const [editing, setEditing] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const reset = useResetUserTwoStep();
  const [resetting, setResetting] = useState(false);
  return (
    <TR>
      <TD className="font-medium">{user.email}</TD>
      <TD>{user.name}</TD>
      <TD>{user.role}</TD>
      <TD>
        <Badge tone={user.disabled ? "gray" : "green"}>{user.disabled ? "Disabled" : "Active"}</Badge>
        {user.two_step && <span className="ml-1 text-xs text-muted">two-step</span>}
      </TD>
      <TD className="space-x-2 whitespace-nowrap">
        <Button variant="outline" size="sm" aria-label={`Edit ${user.email}`} onClick={() => setEditing(true)}>
          Edit
        </Button>
        {!self && (
          <Button variant="outline" size="sm" aria-label={`Delete ${user.email}`} onClick={() => setConfirming(true)}>
            Delete
          </Button>
        )}
        {!self && user.two_step && (
          <Button variant="outline" size="sm" aria-label={`Reset two-step login of ${user.email}`} onClick={() => setResetting(true)}>
            Reset two-step
          </Button>
        )}
        <ConfirmDialog
          open={resetting}
          title={`Reset two-step login of ${user.email}?`}
          description="Use this when they lost their phone and recovery codes. They are signed out, and sign in with the password alone."
          confirmLabel="Reset"
          pending={reset.isPending}
          onCancel={() => setResetting(false)}
          onConfirm={() => reset.mutate(user.id, { onSettled: () => setResetting(false) })}
        />
        <ErrorNotice error={reset.error} />
        {editing && <EditDialog user={user} self={self} onClose={() => setEditing(false)} />}
        <ConfirmDialog
          open={confirming}
          title={`Delete user ${user.email}?`}
          description="This cannot be undone. A user who still owns keys cannot be deleted."
          pending={del.isPending}
          onCancel={() => setConfirming(false)}
          onConfirm={() => del.mutate(user.id, { onSettled: () => setConfirming(false) })}
        />
        <ErrorNotice error={del.error} />
      </TD>
    </TR>
  );
}

/** UsersPage lists users and creates, edits and deletes them. */
export function UsersPage() {
  const q = useUsers();
  const me = useMe();
  const [creating, setCreating] = useState(false);
  const filter = useFilter(q.data ?? [], "users", (u) => `${u.email} ${u.name} ${u.role}`);
  return (
    <section className="space-y-4">
      <PageHeader
        title="Users"
        purpose="The people who can sign in, and what each may do."
        action={<Button onClick={() => setCreating(true)}>Create user</Button>}
      />
      {creating && <CreateDialog onClose={() => setCreating(false)} />}
      <ErrorNotice error={q.error} />
      {filter.bar}
      {q.data && (
        <Table aria-label="Users">
          <THead>
            <TR>
              <TH>Email</TH>
              <TH>Name</TH>
              <TH>Role</TH>
              <TH>Status</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {filter.shown.map((u) => (
              <UserRow key={u.id} user={u} self={u.id === me.data?.id} />
            ))}
          </TBody>
        </Table>
      )}
    </section>
  );
}
