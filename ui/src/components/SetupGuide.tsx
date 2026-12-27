import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { useUsage } from "@/api/analytics";
import { usePlaygroundSlugs } from "@/api/playground";
import { useLimitPolicies } from "@/api/policies";
import { useKeys, useMe, useProviders } from "@/api/queries";
import { Icon } from "@/components/Icon";
import { Button } from "@/components/ui/button";

const DAY = 86_400_000;
// Hiding the guide lives in memory only: it comes back after a reload or a new sign-in.
const HIDDEN = ["ui", "setup-hidden"];

interface Step {
  title: string;
  help: string;
  done: boolean;
  to: "/providers" | "/providers/$providerId" | "/policies" | "/keys" | "/playground";
  params?: { providerId: string };
  action: string;
}

/** useSetup reads how far the gateway is set up. steps is undefined until all of it is known. */
function useSetup() {
  const [from] = useState(() => new Date(Date.now() - 365 * DAY).toISOString());
  const providers = useProviders();
  const slugs = usePlaygroundSlugs();
  const keys = useKeys();
  const policies = useLimitPolicies();
  const usage = useUsage({ from });
  if (!providers.data || !slugs.data || !keys.data || !policies.data || !usage.data) return undefined;

  const first = providers.data.pages[0]?.data[0];
  const hasPolicy = policies.data.some((p) => p.complete);
  const hasKey = (keys.data.pages[0]?.data.length ?? 0) > 0;
  const steps: Step[] = [
    {
      title: "Add a provider",
      help: "Where your models run. On the Providers page, press Add provider and paste its key.",
      done: first !== undefined,
      to: "/providers",
      action: "Add a provider",
    },
    {
      title: "Pick models",
      help: "Open the provider, press Discover models and import the ones you want.",
      done: slugs.data.length > 0,
      ...(first ? { to: "/providers/$providerId" as const, params: { providerId: first.id } } : { to: "/providers" as const }),
      action: "Pick models",
    },
    {
      title: "Create a key",
      help: hasPolicy
        ? "Your program sends this key instead of the provider's. Press Create key."
        : "A key needs a policy: the models, rate limits and budget it gets. Make the policy, then the key. A budget needs priced models; for a model without a price, tick No limit on budget.",
      done: hasKey,
      to: hasPolicy || hasKey ? "/keys" : "/policies",
      action: hasPolicy || hasKey ? "Create a key" : "Create a policy",
    },
    {
      title: "Send a request",
      help: "In the playground, choose your key and press Say hello.",
      done: usage.data.totals.requests > usage.data.totals.errors,
      to: "/playground",
      action: "Open the playground",
    },
  ];
  return steps;
}

function useHidden() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: HIDDEN, queryFn: () => false, initialData: false, staleTime: Infinity, gcTime: Infinity });
  return [q.data, (hidden: boolean) => qc.setQueryData(HIDDEN, hidden)] as const;
}

/** SetupGuide is the four steps to a first request, ticked from the gateway's own state. */
export function SetupGuide() {
  const steps = useSetup();
  const [hidden, setHidden] = useHidden();
  if (!steps || steps.every((s) => s.done)) return null;
  if (hidden) {
    return (
      <Button variant="ghost" size="sm" onClick={() => setHidden(false)}>
        Show setup guide
      </Button>
    );
  }
  const next = steps.findIndex((s) => !s.done);
  return (
    <section aria-label="Setup guide" className="card space-y-3">
      <div className="flex items-center justify-between gap-3">
        <h2 className="font-semibold">
          Set up your gateway: {steps.filter((s) => s.done).length} of {steps.length} done
        </h2>
        <Button variant="ghost" size="sm" onClick={() => setHidden(true)}>
          Hide guide
        </Button>
      </div>
      <ol className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        {steps.map((s, i) => (
          <li
            key={s.title}
            {...(i === next ? { "aria-current": "step" as const } : {})}
            className={`space-y-2 rounded-xl border p-3 ${i === next ? "border-accent" : "border-line"}`}
          >
            <p className="flex items-center gap-2 text-sm font-medium">
              <span className="flex size-6 shrink-0 items-center justify-center rounded-full bg-accent-soft text-xs text-accent-ink">
                {s.done ? <Icon name="check" className="size-3.5" /> : i + 1}
              </span>
              {s.title}
              <span className="sr-only">{s.done ? " (done)" : " (to do)"}</span>
            </p>
            {!s.done && <p className="text-sm text-muted">{s.help}</p>}
            {i === next && (
              <Button asChild variant="outline" size="sm">
                <Link to={s.to} {...(s.params ? { params: s.params } : {})}>
                  {s.action}
                </Link>
              </Button>
            )}
          </li>
        ))}
      </ol>
    </section>
  );
}

function Next() {
  const steps = useSetup();
  const [hidden] = useHidden();
  const i = steps?.findIndex((s) => !s.done) ?? -1;
  const step = steps?.[i];
  if (!step || hidden) return null;
  return (
    <p className="rounded-xl bg-accent-soft px-3 py-2 text-sm text-accent-ink">
      Setup step {i + 1} of 4: {step.title}. {step.help}{" "}
      <Link to={step.to} {...(step.params ? { params: step.params } : {})} className="font-medium underline">
        {step.action}
      </Link>{" "}
      ·{" "}
      <Link to="/overview" className="underline">
        Setup guide
      </Link>
    </p>
  );
}

/** SetupNext repeats the next setup step on the pages the guide sends an admin to. */
export function SetupNext() {
  return useMe().data?.role === "admin" ? <Next /> : null;
}
