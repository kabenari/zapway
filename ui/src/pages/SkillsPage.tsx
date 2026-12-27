import { type ChangeEvent, type FormEvent, useState } from "react";
import { createSkill, importSkill, useSkills, useSkillWrite } from "@/api/skillQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/fields";
import { SkillDetail } from "@/components/SkillDetail";
import { Button } from "@/components/ui/button";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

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
      <h1 className="text-xl font-semibold">Skills</h1>
      <p className="text-sm text-slate-600">
        Instructions in the Agent Skills format. An administrator approves a version before others see it. Scripts are kept and never run.
      </p>
      <div className="flex flex-wrap items-end gap-4">
        <Button type="button" onClick={() => setWriting(!writing)}>
          New skill
        </Button>
        <label className="flex flex-col gap-1 text-sm">
          Import a zip
          <input type="file" accept=".zip,application/zip" onChange={(e) => void pick(e)} />
        </label>
      </div>
      <ErrorNotice error={upload.error} />
      {writing && (
        <form noValidate onSubmit={submit} aria-label="New skill" className="space-y-2">
          <label className="flex flex-col gap-1 text-sm">
            New SKILL.md
            <textarea className={`${textarea} font-mono`} rows={10} value={text} onChange={(e) => setText(e.target.value)} />
          </label>
          <Button type="submit" disabled={create.isPending}>
            Create skill
          </Button>
          <ErrorNotice error={create.error} />
        </form>
      )}
      <ErrorNotice error={skills.error} />
      {skills.data?.length === 0 && <p className="text-slate-600">No skills yet.</p>}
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
            {skills.data.map((s) => (
              <TR key={s.id}>
                <TD>
                  <button type="button" className="font-mono underline" onClick={() => setOpen(s.id)}>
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
      {open !== "" && <SkillDetail key={open} id={open} onDeleted={() => setOpen("")} />}
    </section>
  );
}
