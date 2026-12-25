import { Input, Select } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import type { Field, FieldValues } from "@/lib/providerForm";

const textarea = "w-full rounded-md border border-slate-300 bg-white px-3 py-1 font-mono text-xs";

interface Props {
  idPrefix: string;
  fields: Field[];
  values: FieldValues;
  onChange: (values: FieldValues) => void;
}

/** ProviderFields renders the manifest's fields, so a new provider type needs no UI change. */
export function ProviderFields({ idPrefix, fields, values, onChange }: Props) {
  return (
    <>
      {fields.map((f) => {
        const id = `${idPrefix}-${f.name}`;
        const set = (v: string) => onChange({ ...values, [f.name]: v });
        const value = values[f.name] ?? "";
        const help = f.help ? `${id}-help` : undefined;
        let control;
        if (f.type === "bool") {
          control = (
            <input
              id={id}
              type="checkbox"
              className="block h-4 w-4"
              aria-describedby={help}
              checked={(values[f.name] ?? f.default) === "true"}
              onChange={(e) => set(String(e.target.checked))}
            />
          );
        } else if (f.type === "select") {
          control = (
            <Select id={id} aria-describedby={help} value={value || (f.default ?? "")} onChange={(e) => set(e.target.value)}>
              {!f.default && <option value="">Not set</option>}
              {f.options?.map((o) => (
                <option key={o} value={o}>
                  {o}
                </option>
              ))}
            </Select>
          );
        } else if (f.type === "text") {
          control = (
            <textarea
              id={id}
              rows={5}
              className={textarea}
              autoComplete="off"
              spellCheck={false}
              aria-describedby={help}
              value={value}
              onChange={(e) => set(e.target.value)}
            />
          );
        } else {
          control = (
            <Input
              id={id}
              type={f.secret ? "password" : "text"}
              autoComplete="off"
              inputMode={f.type === "int" ? "numeric" : undefined}
              placeholder={f.default ?? ""}
              aria-describedby={help}
              value={value}
              onChange={(e) => set(e.target.value)}
            />
          );
        }
        return (
          <div key={f.name} className="space-y-1">
            <Label htmlFor={id}>{f.label}</Label>
            {control}
            {f.help && (
              <p id={help} className="text-xs text-slate-500">
                {f.help}
              </p>
            )}
          </div>
        );
      })}
    </>
  );
}
