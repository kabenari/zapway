import { type FormEvent, useState } from "react";
import { useKeySources, usePutKeySources } from "@/api/lockdown";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

/** KeySources shows, and lets an admin change, the addresses a key may be used from. */
export function KeySources({ keyId, admin }: { keyId: string; admin: boolean }) {
  const q = useKeySources(keyId);
  const put = usePutKeySources(keyId);
  const [typed, setTyped] = useState<string>();
  const saved = q.data?.sources.join(", ") ?? "";
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const list = (typed ?? saved).split(/[\s,]+/).filter(Boolean);
    put.mutate(list, { onSuccess: () => setTyped(undefined) });
  };
  return (
    <section aria-labelledby="sources-title" className="space-y-2">
      <h2 id="sources-title" className="text-lg font-semibold">
        Allowed addresses
      </h2>
      <ErrorNotice error={q.error ?? put.error} />
      {q.data && (
        <>
          <p className="text-sm text-muted">
            {q.data.sources.length === 0 ? "The key works from any address." : `The key works only from: ${saved}.`}
          </p>
          {admin && (
            <form noValidate onSubmit={submit} className="flex max-w-xl flex-wrap items-end gap-2">
              <div className="min-w-64 flex-1 space-y-1">
                <Label htmlFor="key-sources">IP addresses or CIDR ranges, comma separated; empty allows any</Label>
                <Input id="key-sources" value={typed ?? saved} onChange={(e) => setTyped(e.target.value)} placeholder="203.0.113.0/24" />
              </div>
              <Button type="submit" variant="outline" disabled={put.isPending}>
                Save addresses
              </Button>
            </form>
          )}
        </>
      )}
    </section>
  );
}
