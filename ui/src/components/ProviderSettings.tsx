import { type FormEvent, useState } from "react";
import { type Provider, type ProviderManifest, useUpdateProvider } from "@/api/queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ProviderFields } from "@/components/ProviderFields";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { buildSettings, fieldProblem, modeById, settingFields, valuesFromSettings } from "@/lib/providerForm";

/** ProviderSettings edits base URL, auth mode and the non-secret manifest fields. */
export function ProviderSettings({ provider, manifest }: { provider: Provider; manifest: ProviderManifest }) {
  const update = useUpdateProvider();
  const [baseUrl, setBaseUrl] = useState(provider.base_url);
  const [modeId, setModeId] = useState(String(provider.settings.auth_mode ?? ""));
  const [values, setValues] = useState(() => valuesFromSettings(provider.settings));
  const [problem, setProblem] = useState<string>();
  const mode = modeById(manifest, modeId);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const p = fieldProblem(settingFields(mode), values);
    setProblem(p);
    if (p) return;
    update.mutate({ id: provider.id, body: { base_url: baseUrl.trim(), settings: buildSettings(mode, values) } });
  };

  return (
    <details>
      <summary className="cursor-pointer text-lg font-semibold">Settings</summary>
      <form noValidate onSubmit={submit} aria-label="Provider settings" className="mt-3 max-w-lg space-y-3">
        <div className="space-y-1">
          <Label htmlFor="s-url">Base URL</Label>
          <Input id="s-url" type="url" value={baseUrl} placeholder={manifest.default_base_url ?? ""} onChange={(e) => setBaseUrl(e.target.value)} />
        </div>
        {manifest.auth_modes.length > 1 && (
          <div className="space-y-1">
            <Label htmlFor="s-mode">Auth mode</Label>
            <Select
              id="s-mode"
              value={mode?.id ?? ""}
              onChange={(e) => {
                setModeId(e.target.value);
                setValues({});
              }}
            >
              {manifest.auth_modes.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.name}
                </option>
              ))}
            </Select>
          </div>
        )}
        <ProviderFields idPrefix="s" fields={settingFields(mode)} values={values} onChange={setValues} />
        {problem && <Alert>{problem}</Alert>}
        <ErrorNotice error={update.error} />
        <Button type="submit" disabled={update.isPending}>
          Save settings
        </Button>
        {update.isSuccess && (
          <span role="status" className="ml-2 text-sm">
            Saved.
          </span>
        )}
      </form>
    </details>
  );
}
