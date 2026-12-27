import { Link } from "@tanstack/react-router";
import { useLimitPolicies } from "@/api/policies";
import { ErrorNotice } from "@/components/ErrorNotice";
import { describePolicy } from "@/components/PolicySelect";

/** PolicyCards picks a limit policy from cards. One that does not state every limit cannot be picked. */
export function PolicyCards({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const q = useLimitPolicies();
  return (
    <fieldset className="space-y-2">
      <legend className="sr-only">Policy</legend>
      {q.data?.map((p) => (
        <label
          key={p.id}
          className="flex cursor-pointer items-start gap-3 rounded-xl border border-line p-3 has-checked:border-accent has-checked:bg-accent-soft has-checked:text-accent-ink has-disabled:cursor-not-allowed"
        >
          <input
            type="radio"
            name="policy"
            className="mt-1"
            aria-label={p.name}
            aria-describedby={`policy-${p.id}`}
            disabled={!p.complete}
            checked={value === p.id}
            onChange={() => onChange(p.id)}
          />
          <span className="text-sm">
            <span className="block font-medium">{p.name}</span>
            <span id={`policy-${p.id}`} className="block">
              {p.complete ? describePolicy(p) : "Not complete: edit it on the Policies page first."}
            </span>
          </span>
        </label>
      ))}
      {q.data?.length === 0 && (
        <p className="text-sm text-muted">
          No policy yet. A policy holds the models, rate limits and budget a key gets.{" "}
          <Link to="/policies" className="link">
            Create a policy first
          </Link>
        </p>
      )}
      <ErrorNotice error={q.error} />
    </fieldset>
  );
}
