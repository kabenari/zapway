import { useState } from "react";
import type { DatasetRow } from "@/api/datasetQueries";
import { textarea } from "@/components/fields";
import { Button } from "@/components/ui/button";

const PAGE = 20;

/** DatasetRows edits rows by hand, a page at a time. */
export function DatasetRows({ rows, onChange }: { rows: DatasetRow[]; onChange: (rows: DatasetRow[]) => void }) {
  const [page, setPage] = useState(0);
  const pages = Math.max(1, Math.ceil(rows.length / PAGE));
  const at = Math.min(page, pages - 1);
  const set = (i: number, patch: Partial<DatasetRow>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));

  return (
    <div className="space-y-3">
      {rows.slice(at * PAGE, (at + 1) * PAGE).map((r, k) => {
        const i = at * PAGE + k;
        return (
          <fieldset key={i} className="grid gap-2 rounded-xl border border-line p-3 sm:grid-cols-[1fr_1fr_auto]">
            <legend className="px-1 text-xs text-muted">Row {i + 1}</legend>
            <label className="flex flex-col gap-1 text-sm">
              Prompt {i + 1}
              <textarea className={textarea} rows={3} value={r.prompt} onChange={(e) => set(i, { prompt: e.target.value })} />
            </label>
            <label className="flex flex-col gap-1 text-sm">
              Expected {i + 1} (optional)
              <textarea className={textarea} rows={3} value={r.expected ?? ""} onChange={(e) => set(i, { expected: e.target.value })} />
            </label>
            <Button type="button" variant="ghost" size="sm" aria-label={`Remove row ${i + 1}`} onClick={() => onChange(rows.filter((_, j) => j !== i))}>
              Remove
            </Button>
          </fieldset>
        );
      })}
      <div className="flex flex-wrap items-center gap-3">
        <Button
          type="button"
          variant="outline"
          size="sm"
          onClick={() => {
            onChange([...rows, { prompt: "" }]);
            setPage(Math.floor(rows.length / PAGE));
          }}
        >
          Add row
        </Button>
        {pages > 1 && (
          <>
            <Button type="button" variant="outline" size="sm" disabled={at === 0} onClick={() => setPage(at - 1)}>
              Previous
            </Button>
            <span className="text-sm text-muted">
              Page {at + 1} of {pages}
            </span>
            <Button type="button" variant="outline" size="sm" disabled={at === pages - 1} onClick={() => setPage(at + 1)}>
              Next
            </Button>
          </>
        )}
      </div>
    </div>
  );
}
