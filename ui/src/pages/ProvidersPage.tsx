import { Link, useNavigate } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { errorMessage } from "@/api/client";
import {
  type Provider,
  useCreateCredential,
  useCreateProvider,
  useDeleteProvider,
  useProviders,
  useProviderTypes,
  useUpdateProvider,
} from "@/api/queries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ProviderFields } from "@/components/ProviderFields";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { buildSecret, buildSettings, fieldProblem, modeById } from "@/lib/providerForm";

function CreateProviderDialog() {
  const types = useProviderTypes();
  const createProvider = useCreateProvider();
  const createCredential = useCreateCredential();
  const [open, setOpen] = useState(false);
  const [slug, setSlug] = useState("");
  const [type, setType] = useState("");
  const [name, setName] = useState("");
  const [baseUrl, setBaseUrl] = useState("");
  const [mode, setMode] = useState("");
  const [values, setValues] = useState<Record<string, string>>({});
  const [problem, setProblem] = useState<string>();
  const [credentialFailure, setCredentialFailure] = useState<{ providerId: string; message: string }>();

  const manifests = types.data ?? [];
  const manifest = manifests.find((m) => m.id === (type || manifests[0]?.id));
  const activeType = manifest?.id ?? "";
  const modes = manifest?.auth_modes ?? [];
  const authMode = modeById(manifest, mode);
  const activeMode = authMode?.id ?? "";
  const fields = authMode?.fields ?? [];
  const navigate = useNavigate();

  const reset = () => {
    setSlug("");
    setType("");
    setName("");
    setBaseUrl("");
    setMode("");
    setValues({});
    setProblem(undefined);
    setCredentialFailure(undefined);
    createProvider.reset();
    createCredential.reset();
  };

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    if (slug.trim() === "") return setProblem("Enter a slug.");
    if (!manifest) return setProblem("Choose a provider type.");
    if (manifest.base_url_required && baseUrl.trim() === "") return setProblem("This provider type needs a base URL.");
    const missing = fieldProblem(fields, values);
    if (missing) return setProblem(missing);
    const secret = buildSecret(authMode, values);
    let created: Provider;
    try {
      created = await createProvider.mutateAsync({
        slug: slug.trim(),
        type: activeType,
        ...(name.trim() ? { name: name.trim() } : {}),
        ...(baseUrl.trim() ? { base_url: baseUrl.trim() } : {}),
        settings: buildSettings(authMode, values),
      });
    } catch {
      return; // createProvider.error is shown inline
    }
    if (secret !== undefined) {
      try {
        await createCredential.mutateAsync({ providerId: created.id, body: { label: "default", secret } });
      } catch (e) {
        setValues({});
        createCredential.reset();
        setCredentialFailure({ providerId: created.id, message: errorMessage(e) });
        return;
      }
    }
    setOpen(false);
    reset();
    await navigate({ to: "/providers/$providerId", params: { providerId: created.id } });
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        setOpen(o);
        if (!o) reset();
      }}
    >
      <DialogTrigger asChild>
        <Button>Add provider</Button>
      </DialogTrigger>
      <DialogContent className="max-h-[90vh] overflow-y-auto">
        <DialogTitle>Add provider</DialogTitle>
        <DialogDescription>Slugs are lowercase letters, digits, dots, dashes and underscores. They never contain "/".</DialogDescription>
        <form noValidate onSubmit={(e) => void submit(e)} className="space-y-3">
          <div className="space-y-1">
            <Label htmlFor="p-slug">Slug</Label>
            <Input id="p-slug" value={slug} onChange={(e) => setSlug(e.target.value)} placeholder="my-ollama" />
          </div>
          <div className="space-y-1">
            <Label htmlFor="p-type">Type</Label>
            <Select
              id="p-type"
              value={activeType}
              onChange={(e) => {
                setType(e.target.value);
                setMode("");
                setValues({});
              }}
            >
              {manifests.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.name}
                </option>
              ))}
            </Select>
          </div>
          <div className="space-y-1">
            <Label htmlFor="p-name">Name (optional)</Label>
            <Input id="p-name" value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <div className="space-y-1">
            <Label htmlFor="p-url">Base URL{manifest?.base_url_required ? "" : " (optional)"}</Label>
            <Input
              id="p-url"
              type="url"
              value={baseUrl}
              onChange={(e) => setBaseUrl(e.target.value)}
              placeholder={manifest?.default_base_url ?? ""}
            />
          </div>
          {modes.length > 1 && (
            <div className="space-y-1">
              <Label htmlFor="p-mode">Auth mode</Label>
              <Select
                id="p-mode"
                value={activeMode}
                onChange={(e) => {
                  setMode(e.target.value);
                  setValues({});
                }}
              >
                {modes.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.name}
                  </option>
                ))}
              </Select>
            </div>
          )}
          <ProviderFields idPrefix="p" fields={fields} values={values} onChange={setValues} />
          {problem && <Alert>{problem}</Alert>}
          <ErrorNotice error={createProvider.error} />
          {credentialFailure && (
            <Alert>
              The provider was created, but storing its credential failed: {credentialFailure.message}{" "}
              <Link to="/providers/$providerId" params={{ providerId: credentialFailure.providerId }} className="underline">
                Open provider
              </Link>
            </Alert>
          )}
          <div className="flex justify-end">
            <Button type="submit" disabled={createProvider.isPending || createCredential.isPending}>
              Create
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function ProviderRow({ p }: { p: Provider }) {
  const update = useUpdateProvider();
  const del = useDeleteProvider();
  const [confirming, setConfirming] = useState(false);
  return (
    <TR>
      <TD>
        <Link to="/providers/$providerId" params={{ providerId: p.id }} className="font-medium underline">
          {p.slug}
        </Link>
      </TD>
      <TD>{p.type}</TD>
      <TD>{p.name}</TD>
      <TD>{p.base_url}</TD>
      <TD>
        <Badge tone={p.enabled ? "green" : "gray"}>{p.enabled ? "Enabled" : "Disabled"}</Badge>
      </TD>
      <TD className="space-x-2 whitespace-nowrap">
        <Button
          variant="outline"
          size="sm"
          aria-label={`${p.enabled ? "Disable" : "Enable"} ${p.slug}`}
          disabled={update.isPending}
          onClick={() => update.mutate({ id: p.id, body: { enabled: !p.enabled } })}
        >
          {p.enabled ? "Disable" : "Enable"}
        </Button>
        <Button variant="outline" size="sm" aria-label={`Delete ${p.slug}`} onClick={() => setConfirming(true)}>
          Delete
        </Button>
        <ConfirmDialog
          open={confirming}
          title={`Delete provider ${p.slug}?`}
          description="Its credentials and models are deleted too. Keys and configs that use them stop working."
          pending={del.isPending}
          onCancel={() => {
            setConfirming(false);
            del.reset();
          }}
          onConfirm={() => del.mutate(p.id, { onSuccess: () => setConfirming(false) })}
        />
        {update.error && <ErrorNotice error={update.error} />}
        {del.error && confirming && <ErrorNotice error={del.error} />}
      </TD>
    </TR>
  );
}

/** ProvidersPage lists providers and creates, toggles and deletes them. */
export function ProvidersPage() {
  const q = useProviders();
  const rows = q.data?.pages.flatMap((p) => p.data) ?? [];
  return (
    <section className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Providers</h1>
        <CreateProviderDialog />
      </div>
      <ErrorNotice error={q.error} />
      {q.isSuccess && rows.length === 0 && <p className="text-slate-600">No providers yet. Add one to get started.</p>}
      {rows.length > 0 && (
        <Table aria-label="Providers">
          <THead>
            <TR>
              <TH>Slug</TH>
              <TH>Type</TH>
              <TH>Name</TH>
              <TH>Base URL</TH>
              <TH>Enabled</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {rows.map((p) => (
              <ProviderRow key={p.id} p={p} />
            ))}
          </TBody>
        </Table>
      )}
      {q.hasNextPage && (
        <Button variant="outline" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
          Load more
        </Button>
      )}
    </section>
  );
}
