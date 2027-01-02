import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { unwrap, useApi, useMe } from "@/api/queries";
import type { RequestTypes } from "@/api/requestTypes";
import { useDecisionModels } from "@/api/requestTypes";
import { useRoutePickSummary } from "@/api/routePicks";
import { type Config, useConfigs, useModelSlugs, useSaveConfig } from "@/api/wi24Queries";
import { ConfirmDialog } from "@/components/ConfirmDialog";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";
import { reasons, type SmartNode, smartConfigs, smartNode, type SmartSettings, type SmartTarget } from "@/lib/smartConfig";

const providerOf = (model: string) => model.split("/")[0] ?? "";
const usd = (n: number) => `$${Number(n.toPrecision(2))}`;

/** RouteByType sets up and shows routing by request type (WI-88). */
export function RouteByType({ saved }: { saved: RequestTypes }) {
  const admin = useMe().data?.role === "admin";
  const configs = useConfigs();
  const [chosen, setChosen] = useState("");
  const [setting, setSetting] = useState(false);
  const smart = smartConfigs(configs.data ?? []);
  const config = smart.find((c) => c.id === chosen) ?? smart[0];

  return (
    <section aria-label="Route by request type" className="space-y-3">
      <h2 className="font-semibold">Route by request type</h2>
      <ErrorNotice error={configs.error} />
      {configs.data && !config && (
        <div className="card space-y-2">
          <p className="text-sm text-muted">
            A small decision model reads each request, and a table you choose sends that type of request to one of your models. It
            starts switched off.
          </p>
          {admin && !setting && <Button onClick={() => setSetting(true)}>Set up routing</Button>}
        </div>
      )}
      {admin && setting && !config && <SetupRouting answers={saved.answers} onDone={() => setSetting(false)} />}
      {config && (
        <>
          {smart.length > 1 && (
            <div className="space-y-1">
              <Label htmlFor="route-config">Routing config</Label>
              <Select id="route-config" className="w-64" value={config.id} onChange={(e) => setChosen(e.target.value)}>
                {smart.map((c) => (
                  <option key={c.id} value={c.id}>
                    {c.name}
                  </option>
                ))}
              </Select>
            </div>
          )}
          <Routing key={`${config.id}.${config.version}`} config={config} admin={admin} />
        </>
      )}
    </section>
  );
}

type Table2 = SmartSettings["table"];

/** TypeTable edits which target each type of request goes to. */
function TypeTable({ answers, targets, table, disabled, onChange }: {
  answers: SmartSettings["answers"];
  targets: string[];
  table: Table2;
  disabled?: boolean;
  onChange: (t: Table2) => void;
}) {
  return (
    <Table aria-label="Where each type goes">
      <THead>
        <TR>
          <TH>Kind</TH>
          {answers.difficulty.map((d) => (
            <TH key={d.value}>{d.value}</TH>
          ))}
        </TR>
      </THead>
      <TBody>
        {answers.kinds.map((k) => (
          <TR key={k.value}>
            <TD>{k.value}</TD>
            {answers.difficulty.map((d) => (
              <TD key={d.value}>
                <Select
                  aria-label={`${k.value}, ${d.value}`}
                  disabled={disabled}
                  value={table[k.value]?.[d.value] ?? ""}
                  onChange={(e) => {
                    const row = { ...table[k.value] };
                    if (e.target.value) row[d.value] = e.target.value;
                    else delete row[d.value];
                    onChange({ ...table, [k.value]: row });
                  }}
                >
                  <option value="">Default</option>
                  {targets.map((t) => (
                    <option key={t} value={t}>
                      {t}
                    </option>
                  ))}
                </Select>
              </TD>
            ))}
          </TR>
        ))}
      </TBody>
    </Table>
  );
}

/** Which of three targets each known kind goes to, for simple, medium and hard. */
const examples: Record<string, [number, number, number]> = {
  extract: [0, 0, 1],
  chat: [0, 1, 1],
  summarise: [0, 1, 1],
  write: [0, 1, 1],
  code: [1, 2, 2],
  reason: [1, 2, 2],
};

/** The example table. Answers it does not know stay on the default. */
function example(answers: SmartSettings["answers"], names: string[]): Table2 {
  if (names.length !== 3 || answers.difficulty.length !== 3) return {};
  return Object.fromEntries(
    answers.kinds.flatMap((k) => {
      const row = examples[k.value];
      return row ? [[k.value, Object.fromEntries(answers.difficulty.map((d, i) => [d.value, names[row[i] ?? 0] ?? ""]))]] : [];
    }),
  );
}

const blank = (name: string): SmartTarget => ({ name, tools: false, images: false });

function SetupRouting({ answers, onDone }: { answers: SmartSettings["answers"]; onDone: () => void }) {
  const models = useDecisionModels().data ?? [];
  const slugs = useModelSlugs().data ?? [];
  const save = useSaveConfig();
  const [name, setName] = useState("route-by-type");
  const [targets, setTargets] = useState<SmartTarget[]>(() => ["small", "mid", "strong"].map(blank));
  const [fallback, setFallback] = useState("mid");
  const [edited, setEdited] = useState<Table2 | null>(null);
  const [model, setModel] = useState("");
  const [backup, setBackup] = useState("");
  const [limit, setLimit] = useState("300");
  const [confirming, setConfirming] = useState(false);

  const names = targets.map((t) => t.name);
  const table = edited ?? example(answers, names);
  const receivers = [...new Set([model, backup].filter(Boolean).map(providerOf))].sort();
  const receiverNames = receivers.map((slug) => models.find((m) => m.provider === slug)?.provider_name ?? slug).join(" and ");
  const ready =
    name.trim() !== "" && model !== "" && new Set(names).size === names.length && targets.every((t) => t.name && t.model && (t.max_input_tokens ?? 0) > 0) &&
    names.includes(fallback);
  const change = (i: number, t: Partial<SmartTarget>) => setTargets(targets.map((x, j) => (j === i ? { ...x, ...t } : x)));

  const create = () => {
    setConfirming(false);
    const kept = Object.fromEntries(
      Object.entries(table).map(([kind, row]) => [kind, Object.fromEntries(Object.entries(row).filter(([, t]) => names.includes(t)))]),
    );
    const body: SmartNode = {
      strategy: {
        mode: "smart",
        smart: {
          decision: { model, ...(backup && { backup }), receivers, time_limit_ms: Number(limit) },
          share: 0,
          default: fallback,
          answers,
          table: kept,
        },
      },
      targets,
    };
    save.mutate({ name, body: body as unknown as Record<string, unknown> }, { onSuccess: onDone });
  };

  return (
    <form
      aria-label="Set up routing"
      className="card space-y-4"
      onSubmit={(e: FormEvent) => {
        e.preventDefault();
        setConfirming(true);
      }}
    >
      <datalist id="route-slugs">
        {slugs.map((s) => (
          <option key={s} value={s} />
        ))}
      </datalist>
      <div className="space-y-1">
        <Label htmlFor="route-name">Config name</Label>
        <Input id="route-name" className="w-64" value={name} onChange={(e) => setName(e.target.value)} />
      </div>
      <fieldset className="space-y-2">
        <legend className="text-sm font-medium">Models, weakest first</legend>
        {targets.map((t, i) => (
          <div key={i} className="flex flex-wrap items-center gap-3 text-sm">
            <Input aria-label={`Target ${i + 1} name`} className="w-28" value={t.name} onChange={(e) => change(i, { name: e.target.value })} />
            <Input
              aria-label={`Target ${i + 1} model`}
              className="w-64 font-mono"
              list="route-slugs"
              placeholder="provider/model"
              value={t.model ?? ""}
              onChange={(e) => change(i, { model: e.target.value })}
            />
            <label className="flex items-center gap-1">
              <input type="checkbox" checked={t.tools ?? false} onChange={(e) => change(i, { tools: e.target.checked })} />
              Takes tools
            </label>
            <label className="flex items-center gap-1">
              <input type="checkbox" checked={t.images ?? false} onChange={(e) => change(i, { images: e.target.checked })} />
              Takes images
            </label>
            <label className="flex items-center gap-1">
              Longest input (tokens)
              <Input
                aria-label={`Target ${i + 1} longest input (tokens)`}
                className="w-36"
                type="number"
                min={1}
                required
                value={t.max_input_tokens ?? ""}
                onChange={(e) => {
                  const n = Number(e.target.value);
                  setTargets(
                    targets.map((x, j) => {
                      if (j !== i) return x;
                      const next = { ...x };
                      if (n > 0) next.max_input_tokens = n;
                      else delete next.max_input_tokens;
                      return next;
                    }),
                  );
                }}
              />
            </label>
            {targets.length > 2 && (
              <Button variant="ghost" size="sm" aria-label={`Remove target ${i + 1}`} onClick={() => setTargets(targets.filter((_, j) => j !== i))}>
                Remove
              </Button>
            )}
          </div>
        ))}
        {targets.length < 4 && (
          <Button variant="outline" size="sm" onClick={() => setTargets([...targets, blank(`model${targets.length + 1}`)])}>
            Add a model
          </Button>
        )}
        <p className="text-sm text-muted">A request with tools, images or long input skips a model that is not marked for it.</p>
      </fieldset>
      <div className="space-y-1">
        <Label htmlFor="route-default">Default, used when in doubt</Label>
        <Select id="route-default" className="w-40" value={fallback} onChange={(e) => setFallback(e.target.value)}>
          {names.map((n, i) => (
            <option key={i} value={n}>
              {n}
            </option>
          ))}
        </Select>
      </div>
      <TypeTable answers={answers} targets={names} table={table} onChange={setEdited} />
      <div className="flex flex-wrap gap-3">
        {([["route-model", "Decision model", model, setModel, "Choose a model"], ["route-backup", "Backup (optional)", backup, setBackup, "No backup"]] as const).map(
          ([id, label, value, set, none]) => (
            <div key={id} className="space-y-1">
              <Label htmlFor={id}>{label}</Label>
              <Select id={id} value={value} onChange={(e) => set(e.target.value)}>
                <option value="">{none}</option>
                {models.map((m) => (
                  <option key={m.model} value={m.model}>
                    {m.model}
                  </option>
                ))}
              </Select>
            </div>
          ),
        )}
        <div className="space-y-1">
          <Label htmlFor="route-limit">Wait at most (ms)</Label>
          <Input id="route-limit" type="number" min={50} max={2000} className="w-28" value={limit} onChange={(e) => setLimit(e.target.value)} />
        </div>
      </div>
      <ErrorNotice error={save.error} />
      <div className="flex gap-2">
        <Button type="submit" disabled={!ready || save.isPending}>
          Create
        </Button>
        <Button variant="ghost" onClick={onDone}>
          Cancel
        </Button>
      </div>
      <ConfirmDialog
        open={confirming}
        title={`Send request text to ${receiverNames}?`}
        description={`Once the share is above 0, text from requests that use this config is sent to ${receiverNames} to choose a model.`}
        confirmLabel="Create"
        variant="default"
        onConfirm={create}
        onCancel={() => setConfirming(false)}
      />
    </form>
  );
}

function Routing({ config, admin }: { config: Config; admin: boolean }) {
  const node = smartNode(config.body) as SmartNode;
  const settings = node.strategy.smart;
  const save = useSaveConfig();
  const api = useApi();
  const keys = useQuery({
    queryKey: ["keys", "all"],
    queryFn: async () => unwrap(await api.GET("/keys", { params: { query: { limit: 1000 } } })).data,
  });
  const summary = useRoutePickSummary(config.id);
  const [table, setTable] = useState(settings.table);
  const [share, setShare] = useState(settings.share);
  const names = node.targets.map((t) => t.name);
  const using = (keys.data ?? []).filter((k) => k.config_id === config.id);
  const changed = share !== settings.share || JSON.stringify(table) !== JSON.stringify(settings.table);
  const d = summary.data;

  const submit = () => {
    // Change a copy of the stored body, wherever in it the smart part is.
    const body = structuredClone(config.body) as Record<string, unknown>;
    const part = smartNode(body) as SmartNode;
    part.strategy.smart = { ...part.strategy.smart, table, share };
    save.mutate({ id: config.id, name: config.name, body });
  };

  return (
    <div className="space-y-3">
      <div className="card space-y-3">
        <p className="text-sm">
          Models, weakest first: {node.targets.map((t) => `${t.name} (${t.model ?? "group"})`).join(", ")}. Default:{" "}
          {settings.default}. Read by {settings.decision.model}
          {settings.decision.backup && `, then ${settings.decision.backup}`}.
        </p>
        <TypeTable answers={settings.answers} targets={names} table={table} disabled={!admin} onChange={setTable} />
        <div className="space-y-1">
          <Label htmlFor="route-share">Share of conversations routed by type</Label>
          <div className="flex items-center gap-3">
            <input
              id="route-share"
              type="range"
              className="accent-accent"
              min={0}
              max={100}
              disabled={!admin}
              value={share}
              aria-valuetext={share === 0 ? "Off" : `${share}%`}
              onChange={(e) => setShare(Number(e.target.value))}
            />
            <strong className="text-sm">{share === 0 ? "Off" : `${share}%`}</strong>
          </div>
        </div>
        <ErrorNotice error={save.error} />
        {admin && (
          <Button disabled={!changed || save.isPending} onClick={submit}>
            Save
          </Button>
        )}
        <p className="text-sm">
          {using.length === 0 ? "No key uses this config yet." : `Used by ${using.map((k) => k.name).join(", ")}.`}{" "}
          <Link to="/keys" className="link">
            Keys
          </Link>
          {" · "}
          <Link to="/benchmarks" className="link">
            Test it with a benchmark
          </Link>
        </p>
      </div>
      <ErrorNotice error={summary.error} />
      {d && d.requests === 0 && <p className="text-sm text-muted">No requests routed in the last 7 days.</p>}
      {d && d.requests > 0 && (
        <>
          <Table aria-label="Requests routed, last 7 days">
            <THead>
              <TR>
                <TH>What happened</TH>
                <TH>Model</TH>
                <TH>Requests</TH>
                <TH>Label cost</TH>
              </TR>
            </THead>
            <TBody>
              {d.groups.map((g) => (
                <TR key={`${g.reason} ${g.target}`}>
                  <TD>{reasons[g.reason] ?? g.reason}</TD>
                  <TD>{g.target}</TD>
                  <TD>{g.requests}</TD>
                  <TD>{g.reason === "slow" ? "not counted" : usd(g.label_cost_usd)}</TD>
                </TR>
              ))}
            </TBody>
          </Table>
          <p className="text-sm text-muted">
            Labels cost {usd(d.label_cost_usd)}. Reading added {d.mean_label_ms} ms on average, {d.p95_label_ms} ms for the slowest
            5%. Late answers are billed too. Their cost is in Analytics, not here.{d.dropped > 0 && ` ${d.dropped} not recorded because the gateway was busy.`}
          </p>
        </>
      )}
    </div>
  );
}

/** TableTargets says where each smart config's table sends one type. */
export function TableTargets({ kind, difficulty }: { kind: string; difficulty: string }) {
  const configs = useConfigs();
  return smartConfigs(configs.data ?? []).map((c) => {
    const s = (smartNode(c.body) as SmartNode).strategy.smart;
    return (
      <p key={c.id} className="text-sm">
        {c.name} sends this type to <strong>{s.table[kind]?.[difficulty] ?? s.default}</strong>.
      </p>
    );
  });
}
