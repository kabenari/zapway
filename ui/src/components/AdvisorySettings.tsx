import { useAdvisories, useAllowAdvisories } from "@/api/security";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Button } from "@/components/ui/button";

const day = 24 * 60 * 60 * 1000;
const names: Record<string, string> = {
  "osv-go": "OSV, Go",
  "osv-npm": "OSV, npm",
  "github-zapway": "zapway's GitHub advisories",
};

function age(fetched: string | null) {
  if (!fetched) return "never downloaded";
  const days = Math.floor((Date.now() - new Date(fetched).getTime()) / day);
  return days < 1 ? "less than a day old" : `${days} day${days === 1 ? "" : "s"} old`;
}

/** AdvisorySettings allows the vulnerability lists to be downloaded and shows how old they are. */
export function AdvisorySettings() {
  const q = useAdvisories();
  const allow = useAllowAdvisories();
  return (
    <section aria-labelledby="advisories-title" className="space-y-2">
      <h2 id="advisories-title" className="text-lg font-semibold">
        Known vulnerabilities
      </h2>
      <p className="max-w-2xl text-sm text-slate-600">
        The gateway downloads public advisory lists once a day and compares them with its own components on this
        machine. Nothing about this installation is sent. It needs internet access; the npm list is about 230 MB.
      </p>
      <ErrorNotice error={q.error ?? allow.error} />
      {q.data && (
        <>
          <p className="text-sm">
            Downloads are {q.data.enabled ? "allowed" : "off"}. {q.data.components} components checked.
          </p>
          <ul className="text-sm text-slate-600">
            {q.data.sources.map((s) => (
              <li key={s.source}>
                {names[s.source] ?? s.source}: {age(s.fetched_at)}
                {s.error && `. Last try: ${s.error}`}
              </li>
            ))}
          </ul>
          <Button variant="outline" size="sm" disabled={allow.isPending} onClick={() => allow.mutate(!q.data.enabled)}>
            {q.data.enabled ? "Stop downloads" : "Allow downloads"}
          </Button>
        </>
      )}
    </section>
  );
}
