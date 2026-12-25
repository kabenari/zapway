import type { ProviderManifest } from "@/api/queries";

export type AuthMode = ProviderManifest["auth_modes"][number];
export type Field = AuthMode["fields"][number];
/** FieldValues holds what the admin typed, keyed by field name. Absent means "use the default". */
export type FieldValues = Record<string, string>;

/** modeById returns the named mode, or the first one (the manifest default). */
export function modeById(m: ProviderManifest | undefined, id: string): AuthMode | undefined {
  return m?.auth_modes.find((a) => a.id === id) ?? m?.auth_modes[0];
}

export const secretFields = (mode: AuthMode | undefined) => mode?.fields.filter((f) => f.secret) ?? [];
export const settingFields = (mode: AuthMode | undefined) => mode?.fields.filter((f) => !f.secret) ?? [];

/** buildSettings makes the provider's settings object. Values equal to the manifest default are left out. */
export function buildSettings(mode: AuthMode | undefined, values: FieldValues): Record<string, unknown> {
  const out: Record<string, unknown> = mode ? { auth_mode: mode.id } : {};
  for (const f of settingFields(mode)) {
    const v = values[f.name]?.trim() ?? "";
    const def = f.default ?? (f.type === "bool" ? "false" : "");
    if (v === "" || v === def) continue;
    out[f.name] = f.type === "bool" ? v === "true" : f.type === "int" ? Number(v) : v;
  }
  return out;
}

/**
 * buildSecret makes the credential value: the raw value for a mode with one
 * secret field, or one JSON object keyed by field name when it has several
 * (what the Bedrock adapter reads). Undefined means nothing was typed.
 */
export function buildSecret(mode: AuthMode | undefined, values: FieldValues): string | undefined {
  const fields = secretFields(mode);
  const filled = fields.flatMap((f) => (values[f.name] ? [[f.name, values[f.name]] as const] : []));
  if (filled.length === 0) return undefined;
  if (fields.length === 1) return filled[0]?.[1];
  return JSON.stringify(Object.fromEntries(filled));
}

/** fieldProblem returns why the values cannot be sent, or undefined. */
export function fieldProblem(fields: Field[], values: FieldValues): string | undefined {
  for (const f of fields) {
    const v = values[f.name]?.trim() ?? "";
    if (f.required && !f.default && f.type !== "bool" && v === "") return `Enter ${f.label}.`;
    if (f.type === "int" && v !== "" && !/^\d+$/.test(v)) return `${f.label} is a whole number.`;
  }
  return undefined;
}

/** valuesFromSettings turns stored settings back into form values. */
export function valuesFromSettings(settings: Record<string, unknown>): FieldValues {
  return Object.fromEntries(
    Object.entries(settings)
      .filter(([k]) => k !== "auth_mode")
      .map(([k, v]) => [k, String(v)]),
  );
}
