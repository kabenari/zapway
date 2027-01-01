import { type FormEvent, useState } from "react";
import { usePlaygroundSlugs } from "@/api/playground";
import { useSkills } from "@/api/skillQueries";
import {
  useAllowSkills,
  useAttachSkill,
  useDetachSkill,
  useSkillTriggers,
  type SkillTrigger,
  type SkillTriggerCreate,
} from "@/api/skillTriggerQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { textarea } from "@/components/fields";
import { SidePanel, Step } from "@/components/SidePanel";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const when = (t: SkillTrigger) => {
  switch (t.kind) {
    case "calls":
      return `every ${t.every_calls.toLocaleString()} calls (${t.calls.toLocaleString()} counted)`;
    case "schedule":
      return `every ${t.every_minutes} minutes`;
    default:
      return t.finding === "security" ? "when security finds something" : "when model watch finds a retiring model";
  }
};

const hours = [
  ["Every hour", 60],
  ["Every day", 1440],
  ["Every week", 10080],
  ["Every 30 days", 43200],
] as const;

function Attach({ keyId, admin }: { keyId: string; admin: boolean }) {
  const skills = useSkills();
  const slugs = usePlaygroundSlugs();
  const attach = useAttachSkill(keyId);
  const [open, setOpen] = useState(false);
  const empty = { skill: "", model: "", kind: "calls", calls: "1000", minutes: "10080", finding: "model_watch", input: "", cost: "0.50", notify: true, orgWide: false };
  const [f, setF] = useState(empty);
  const set = (patch: Partial<typeof empty>) => setF({ ...f, ...patch });
  const ready = (skills.data ?? []).filter((s) => s.approved_version > 0);
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const body: SkillTriggerCreate = {
      skill_id: f.skill,
      model: f.model,
      kind: f.kind as SkillTriggerCreate["kind"],
      input: f.input,
      max_cost_usd: Number(f.cost),
      notify: f.notify,
      org_wide: f.orgWide,
    };
    if (f.kind === "calls") body.every_calls = Number(f.calls);
    if (f.kind === "schedule") body.every_minutes = Number(f.minutes);
    if (f.kind === "finding") body.finding = f.finding as SkillTriggerCreate["finding"];
    attach.mutate(body, {
      onSuccess: () => {
        setF(empty);
        setOpen(false);
      },
    });
  };
  return (
    <SidePanel wide open={open} onOpenChange={setOpen} title="Attach a skill" trigger={<Button variant="outline">Attach a skill</Button>}>
      <form noValidate onSubmit={submit} aria-label="Attach a skill" className="space-y-6">
        <Step n={1} title="What runs">
          <label className="flex flex-col gap-1 text-sm">
            Skill (approved ones)
            <Select value={f.skill} onChange={(e) => set({ skill: e.target.value })}>
              <option value="">Choose</option>
              {ready.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name}
                </option>
              ))}
            </Select>
          </label>
          <label className="flex flex-col gap-1 text-sm">
            On model
            <Select value={f.model} onChange={(e) => set({ model: e.target.value })}>
              <option value="">Choose</option>
              {(slugs.data ?? []).map((s) => (
                <option key={s} value={s}>
                  {s}
                </option>
              ))}
            </Select>
          </label>
          <label className="flex flex-col gap-1 text-sm">
            What to work on
            <textarea className={textarea} rows={3} value={f.input} onChange={(e) => set({ input: e.target.value })} />
          </label>
        </Step>
        <Step n={2} title="When it runs">
          <label className="flex flex-col gap-1 text-sm">
            When
            <Select value={f.kind} onChange={(e) => set({ kind: e.target.value })}>
              <option value="calls">After a number of calls on this key</option>
              <option value="schedule">On a schedule</option>
              {admin && <option value="finding">When a check finds something</option>}
            </Select>
          </label>
          {f.kind === "calls" && (
            <label className="flex w-40 flex-col gap-1 text-sm">
              Calls
              <Input type="number" min="1" value={f.calls} onChange={(e) => set({ calls: e.target.value })} />
            </label>
          )}
          {f.kind === "schedule" && (
            <label className="flex flex-col gap-1 text-sm">
              How often
              <Select value={f.minutes} onChange={(e) => set({ minutes: e.target.value })}>
                {hours.map(([label, minutes]) => (
                  <option key={minutes} value={minutes}>
                    {label}
                  </option>
                ))}
              </Select>
            </label>
          )}
          {f.kind === "finding" && (
            <label className="flex flex-col gap-1 text-sm">
              Check
              <Select value={f.finding} onChange={(e) => set({ finding: e.target.value })}>
                <option value="model_watch">Model watch: a retiring model</option>
                <option value="security">Security checks</option>
              </Select>
            </label>
          )}
          <label className="flex w-40 flex-col gap-1 text-sm">
            Cost limit per run ($)
            <Input type="number" min="0" step="0.01" value={f.cost} onChange={(e) => set({ cost: e.target.value })} />
          </label>
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={f.notify} onChange={(e) => set({ notify: e.target.checked })} />
            Send a notice to the alert channels when it ends
          </label>
          {admin && (
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={f.orgWide} onChange={(e) => set({ orgWide: e.target.checked })} />
              Let its built-in tools read the whole organisation&apos;s data
            </label>
          )}
        </Step>
        <ErrorNotice error={attach.error} />
        <div className="flex items-center justify-between gap-3">
          <p className="text-sm text-muted">This key pays for every run.</p>
          <Button type="submit" disabled={f.skill === "" || f.model === "" || attach.isPending}>
            Attach
          </Button>
        </div>
      </form>
    </SidePanel>
  );
}

/** KeySkills is the skills that run by themselves on a key. */
export function KeySkills({ keyId, admin }: { keyId: string; admin: boolean }) {
  const list = useSkillTriggers(keyId);
  const detach = useDetachSkill(keyId);
  const allow = useAllowSkills(keyId);
  if (!list.data) return <ErrorNotice error={list.error} />;
  const { data, blocked, skills_allowed: allowed } = list.data;
  return (
    <section aria-label="Skills" className="space-y-2">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 className="font-semibold">Skills</h2>
        {blocked === "" && <Attach keyId={keyId} admin={admin} />}
      </div>
      {blocked !== "" && <p className="text-sm text-muted">You cannot attach a skill: {blocked}.</p>}
      {admin && (
        <label className="flex w-fit flex-col gap-1 text-sm">
          May this key use skills?
          <Select
            value={allowed === null ? "" : String(allowed)}
            onChange={(e) => allow.mutate(e.target.value === "" ? null : e.target.value === "true")}
          >
            <option value="">Only administrators attach them</option>
            <option value="true">Yes, its owner may attach them</option>
            <option value="false">No skill runs on this key</option>
          </Select>
        </label>
      )}
      <ErrorNotice error={allow.error ?? detach.error} />
      {data.length === 0 ? (
        <p className="text-sm text-muted">No skill runs by itself on this key.</p>
      ) : (
        <Table aria-label="Attached skills">
          <THead>
            <TR>
              <TH>Skill</TH>
              <TH>Model</TH>
              <TH>Runs</TH>
              <TH>Last run</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {data.map((t) => (
              <TR key={t.id}>
                <TD className="font-mono">{t.skill_name}</TD>
                <TD className="font-mono">{t.model}</TD>
                <TD>{when(t)}</TD>
                <TD>
                  {t.last_run_at ? new Date(t.last_run_at).toLocaleString() : "not yet"}
                  {t.note !== "" && <span className="block text-warning">{t.note}</span>}
                </TD>
                <TD>
                  <Button type="button" variant="outline" size="sm" disabled={detach.isPending} onClick={() => detach.mutate(t.id)}>
                    Detach {t.skill_name}
                  </Button>
                </TD>
              </TR>
            ))}
          </TBody>
        </Table>
      )}
    </section>
  );
}
