import { useMutation } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { usePlaygroundKeys, usePlaygroundSlugs } from "@/api/playground";
import { unwrap, useApi, useMe } from "@/api/queries";
import {
  approveVersion,
  deleteSkill,
  editSkill,
  rejectVersion,
  submitVersion,
  useSkill,
  useSkillWrite,
  type Skill,
  type SkillVersion,
} from "@/api/skillQueries";
import { useTools } from "@/api/toolQueries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/fields";
import { SkillRuns } from "@/components/SkillRuns";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/input";
import { saveBlob } from "@/lib/saveBlob";

/** TryVersion sends the instructions and one input to a model, as a key. */
function TryVersion({ skillId, version }: { skillId: string; version: number }) {
  const api = useApi();
  const keys = usePlaygroundKeys();
  const slugs = usePlaygroundSlugs();
  const [keyId, setKeyId] = useState("");
  const [model, setModel] = useState("");
  const [input, setInput] = useState("");
  const test = useMutation({
    mutationFn: async () =>
      unwrap(
        await api.POST("/skills/{id}/versions/{version}/test", {
          params: { path: { id: skillId, version } },
          body: { key_id: keyId, model, input },
        }),
      ),
  });
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    test.mutate();
  };
  return (
    <form noValidate onSubmit={submit} aria-label="Test skill" className="space-y-2">
      <h3 className="font-semibold">Test</h3>
      <p className="text-sm text-muted">
        The instructions and your input go to the model and the key pays. No tool is offered and no file is run.
      </p>
      <div className="flex flex-wrap gap-3">
        <label className="flex flex-col gap-1 text-sm">
          Run as key
          <Select value={keyId} onChange={(e) => setKeyId(e.target.value)}>
            <option value="">Choose</option>
            {(keys.data ?? []).map((k) => (
              <option key={k.id} value={k.id}>
                {k.name}
              </option>
            ))}
          </Select>
        </label>
        <label className="flex flex-col gap-1 text-sm">
          Model
          <Select value={model} onChange={(e) => setModel(e.target.value)}>
            <option value="">Choose</option>
            {(slugs.data ?? []).map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </Select>
        </label>
      </div>
      <label className="flex flex-col gap-1 text-sm">
        Input
        <textarea className={textarea} rows={3} value={input} onChange={(e) => setInput(e.target.value)} />
      </label>
      <Button type="submit" variant="outline" disabled={keyId === "" || model === "" || input === "" || test.isPending}>
        Run test
      </Button>
      <ErrorNotice error={test.error} />
      {test.data && (
        <pre aria-label="Test reply" className="overflow-auto text-sm whitespace-pre-wrap">
          {test.data.output}
        </pre>
      )}
    </form>
  );
}

function Version({ skill, v }: { skill: Skill; v: SkillVersion }) {
  const api = useApi();
  const me = useMe().data;
  const admin = me?.role === "admin";
  const [text, setText] = useState(v.skill_md);
  const edit = useSkillWrite(editSkill);
  const submit = useSkillWrite(submitVersion);
  const approve = useSkillWrite(approveVersion);
  const reject = useSkillWrite(rejectVersion);
  const download = useMutation({
    mutationFn: async () => {
      const res = await api.GET("/skills/{id}/versions/{version}/export", {
        params: { path: { id: skill.id, version: v.number } },
        parseAs: "blob",
      });
      saveBlob(unwrap(res) as unknown as Blob, `${skill.name}.zip`);
    },
  });
  const ref = { id: skill.id, version: v.number };
  const tools = useTools().data;
  const unusable = tools ? v.allowed_tools.filter((name) => !tools.some((t) => t.name === name && t.status === "approved")) : [];
  const mayEdit = admin || skill.owner_id === me?.id;

  return (
    <div className="space-y-3">
      <p className="text-sm">
        Status: <strong>{v.status}</strong>
        {v.note !== "" && <span> ({v.note})</span>}
      </p>
      <p className="text-sm">Tools it asks for: {v.allowed_tools.length > 0 ? v.allowed_tools.join(", ") : "none"}</p>
      {unusable.length > 0 && (
        <p className="text-sm text-warning">Not approved, so a run will not have: {unusable.join(", ")}</p>
      )}
      <ul aria-label="Files" className="text-sm">
        {v.files.map((f) => (
          <li key={f.path}>
            <code>{f.path}</code> <span className="text-muted">{f.size} bytes</span>
            {f.not_run && <span className="text-warning"> not run</span>}
          </li>
        ))}
      </ul>
      <label className="flex flex-col gap-1 text-sm">
        SKILL.md
        <textarea className={`${textarea} font-mono`} rows={12} readOnly={!mayEdit} value={text} onChange={(e) => setText(e.target.value)} />
      </label>
      <div className="flex flex-wrap gap-2">
        {mayEdit && (
          <Button type="button" variant="outline" disabled={text === v.skill_md || edit.isPending} onClick={() => edit.mutate({ id: skill.id, skill_md: text })}>
            Save as new version
          </Button>
        )}
        {v.author_id === me?.id && (v.status === "draft" || v.status === "rejected") && (
          <Button type="button" variant="outline" disabled={submit.isPending} onClick={() => submit.mutate(ref)}>
            Ask for approval
          </Button>
        )}
        {admin && v.status === "pending" && (
          <Button type="button" variant="outline" disabled={approve.isPending} onClick={() => approve.mutate(ref)}>
            Approve
          </Button>
        )}
        {admin && (v.status === "pending" || v.status === "approved") && (
          <Button type="button" variant="outline" disabled={reject.isPending} onClick={() => reject.mutate({ ...ref, note: "" })}>
            {v.status === "approved" ? "Withdraw approval" : "Reject"}
          </Button>
        )}
        <Button type="button" variant="outline" disabled={download.isPending} onClick={() => download.mutate()}>
          Export
        </Button>
      </div>
      <ErrorNotice error={edit.error ?? submit.error ?? approve.error ?? reject.error ?? download.error} />
      {me?.role !== "viewer" && <TryVersion skillId={skill.id} version={v.number} />}
      {me?.role !== "viewer" && <SkillRuns skillId={skill.id} version={v.number} comparison={v.allowed_tools.includes("model_comparison")} />}
    </div>
  );
}

/** SkillDetail shows one skill, a version at a time. */
export function SkillDetail({ id, onDeleted }: { id: string; onDeleted: () => void }) {
  const skill = useSkill(id);
  const remove = useSkillWrite(deleteSkill);
  const [picked, setPicked] = useState(0);
  const [asking, setAsking] = useState(false);
  if (!skill.data) return <ErrorNotice error={skill.error} />;
  const versions = skill.data.versions;
  const v = versions.find((x) => x.number === picked) ?? versions[versions.length - 1];
  if (!v) return null;

  return (
    <section aria-label={skill.data.name} className="space-y-3">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <h2 className="text-lg font-semibold">{skill.data.name}</h2>
        <label className="flex flex-col gap-1 text-sm">
          Version
          <Select value={v.number} onChange={(e) => setPicked(Number(e.target.value))}>
            {versions.map((x) => (
              <option key={x.number} value={x.number}>
                {x.number} ({x.status})
              </option>
            ))}
          </Select>
        </label>
        <Button type="button" variant="outline" onClick={() => setAsking(true)}>
          Delete skill
        </Button>
      </div>
      <ErrorNotice error={remove.error} />
      <Version key={`${v.number}-${v.status}`} skill={skill.data} v={v} />
      <ConfirmDialog
        open={asking}
        title={`Delete ${skill.data.name}?`}
        description="Every version of this skill is removed."
        onCancel={() => setAsking(false)}
        onConfirm={() => {
          setAsking(false);
          remove.mutate(skill.data.id, { onSuccess: onDeleted });
        }}
      />
    </section>
  );
}
