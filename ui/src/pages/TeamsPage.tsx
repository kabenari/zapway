import { Link } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { useSaveTeam, useTeams } from "@/api/teamQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ScopeBudgets } from "@/components/ScopeBudgets";
import { ScopePolicy } from "@/components/ScopePolicy";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";
import { SidePanel, Step } from "@/components/SidePanel";
import { useFilter } from "@/components/FilterBar";

function CreateTeam({ label = "Create team", variant = "default" }: { label?: string; variant?: "default" | "outline" }) {
  const save = useSaveTeam();
  const [open, setOpen] = useState(false);
  const [slug, setSlug] = useState("");
  const [name, setName] = useState("");

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    save.mutate(
      { slug: slug.trim(), name: name.trim() },
      {
        onSuccess: () => {
          setSlug("");
          setName("");
          setOpen(false);
        },
      },
    );
  };

  return (
    <SidePanel open={open} onOpenChange={setOpen} title="Create team" trigger={<Button variant={variant}>{label}</Button>}>
      <form noValidate onSubmit={submit} className="space-y-6">
        <Step n={1} title="Name it">
          <div className="space-y-1">
            <Label htmlFor="t-slug">Team slug</Label>
            <Input id="t-slug" value={slug} onChange={(e) => setSlug(e.target.value)} />
          </div>
          <div className="space-y-1">
            <Label htmlFor="t-name">Team name (optional)</Label>
            <Input id="t-name" value={name} onChange={(e) => setName(e.target.value)} />
          </div>
        </Step>
        <ErrorNotice error={save.error} />
        <div className="flex items-center justify-between gap-3">
          <p className="text-sm text-muted">Next: add members and keys to it.</p>
          <Button type="submit" disabled={save.isPending || slug.trim() === ""}>
            Create team
          </Button>
        </div>
      </form>
    </SidePanel>
  );
}

/** TeamsPage lists and creates teams, and holds the organisation's budgets and policy. */
export function TeamsPage() {
  const q = useTeams();
  const filter = useFilter(q.data ?? [], "teams", (t) => `${t.name} ${t.slug}`);
  return (
    <section className="space-y-4">
      <PageHeader title="Teams" purpose="Groups of people and programs that share a budget and a policy." action={<CreateTeam />} />
      <ErrorNotice error={q.error} />
      {q.isSuccess && q.data.length === 0 && (
        <EmptyState title="No teams yet" action={<CreateTeam label="Create your first team" variant="outline" />}>
          A team groups people and service accounts, with a budget and policy of its own.
        </EmptyState>
      )}
      {filter.bar}
      {q.data && q.data.length > 0 && (
        <Table aria-label="Teams">
          <THead>
            <TR>
              <TH>Name</TH>
              <TH>Slug</TH>
            </TR>
          </THead>
          <TBody>
            {filter.shown.map((t) => (
              <TR key={t.id}>
                <TD>
                  <Link to="/teams/$teamId" params={{ teamId: t.id }} className="link font-medium">
                    {t.name}
                  </Link>
                </TD>
                <TD className="font-mono">{t.slug}</TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
      <h2 className="pt-4 text-lg font-semibold">Organisation budget</h2>
      <p className="text-sm text-muted">Every key spends from it.</p>
      <ScopeBudgets />
      <h2 className="pt-4 text-lg font-semibold">Organisation policy</h2>
      <ScopePolicy />
    </section>
  );
}
