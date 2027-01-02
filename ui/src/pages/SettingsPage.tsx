import { type FormEvent, useState } from "react";
import { type Settings, useRetentionPreview, useSaveSettings, useSettings } from "@/api/settings";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { PageHeader } from "@/components/PageHeader";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const Locked = () => <Badge>Set on the server</Badge>;

function Switch({
  title,
  about,
  setting,
  pending,
  onChange,
}: {
  title: string;
  about: string;
  setting: Settings["security_checks"];
  pending: boolean;
  onChange: (on: boolean) => void;
}) {
  const locked = setting.source === "server";
  return (
    <div className="card flex items-start justify-between gap-3">
      <div className="space-y-1">
        <h2 className="font-semibold">{title}</h2>
        <p className="text-sm text-muted">{about}</p>
        {locked && <Locked />}
      </div>
      <input
        type="checkbox"
        role="switch"
        aria-label={title}
        checked={setting.value}
        disabled={locked || pending}
        onChange={(e) => onChange(e.target.checked)}
      />
    </div>
  );
}

function Retention({ setting }: { setting: Settings["log_retention"] }) {
  const save = useSaveSettings();
  const preview = useRetentionPreview();
  const [days, setDays] = useState(String(setting.days));
  const [lost, setLost] = useState<{ days: number; text: string } | null>(null);
  const locked = setting.source === "server";
  const n = Number(days);
  const valid = Number.isInteger(n) && n >= 1 && n <= 365;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (n < setting.days) {
      const p = await preview.mutateAsync(n);
      if (p.days > 0 || p.rows > 0) {
        const kept = p.oldest_kept ? ` The oldest day kept is ${p.oldest_kept.slice(0, 10)}.` : "";
        setLost({ days: n, text: `This deletes ${p.days} days of request logs, ${p.rows} requests. It cannot be undone.${kept}` });
        return;
      }
    }
    await save.mutateAsync({ log_retention_days: n });
  };

  return (
    <form aria-label="Request log retention" className="card space-y-2" onSubmit={(e) => void submit(e).catch(() => {})}>
      <h2 className="font-semibold">Request log retention</h2>
      <p className="text-sm text-muted">
        {setting.available
          ? "How many days of requests are kept. Older days are deleted."
          : "This gateway keeps no request log, so this changes nothing."}
      </p>
      {locked && <Locked />}
      <div className="flex items-end gap-2">
        <div className="space-y-1">
          <Label htmlFor="retention-days">Days</Label>
          <Input
            id="retention-days"
            type="number"
            min={1}
            max={365}
            className="w-28"
            disabled={locked}
            value={days}
            onChange={(e) => setDays(e.target.value)}
          />
        </div>
        <Button type="submit" disabled={locked || !valid || n === setting.days || save.isPending || preview.isPending}>
          Save
        </Button>
      </div>
      <ErrorNotice error={preview.error ?? save.error} />
      <ConfirmDialog
        open={lost !== null}
        title={`Keep logs for ${lost?.days ?? 0} days?`}
        description={lost?.text ?? ""}
        confirmLabel="Delete and save"
        pending={save.isPending}
        onCancel={() => setLost(null)}
        onConfirm={() =>
          lost && save.mutate({ log_retention_days: lost.days, confirm_delete: true }, { onSettled: () => setLost(null) })
        }
      />
    </form>
  );
}

/** SettingsPage changes the few settings that can change while the gateway runs. */
export function SettingsPage() {
  const q = useSettings();
  const save = useSaveSettings();
  const s = q.data;
  return (
    <section className="space-y-4">
      <PageHeader title="Settings" purpose="Changes take effect within a few seconds, without a restart." />
      <ErrorNotice error={q.error ?? save.error} />
      {s && (
        <>
          <Switch
            title="Security checks"
            about="Fixed checks on usage totals and settings, without AI. They change nothing."
            setting={s.security_checks}
            pending={save.isPending}
            onChange={(on) => save.mutate({ security_checks: on })}
          />
          <Switch
            title="Model watch"
            about="Lists each provider's models daily to find removed, retiring and duplicate models."
            setting={s.model_watch}
            pending={save.isPending}
            onChange={(on) => save.mutate({ model_watch: on })}
          />
          <Retention key={s.log_retention.days} setting={s.log_retention} />
          <div className="card space-y-2">
            <h2 className="font-semibold">Set on the server only</h2>
            <p className="text-sm text-muted">Change these with flags or environment variables, then restart.</p>
            <ul aria-label="Server settings" className="space-y-1 text-sm">
              {s.server_only.map((v) => (
                <li key={v.name} className="flex flex-wrap items-center gap-2">
                  <span className="font-medium">{v.name}</span>
                  <code className="text-xs text-muted">{v.env}</code>
                  <Badge>{v.set ? "set" : "not set"}</Badge>
                </li>
              ))}
            </ul>
          </div>
        </>
      )}
    </section>
  );
}
