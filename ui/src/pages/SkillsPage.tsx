import { type ChangeEvent, type FormEvent, useState } from "react";
import { createSkill, importSkill, useSkills, useSkillWrite } from "@/api/skillQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/fields";
import { SkillDetail } from "@/components/SkillDetail";
import { DefaultSkills } from "@/components/DefaultSkills";
import { Button } from "@/components/ui/button";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";
import { SidePanel, Step } from "@/components/SidePanel";
import { useFilter } from "@/components/FilterBar";

const template = "---\nname: my-skill\ndescription: What it does and when to use it.\n---\n\nWrite the instructions here.\n";

/** base64 reads a file as the API takes it. */
async function base64(file: File): Promise<string> {
  const bytes = new Uint8Array(await file.arrayBuffer());
  let s = "";
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s);
}

/** SkillsPage is the skills library: write, import and open skills. */
export function SkillsPage() {
  const skills = useSkills();
  const create = useSkillWrite(createSkill);
  const upload = useSkillWrite(importSkill);
  const [text, setText] = useState(template);
  const [writing, setWriting] = useState(false);
  const [open, setOpen] = useState("");

  const filter = useFilter(skills.data ?? [], "skills", (s) => `${s.name} ${s.description} ${s.latest_status}`);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    create.mutate(text, {
      onSuccess: (s) => {
        setWriting(false);
        setText(template);
        if (s) setOpen(s.id);
      },
    });
  };
  const pick = async (ev: ChangeEvent<HTMLInputElement>) => {
    const file = ev.target.files?.[0];
    ev.target.value = "";
    if (file) upload.mutate(await base64(file), { onSuccess: (s) => s && setOpen(s.id) });
  };

  return (
    <section className="space-y-4">
      <PageHeader
        title="Skills"
        purpose="Instructions in the Agent Skills format. An administrator approves a version before others see it. Scripts are kept and never run."
        action={
          <Button type="button" onClick={() => setWriting(true)}>
            New skill
          </Button>
        }
      />
      <label className="flex w-fit max-w-full flex-col gap-1 text-sm">
        Import a zip
        <input type="file" accept=".zip,application/zip" onChange={(e) => void pick(e)} />
      </label>
      <ErrorNotice error={upload.error} />
      <SidePanel wide open={writing} onOpenChange={setWriting} title="New skill">
        <form noValidate onSubmit={submit} aria-label="New skill" className="space-y-4">
          <Step n={1} title="Write its name, description and instructions">
            <label className="flex flex-col gap-1 text-sm">
              New SKILL.md
              <textarea className={`${textarea} font-mono`} rows={14} value={text} onChange={(e) => setText(e.target.value)} />
            </label>
          </Step>
          <ErrorNotice error={create.error} />
          <div className="flex items-center justify-between gap-3">
            <p className="text-sm text-muted">Next: test it, then ask for approval.</p>
            <Button type="submit" disabled={create.isPending}>
              Create skill
            </Button>
          </div>
        </form>
      </SidePanel>
      <ErrorNotice error={skills.error} />
      {skills.data?.length === 0 && (
        <EmptyState
          title="No skills yet"
          action={
            <Button variant="outline" onClick={() => setWriting(true)}>
              Write your first skill
            </Button>
          }
        />
      )}
      {filter.bar}
      {skills.data && skills.data.length > 0 && (
        <Table aria-label="Skills">
          <THead>
            <TR>
              <TH>Name</TH>
              <TH>Description</TH>
              <TH>Shared version</TH>
              <TH>Latest</TH>
            </TR>
          </THead>
          <TBody>
            {filter.shown.map((s) => (
              <TR key={s.id}>
                <TD>
                  <button type="button" className="link font-mono" onClick={() => setOpen(s.id)}>
                    {s.name}
                  </button>
                </TD>
                <TD>{s.description}</TD>
                <TD>{s.approved_version === 0 ? "none" : s.approved_version}</TD>
                <TD>
                  {s.latest_version} ({s.latest_status})
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
      <DefaultSkills
        onOpen={setOpen}
        onCopy={(md) => {
          setText(md);
          setWriting(true);
        }}
      />
      {open !== "" && <SkillDetail key={open} id={open} onDeleted={() => setOpen("")} />}
    </section>
  );
}
