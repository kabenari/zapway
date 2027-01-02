import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Input, Select } from "@/components/ui/input";
import { type ConfigNode, number, set, toGroup, toModel } from "@/lib/configBody";

interface NodeProps {
  node: ConfigNode;
  path: string;
  weighted: boolean;
  onChange: (n: ConfigNode) => void;
  onRemove?: (() => void) | undefined;
}

const field = "flex items-center gap-2 text-sm";

function CodesInput({ path, codes, onChange }: { path: string; codes: number[] | undefined; onChange: (c: number[] | undefined) => void }) {
  // Local text, so a trailing comma survives typing.
  const [text, setText] = useState((codes ?? []).join(", "));
  return (
    <label className={field}>
      Fall back on status
      <Input
        aria-label={`${path} status codes`}
        className="w-40"
        placeholder="any error"
        value={text}
        onChange={(e) => {
          setText(e.target.value);
          const list = e.target.value
            .split(",")
            .map((s) => Number(s.trim()))
            .filter((n) => Number.isInteger(n) && n > 0);
          onChange(list.length > 0 ? list : undefined);
        }}
      />
    </label>
  );
}

// SaverInputs edits the cheaper model a headroom group moves to when the
// caller's budget is nearly used.
function SaverInputs({ path, node, onChange }: { path: string; node: ConfigNode; onChange: (n: ConfigNode) => void }) {
  const saver = node.strategy?.saver;
  const change = (model: string, at: number | undefined) => {
    const next = { ...(model && { model }), ...(at !== undefined && { at_percent: at }) };
    onChange({ ...node, strategy: { mode: "headroom", ...(Object.keys(next).length > 0 && { saver: next }) } });
  };
  return (
    <>
      <label className={field}>
        Saver model
        <Input
          aria-label={`${path} saver model`}
          className="w-72 font-mono"
          list="model-slugs"
          placeholder="none"
          value={saver?.model ?? ""}
          onChange={(e) => change(e.target.value, saver?.at_percent ?? (e.target.value ? 80 : undefined))}
        />
      </label>
      {saver && (
        <label className={field}>
          Use it from this % of the budget
          <Input
            aria-label={`${path} saver percent`}
            className="w-20"
            inputMode="numeric"
            value={saver.at_percent ?? ""}
            onChange={(e) => change(saver.model ?? "", number(e.target.value))}
          />
        </label>
      )}
    </>
  );
}

function Node({ node, path, weighted, onChange, onRemove }: NodeProps) {
  const group = node.targets !== undefined;
  const mode = node.strategy?.mode ?? "";
  const retry = node.retry ?? {};
  const setTarget = (i: number, t: ConfigNode) => onChange({ ...node, targets: node.targets?.map((x, j) => (j === i ? t : x)) ?? [] });
  return (
    <fieldset className="space-y-2 rounded border border-line p-3">
      <legend className="text-sm font-medium">{path}</legend>
      <div className="flex flex-wrap items-center gap-3">
        <Select
          aria-label={`${path} type`}
          className="w-32"
          value={group ? "group" : "model"}
          onChange={(e) => onChange(e.target.value === "group" ? toGroup(node) : toModel(node))}
        >
          <option value="model">Model</option>
          <option value="group">Group</option>
        </Select>
        {group ? (
          <Select
            aria-label={`${path} strategy`}
            className="w-40"
            value={mode}
            onChange={(e) => onChange(set(node, "strategy", { mode: e.target.value }))}
          >
            {mode === "" && <option value="">Not set</option>}
            <option value="fallback">Fallback</option>
            <option value="loadbalance">Load balance</option>
            <option value="roundrobin">Round robin</option>
            <option value="headroom">Headroom</option>
            <option value="single">Single</option>
          </Select>
        ) : (
          <Input
            aria-label={`${path} model`}
            className="w-72 font-mono"
            list="model-slugs"
            placeholder="provider/model"
            value={node.model ?? ""}
            onChange={(e) => onChange({ ...node, model: e.target.value })}
          />
        )}
        {weighted && (
          <label className={field}>
            Weight
            <Input
              aria-label={`${path} weight`}
              className="w-20"
              inputMode="decimal"
              placeholder="1"
              value={node.weight ?? ""}
              onChange={(e) => onChange(set(node, "weight", number(e.target.value)))}
            />
          </label>
        )}
        {onRemove && (
          <Button variant="outline" size="sm" aria-label={`Remove ${path}`} onClick={onRemove}>
            Remove
          </Button>
        )}
      </div>
      <div className="flex flex-wrap items-center gap-3">
        {group && mode === "fallback" && (
          <CodesInput
            path={path}
            codes={node.strategy?.on_status_codes}
            onChange={(c) => onChange(set(node, "strategy", c ? { mode, on_status_codes: c } : { mode }))}
          />
        )}
        {group && mode === "headroom" && <SaverInputs path={path} node={node} onChange={onChange} />}
        <label className={field}>
          Retries
          <Input
            aria-label={`${path} retries`}
            className="w-20"
            inputMode="numeric"
            placeholder="inherit"
            value={retry.attempts ?? ""}
            onChange={(e) => {
              const n = number(e.target.value);
              onChange(set(node, "retry", n === undefined ? undefined : { ...retry, attempts: n }));
            }}
          />
        </label>
        {node.retry && (
          <label className={field}>
            Backoff
            <Select
              aria-label={`${path} backoff`}
              className="w-36"
              value={retry.backoff ?? ""}
              onChange={(e) => {
                const next = { ...retry };
                if (e.target.value) next.backoff = e.target.value;
                else delete next.backoff;
                onChange({ ...node, retry: next });
              }}
            >
              <option value="">Default</option>
              <option value="none">None</option>
              <option value="fixed">Fixed</option>
              <option value="exponential">Exponential</option>
            </Select>
          </label>
        )}
        <label className={field}>
          Timeout (ms)
          <Input
            aria-label={`${path} timeout`}
            className="w-28"
            inputMode="numeric"
            placeholder="inherit"
            value={node.request_timeout_ms ?? ""}
            onChange={(e) => onChange(set(node, "request_timeout_ms", number(e.target.value)))}
          />
        </label>
      </div>
      {group && (
        <div className="space-y-2 pl-4">
          {node.targets?.map((t, i) => (
            <Node
              // Targets have no ids; position is their identity.
              key={i}
              node={t}
              path={`${path}.${i + 1}`}
              weighted={mode === "loadbalance" || mode === "roundrobin" || mode === "headroom"}
              onChange={(next) => setTarget(i, next)}
              onRemove={() => onChange({ ...node, targets: node.targets?.filter((_, j) => j !== i) ?? [] })}
            />
          ))}
          <Button
            variant="outline"
            size="sm"
            aria-label={`Add target to ${path}`}
            onClick={() => onChange({ ...node, targets: [...(node.targets ?? []), { model: "" }] })}
          >
            Add target
          </Button>
        </div>
      )}
    </fieldset>
  );
}

/** ConfigBuilder edits the targets tree of a routing config. */
export function ConfigBuilder({ body, slugs, onChange }: { body: ConfigNode; slugs: string[]; onChange: (n: ConfigNode) => void }) {
  return (
    <div className="space-y-2">
      <datalist id="model-slugs">
        {slugs.map((s) => (
          <option key={s} value={s} />
        ))}
      </datalist>
      {body.strategy?.mode === "smart" ? (
        <p className="text-sm text-muted">
          This config routes by request type. Change it under{" "}
          <Link to="/smart-routing" className="link">
            Smart routing
          </Link>
          , or in the JSON tab.
        </p>
      ) : (
        <Node node={body} path="Root" weighted={false} onChange={onChange} />
      )}
      {body.conditions && (
        <p className="text-sm text-muted">{body.conditions.length} condition(s) are kept. Edit them in the JSON tab.</p>
      )}
    </div>
  );
}
