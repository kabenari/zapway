import { type FormEvent, useState } from "react";
import type { Key, KeyPatch } from "@/api/queries";
import { useUpdateKey } from "@/api/queries";
import { useConfigs } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { NoLimit } from "@/components/fields";
import { PolicySelect } from "@/components/PolicySelect";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

/** localTime is iso as a datetime-local value. */
function localTime(iso: string): string {
  const t = new Date(iso);
  return new Date(t.getTime() - t.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
}

function SettingsForm({ k, onDone }: { k: Key; onDone: () => void }) {
  const update = useUpdateKey();
  const configs = useConfigs();
  const [policyId, setPolicyId] = useState(k.policy_id ?? "");
  const [configId, setConfigId] = useState(k.config_id ?? "");
  const before = k.expires_at ? localTime(k.expires_at) : "";
  const [expiry, setExpiry] = useState(before);
  const [never, setNever] = useState(!k.expires_at);
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const body: KeyPatch = {};
    if (policyId !== (k.policy_id ?? "") && policyId !== "") body.policy_id = policyId;
    if (configId !== (k.config_id ?? "")) body.config_id = configId || null;
    if (never) {
      if (k.expires_at) body.expires_at = null;
    } else if (expiry !== before) {
      const t = new Date(expiry);
      if (expiry === "" || Number.isNaN(t.getTime())) return setProblem("Expiry: pick a date, or tick No limit.");
      body.expires_at = t.toISOString();
    }
    if (Object.keys(body).length === 0) return onDone();
    update.mutate({ id: k.id, body }, { onSuccess: onDone });
  };

  return (
    <form noValidate onSubmit={submit} className="space-y-3">
      <PolicySelect id="ks-policy" value={policyId} onChange={setPolicyId} none={k.policy_id ? "Choose a policy" : "Keep its own limits"} />
      <div className="space-y-1">
        <Label htmlFor="ks-config">Routing config</Label>
        <Select id="ks-config" value={configId} onChange={(e) => setConfigId(e.target.value)}>
          <option value="">None (call models by slug or alias)</option>
          {configs.data?.map((c) => (
            <option key={c.id} value={c.id}>
              {c.name}
            </option>
          ))}
        </Select>
      </div>
      <div className="space-y-1">
        <Label htmlFor="ks-expiry">Expires</Label>
        <Input id="ks-expiry" type="datetime-local" disabled={never} value={expiry} onChange={(e) => setExpiry(e.target.value)} />
        <NoLimit what="expiry" checked={never} onChange={setNever} />
      </div>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={configs.error ?? update.error} />
      <div className="flex justify-end">
        <Button type="submit" disabled={update.isPending}>
          Save
        </Button>
      </div>
    </form>
  );
}

/** KeySettings changes a key's policy, routing config and expiry. */
export function KeySettings({ k }: { k: Key }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button variant="outline" size="sm" aria-label={`Settings for ${k.name}`} onClick={() => setOpen(true)}>
        Settings
      </Button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="max-h-[90vh] overflow-y-auto whitespace-normal">
          <DialogTitle>Settings for {k.name}</DialogTitle>
          <DialogDescription>Changes apply after the next config publish, usually within a second.</DialogDescription>
          <SettingsForm k={k} onDone={() => setOpen(false)} />
        </DialogContent>
      </Dialog>
    </>
  );
}
