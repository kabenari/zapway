import { type FormEvent, useEffect, useState } from "react";
import { type Provider, type ProviderManifest, useCredentials, useUpdateProvider } from "@/api/queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ProviderFields } from "@/components/ProviderFields";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  buildSecret,
  buildSettings,
  type FieldValues,
  fieldProblem,
  modeById,
  secretFields,
  settingFields,
  valuesFromSettings,
} from "@/lib/providerForm";

/** origin is what of a base URL decides where secrets go. */
function origin(url: string): string {
  try {
    return new URL(url).origin;
  } catch {
    return url;
  }
}

/** ProviderSettings edits base URL, auth mode and the non-secret manifest fields. */
export function ProviderSettings({ provider, manifest }: { provider: Provider; manifest: ProviderManifest }) {
  const update = useUpdateProvider();
  const [baseUrl, setBaseUrl] = useState(provider.base_url);
  const [modeId, setModeId] = useState(String(provider.settings.auth_mode ?? ""));
  const [values, setValues] = useState(() => valuesFromSettings(provider.settings));
  const [problem, setProblem] = useState<string>();
  const mode = modeById(manifest, modeId);
  const credentials = useCredentials(provider.id);
  const [secrets, setSecrets] = useState<Record<string, FieldValues>>({});
  const { hasNextPage, isFetchingNextPage, fetchNextPage } = credentials;
  const dest = (url: string, auth: string | undefined, region: unknown, cloud: unknown) =>
    [origin(url || (manifest.default_base_url ?? "")), auth, region ?? "", cloud === "public" ? "" : (cloud ?? "")].join("|");
  // Moving where secrets are sent means typing every stored one in again.
  const moved =
    dest(baseUrl.trim(), mode?.id, values.region, values.cloud) !==
    dest(provider.base_url, modeById(manifest, String(provider.settings.auth_mode ?? ""))?.id, provider.settings.region, provider.settings.cloud);
  const reenter = moved && secretFields(mode).length > 0 ? (credentials.data?.pages.flatMap((p) => p.data) ?? []) : [];
  useEffect(() => {
    if (moved && hasNextPage && !isFetchingNextPage) void fetchNextPage();
  }, [moved, hasNextPage, isFetchingNextPage, fetchNextPage]);

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const p = fieldProblem(settingFields(mode), values);
    setProblem(p);
    if (p) return;
    const entered: { id: string; secret: string }[] = [];
    for (const c of reenter) {
      const v = secrets[c.id] ?? {};
      const missing = fieldProblem(secretFields(mode), v);
      const secret = missing ? undefined : buildSecret(mode, v);
      if (!secret) return setProblem(`Enter the secret again for credential ${c.label}.`);
      entered.push({ id: c.id, secret });
    }
    update.mutate(
      {
        id: provider.id,
        body: { base_url: baseUrl.trim(), settings: buildSettings(mode, values), ...(entered.length ? { credentials: entered } : {}) },
      },
      {
        onSettled: () => {
          // Secrets never outlive the request, success or not.
          setSecrets({});
        },
      },
    );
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
        {reenter.length > 0 && (
          <div className="space-y-3">
            <p className="text-sm">This changes where stored secrets are sent. Enter each one again to save.</p>
            {reenter.map((c) => (
              <fieldset key={c.id} className="space-y-3">
                <legend className="text-sm font-semibold">Credential {c.label}</legend>
                <ProviderFields
                  idPrefix={`s-${c.id}`}
                  fields={secretFields(mode)}
                  values={secrets[c.id] ?? {}}
                  onChange={(v) => setSecrets((all) => ({ ...all, [c.id]: v }))}
                />
              </fieldset>
            ))}
          </div>
        )}
        {problem && <Alert>{problem}</Alert>}
        <ErrorNotice error={update.error} />
        <Button type="submit" variant="outline" disabled={update.isPending}>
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
