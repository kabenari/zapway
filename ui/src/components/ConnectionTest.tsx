import { useState } from "react";
import type { Model } from "@/api/queries";
import { useTestConnection } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

const tones = { ok: "green", failed: "red", unsupported: "gray" } as const;
const titles = { ok: "Connected", failed: "Failed", unsupported: "Needs a model" } as const;

/** ConnectionTest checks a provider's stored credentials, optionally with a small chat call. */
export function ConnectionTest({ providerId, models }: { providerId: string; models: Model[] }) {
  const test = useTestConnection();
  const [modelId, setModelId] = useState("");
  const r = test.data;
  return (
    <section className="space-y-3">
      <h2 className="text-lg font-semibold">Connection</h2>
      <div className="flex flex-wrap items-end gap-3">
        <div className="w-64 space-y-1">
          <Label htmlFor="test-model">Test with</Label>
          <Select id="test-model" value={modelId} onChange={(e) => setModelId(e.target.value)}>
            <option value="">Credentials only (no tokens used)</option>
            {models.map((m) => (
              <option key={m.id} value={m.id}>
                {m.name} (short chat call)
              </option>
            ))}
          </Select>
        </div>
        <Button variant="outline" disabled={test.isPending} onClick={() => test.mutate({ id: providerId, ...(modelId ? { modelId } : {}) })}>
          Test connection
        </Button>
      </div>
      <ErrorNotice error={test.error} />
      {r && (
        <div role="status" className="space-y-1 text-sm">
          <Badge tone={tones[r.status]}>{titles[r.status]}</Badge> <span>{r.message}</span>
          <span className="text-muted"> {r.latency_ms} ms</span>
          {r.identity && <p>Identity: {r.identity}</p>}
          {Object.entries(r.details).map(([k, v]) => (
            <p key={k} className="text-muted">
              {k.replaceAll("_", " ")}: {v}
            </p>
          ))}
        </div>
      )}
    </section>
  );
}
