import type { Period } from "@/api/wi24Queries";

export const periods: Period[] = ["daily", "weekly", "monthly", "total"];
export const textarea = "w-full rounded-lg border border-line-strong bg-page px-3 py-1 font-mono text-xs disabled:bg-soft disabled:opacity-60";
export const MAX = 1_000_000_000;

export const lines = (s: string) =>
  s
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);

/** nextDeny keeps "[] denies nothing" as written when the box was and still is empty. */
export function nextDeny(text: string, before: string[] | null | undefined): string[] | undefined {
  const list = lines(text);
  if (list.length > 0) return list;
  return before && before.length === 0 ? [] : undefined;
}

export function NoLimit({ what, checked, onChange }: { what: string; checked: boolean; onChange: (v: boolean) => void }) {
  return (
    <label className="flex items-center gap-2 text-sm">
      <input type="checkbox" aria-label={`No limit on ${what}`} checked={checked} onChange={(e) => onChange(e.target.checked)} />
      No limit
    </label>
  );
}
