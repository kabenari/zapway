import { useState } from "react";
import { useDiscoverModels, useImportModels } from "@/api/wi24Queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ModelTest } from "@/components/ModelTest";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";

const PAGE = 500;
// The models table below has a Test button for every model.
const SHOWN_TESTS = 5;

/** ImportModels lists what the provider serves and creates the ticked ones. */
export function ImportModels({ providerId }: { providerId: string }) {
  const discover = useDiscoverModels();
  const imp = useImportModels();
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [filter, setFilter] = useState("");
  const all = discover.data?.data ?? [];
  const shown = all.filter((m) => m.id.toLowerCase().includes(filter.toLowerCase()));
  const open = shown.filter((m) => !m.imported);

  const toggle = (id: string) => {
    const next = new Set(picked);
    if (!next.delete(id)) next.add(id);
    setPicked(next);
  };

  const run = () => {
    const models = all
      .filter((m) => picked.has(m.id))
      .slice(0, PAGE)
      .map((m) => ({ upstream_id: m.id, capabilities: m.capabilities }));
    imp.mutate(
      { providerId, body: { models } },
      {
        onSuccess: () => {
          setPicked(new Set());
          discover.mutate(providerId);
        },
      },
    );
  };

  return (
    <div className="space-y-2">
      <Button variant="outline" disabled={discover.isPending} onClick={() => discover.mutate(providerId)}>
        Discover models
      </Button>
      <ErrorNotice error={discover.error} />
      {discover.data && !discover.data.supported && (
        <p role="status" className="text-sm text-slate-600">
          This provider type cannot list its models. Add them by name below.
        </p>
      )}
      {discover.data?.supported && (
        <fieldset className="space-y-2 rounded border border-slate-200 p-3">
          <legend className="text-sm font-medium">Models the provider serves</legend>
          <Input aria-label="Filter models" placeholder="Filter" value={filter} onChange={(e) => setFilter(e.target.value)} />
          <Button variant="outline" size="sm" onClick={() => setPicked(new Set([...picked, ...open.map((m) => m.id)]))}>
            Select all shown
          </Button>
          <ul className="max-h-64 overflow-y-auto text-sm">
            {shown.map((m) => (
              <li key={m.id}>
                <label className="flex items-center gap-2">
                  <input type="checkbox" disabled={m.imported} checked={m.imported || picked.has(m.id)} onChange={() => toggle(m.id)} />
                  <span className="font-mono">{m.id}</span>
                  {m.imported && <span className="text-slate-500">(added)</span>}
                </label>
              </li>
            ))}
          </ul>
          <Button disabled={picked.size === 0 || imp.isPending} onClick={run}>
            Import {picked.size} selected
          </Button>
          <ErrorNotice error={imp.error} />
        </fieldset>
      )}
      {imp.data && (
        <p role="status" className="text-sm">
          Imported {imp.data.created.length}, skipped {imp.data.skipped.length}.
        </p>
      )}
      {imp.data && imp.data.created.length > 0 && (
        <ul aria-label="Just imported" className="space-y-2 text-sm">
          {imp.data.created.slice(0, SHOWN_TESTS).map((m) => (
            <li key={m.id} className="flex flex-wrap items-start gap-2">
              <span className="font-mono">{m.slug}</span>
              <ModelTest modelId={m.id} slug={m.slug} />
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
