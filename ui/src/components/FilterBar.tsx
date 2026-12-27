import { type ReactNode, useState } from "react";
import { Input } from "@/components/ui/input";

/**
 * useFilter narrows the rows already loaded to those whose text holds what was
 * typed. bar is the box to type into.
 */
export function useFilter<T>(rows: T[], what: string, text: (row: T) => string, more = false): { shown: T[]; bar: ReactNode } {
  const [typed, setTyped] = useState("");
  const wanted = typed.trim().toLowerCase();
  const shown = wanted === "" ? rows : rows.filter((r) => text(r).toLowerCase().includes(wanted));
  if (rows.length === 0) return { shown, bar: null };
  const bar = (
    <FilterBox>
      <Input type="search" aria-label={`Filter ${what}`} placeholder={`Filter ${what}`} className="w-full sm:w-72" value={typed} onChange={(e) => setTyped(e.target.value)} />
      <p className="text-xs text-muted" role="status">
        {wanted === "" ? `${rows.length} ${more ? "loaded" : "in all"}` : `${shown.length} of ${rows.length} shown`}
        {more && wanted !== "" ? ". Load more to search the rest." : ""}
      </p>
    </FilterBox>
  );
  return { shown, bar };
}

/** FilterBox is the strip above a list that holds its filters. */
export function FilterBox({ children }: { children: ReactNode }) {
  return <div className="flex flex-wrap items-center gap-3 rounded-xl border border-line px-3 py-2">{children}</div>;
}
