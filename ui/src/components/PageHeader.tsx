import type { ReactNode } from "react";

/** PageHeader is a page's title, one line saying what it is for, and its one main action. */
export function PageHeader({ title, purpose, action }: { title: string; purpose: ReactNode; action?: ReactNode }) {
  return (
    <header className="flex flex-wrap items-start justify-between gap-3">
      <div className="min-w-0 space-y-1">
        <h1 className="text-xl font-semibold break-words">{title}</h1>
        <p className="max-w-2xl text-sm text-muted">{purpose}</p>
      </div>
      {action}
    </header>
  );
}
