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

function CreateTeam() {
  const save = useSaveTeam();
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
        },
      },
    );
  };

  return (
    <form noValidate onSubmit={submit} className="flex flex-wrap items-end gap-3">
      <div className="space-y-1">
        <Label htmlFor="t-slug">Team slug</Label>
        <Input id="t-slug" value={slug} onChange={(e) => setSlug(e.target.value)} />
      </div>
      <div className="space-y-1">
        <Label htmlFor="t-name">Team name (optional)</Label>
        <Input id="t-name" value={name} onChange={(e) => setName(e.target.value)} />
      </div>
      <Button type="submit" disabled={save.isPending || slug.trim() === ""}>
        Create team
      </Button>
      <ErrorNotice error={save.error} />
    </form>
  );
}

/** TeamsPage lists and creates teams, and holds the organisation's budgets and policy. */
export function TeamsPage() {
  const q = useTeams();
  return (
    <section className="space-y-4">
      <h1 className="text-xl font-semibold">Teams</h1>
      <CreateTeam />
      <ErrorNotice error={q.error} />
      {q.isSuccess && q.data.length === 0 && <p className="text-slate-600">No teams yet.</p>}
      {q.data && q.data.length > 0 && (
        <Table aria-label="Teams">
          <THead>
            <TR>
              <TH>Name</TH>
              <TH>Slug</TH>
            </TR>
          </THead>
          <TBody>
            {q.data.map((t) => (
              <TR key={t.id}>
                <TD>
                  <Link to="/teams/$teamId" params={{ teamId: t.id }} className="font-medium underline">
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
      <p className="text-sm text-slate-600">Every key spends from it.</p>
      <ScopeBudgets />
      <h2 className="pt-4 text-lg font-semibold">Organisation policy</h2>
      <ScopePolicy />
    </section>
  );
}
