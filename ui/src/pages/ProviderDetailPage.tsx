import { getRouteApi, Link } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import {
  type Credential,
  type Model,
  type ProviderManifest,
  useCreateCredential,
  useCreateModel,
  useCredentials,
  useDeleteCredential,
  useDeleteModel,
  useModels,
  useProvider,
  useProviderTypes,
  useUpdateCredential,
} from "@/api/queries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ConnectionTest } from "@/components/ConnectionTest";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ImportModels } from "@/components/ImportModels";
import { ModelTest } from "@/components/ModelTest";
import { ProviderCommitment } from "@/components/ProviderCommitment";
import { ProviderFields } from "@/components/ProviderFields";
import { ProviderLimits } from "@/components/ProviderLimits";
import { ProviderSettings } from "@/components/ProviderSettings";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { type AuthMode, buildSecret, fieldProblem, modeById, secretFields } from "@/lib/providerForm";
import { PageHeader } from "@/components/PageHeader";
import { SetupNext } from "@/components/SetupGuide";

const route = getRouteApi("/app/providers/$providerId");

function CredentialRow({ providerId, c }: { providerId: string; c: Credential }) {
  const update = useUpdateCredential();
  const del = useDeleteCredential();
  const [confirming, setConfirming] = useState(false);
  return (
    <TR>
      <TD>{c.label}</TD>
      <TD>{c.weight}</TD>
      <TD>
        <Badge tone={c.enabled ? "green" : "gray"}>{c.enabled ? "Enabled" : "Disabled"}</Badge>
      </TD>
      <TD>{c.key_version}</TD>
      <TD className="space-x-2 whitespace-nowrap">
        <Button
          variant="outline"
          size="sm"
          aria-label={`${c.enabled ? "Disable" : "Enable"} credential ${c.label}`}
          onClick={() => update.mutate({ providerId, id: c.id, body: { enabled: !c.enabled } })}
        >
          {c.enabled ? "Disable" : "Enable"}
        </Button>
        <Button variant="outline" size="sm" aria-label={`Delete credential ${c.label}`} onClick={() => setConfirming(true)}>
          Delete
        </Button>
        <ConfirmDialog
          open={confirming}
          title={`Delete credential ${c.label}?`}
          description="Requests that rely on this credential fail until another one is added."
          pending={del.isPending}
          onCancel={() => setConfirming(false)}
          onConfirm={() => del.mutate({ providerId, id: c.id }, { onSuccess: () => setConfirming(false) })}
        />
        <ErrorNotice error={update.error} />
      </TD>
    </TR>
  );
}

function Credentials({ providerId, mode }: { providerId: string; mode: AuthMode | undefined }) {
  const q = useCredentials(providerId);
  const create = useCreateCredential();
  const [label, setLabel] = useState("");
  const [values, setValues] = useState<Record<string, string>>({});
  // Without a manifest (an unknown type) fall back to one generic secret box.
  const fields = mode ? secretFields(mode) : [{ name: "secret", label: "Secret", type: "string", required: true, secret: true }];
  const [weight, setWeight] = useState("1");
  const [problem, setProblem] = useState<string>();
  const rows = q.data?.pages.flatMap((p) => p.data) ?? [];

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    const missing = fieldProblem(fields, values);
    if (missing) return setProblem(missing);
    const secret = mode ? buildSecret(mode, values) : values.secret;
    if (!secret) return setProblem("Enter the secret.");
    const w = Number.parseInt(weight, 10);
    if (!Number.isInteger(w) || w < 1 || w > 1000) return setProblem("Weight is a whole number from 1 to 1000.");
    create.mutate(
      { providerId, body: { label: label.trim() || "default", secret, weight: w } },
      {
        onSuccess: () => {
          setLabel("");
          setWeight("1");
        },
        onSettled: () => {
          // The secret never outlives the request, success or not.
          setValues({});
          create.reset();
        },
      },
    );
  };

  return (
    <section className="space-y-3">
      <h2 className="text-lg font-semibold">Credentials</h2>
      <ErrorNotice error={q.error} />
      {q.isSuccess && rows.length === 0 && <p className="text-muted">No credentials yet.</p>}
      {rows.length > 0 && (
        <Table aria-label="Credentials">
          <THead>
            <TR>
              <TH>Label</TH>
              <TH>Weight</TH>
              <TH>Enabled</TH>
              <TH>Key version</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {rows.map((c) => (
              <CredentialRow key={c.id} providerId={providerId} c={c} />
            ))}
          </TBody>
        </Table>
      )}
      {q.hasNextPage && (
        <Button variant="outline" onClick={() => void q.fetchNextPage()}>
          Load more credentials
        </Button>
      )}
      {fields.length === 0 ? (
        <p className="text-muted">This auth mode uses no stored credential.</p>
      ) : (
      <form noValidate onSubmit={submit} className="flex flex-wrap items-end gap-3" aria-label="Add credential">
        <div className="space-y-1">
          <Label htmlFor="c-label">Label</Label>
          <Input id="c-label" value={label} onChange={(e) => setLabel(e.target.value)} placeholder="default" />
        </div>
        <ProviderFields idPrefix="c" fields={fields} values={values} onChange={setValues} />
        <div className="w-24 space-y-1">
          <Label htmlFor="c-weight">Weight</Label>
          <Input id="c-weight" inputMode="numeric" value={weight} onChange={(e) => setWeight(e.target.value)} />
        </div>
        <Button type="submit" variant="outline" disabled={create.isPending}>
          Add credential
        </Button>
      </form>
      )}
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={create.error} />
    </section>
  );
}

function ModelRow({ providerId, m }: { providerId: string; m: Model }) {
  const del = useDeleteModel();
  const [confirming, setConfirming] = useState(false);
  return (
    <TR>
      <TD className="font-mono">{m.slug}</TD>
      <TD>{m.upstream_id}</TD>
      <TD>
        <Badge tone={m.enabled ? "green" : "gray"}>{m.enabled ? "Enabled" : "Disabled"}</Badge>
      </TD>
      <TD className="space-y-1">
        <ModelTest modelId={m.id} slug={m.slug} />
        <Button variant="outline" size="sm" aria-label={`Delete model ${m.name}`} onClick={() => setConfirming(true)}>
          Delete
        </Button>
        <ConfirmDialog
          open={confirming}
          title={`Delete model ${m.slug}?`}
          description="Requests for this model slug fail after it is deleted."
          pending={del.isPending}
          onCancel={() => setConfirming(false)}
          onConfirm={() => del.mutate({ providerId, id: m.id }, { onSuccess: () => setConfirming(false) })}
        />
      </TD>
    </TR>
  );
}

function Models({ providerId }: { providerId: string }) {
  const q = useModels(providerId);
  const create = useCreateModel();
  const [name, setName] = useState("");
  const [upstream, setUpstream] = useState("");
  const [problem, setProblem] = useState<string>();
  const rows = q.data?.pages.flatMap((p) => p.data) ?? [];

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    setProblem(undefined);
    if (name.trim() === "") return setProblem("Enter a model name.");
    create.mutate(
      { provider_id: providerId, name: name.trim(), ...(upstream.trim() ? { upstream_id: upstream.trim() } : {}) },
      {
        onSuccess: () => {
          setName("");
          setUpstream("");
        },
      },
    );
  };

  return (
    <section className="space-y-3">
      <h2 className="text-lg font-semibold">Models</h2>
      <ErrorNotice error={q.error} />
      <ImportModels providerId={providerId} />
      {q.isSuccess && rows.length === 0 && <p className="text-muted">No models yet. Add one to get a usable slug.</p>}
      {rows.length > 0 && (
        <Table aria-label="Models">
          <THead>
            <TR>
              <TH>Slug</TH>
              <TH>Upstream id</TH>
              <TH>Enabled</TH>
              <TH>Actions</TH>
            </TR>
          </THead>
          <TBody>
            {rows.map((m) => (
              <ModelRow key={m.id} providerId={providerId} m={m} />
            ))}
          </TBody>
        </Table>
      )}
      {q.hasNextPage && (
        <Button variant="outline" onClick={() => void q.fetchNextPage()}>
          Load more models
        </Button>
      )}
      <form noValidate onSubmit={submit} className="flex flex-wrap items-end gap-3" aria-label="Add model">
        <div className="space-y-1">
          <Label htmlFor="m-name">Model name</Label>
          <Input id="m-name" value={name} onChange={(e) => setName(e.target.value)} placeholder="llama3.2" />
        </div>
        <div className="space-y-1">
          <Label htmlFor="m-upstream">Upstream id (optional)</Label>
          <Input id="m-upstream" value={upstream} onChange={(e) => setUpstream(e.target.value)} />
        </div>
        <Button type="submit" variant="outline" disabled={create.isPending}>
          Add model
        </Button>
      </form>
      {problem && <Alert>{problem}</Alert>}
      <ErrorNotice error={create.error} />
      {create.data && (
        <div className="space-y-1 text-sm">
          <p>Added {create.data.slug}. Test it now:</p>
          <ModelTest key={create.data.id} modelId={create.data.id} slug={create.data.slug} />
        </div>
      )}
    </section>
  );
}

/** ProviderBody is everything below the heading once the provider has loaded. */
function ProviderBody({ providerId, manifest, authMode }: { providerId: string; manifest: ProviderManifest | undefined; authMode: string }) {
  const models = useModels(providerId);
  return (
    <>
      <ConnectionTest providerId={providerId} models={models.data?.pages.flatMap((p) => p.data) ?? []} />
      <Credentials providerId={providerId} mode={modeById(manifest, authMode)} />
      <ProviderLimits providerId={providerId} />
      <ProviderCommitment providerId={providerId} />
      <Models providerId={providerId} />
    </>
  );
}

/** ProviderDetailPage shows one provider with its credentials and models. */
export function ProviderDetailPage() {
  const { providerId } = route.useParams();
  const p = useProvider(providerId);
  const types = useProviderTypes();
  const manifest = types.data?.find((m) => m.id === p.data?.type);
  return (
    <div className="space-y-8">
      <div>
        <Link to="/providers" className="link text-sm">
          Providers
        </Link>
        <PageHeader
          title={p.data?.slug ?? "Provider"}
          purpose={p.data ? `${p.data.type}${p.data.base_url ? ` · ${p.data.base_url}` : ""}: its credentials and models.` : "Its credentials and models."}
        />
        <ErrorNotice error={p.error} />
      </div>
      <SetupNext />
      {p.isSuccess && types.isSuccess && (
        <>
          <ProviderBody providerId={providerId} manifest={manifest} authMode={String(p.data.settings.auth_mode ?? "")} />
          {manifest && <ProviderSettings provider={p.data} manifest={manifest} />}
        </>
      )}
    </div>
  );
}
