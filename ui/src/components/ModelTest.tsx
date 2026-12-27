import { useTestModel } from "@/api/modelTest";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";

const tones = { ok: "green", failed: "red", unsupported: "gray" } as const;
const titles = { ok: "Works", failed: "Failed", unsupported: "Not supported" } as const;

/** ModelTest is a Test button and the outcome of one small real call. */
export function ModelTest({ modelId, slug }: { modelId: string; slug: string }) {
  const test = useTestModel();
  const r = test.data;
  return (
    <div className="space-y-1">
      <Button
        variant="outline"
        size="sm"
        aria-label={`Test ${slug}`}
        title="Makes one small real call to the provider"
        disabled={test.isPending}
        onClick={() => test.mutate(modelId)}
      >
        {test.isPending ? "Testing..." : "Test"}
      </Button>
      <ErrorNotice error={test.error} />
      {r && (
        <div role="status" className="max-w-md space-y-1 text-sm whitespace-normal break-words">
          <p>
            <Badge tone={tones[r.status]}>{titles[r.status]}</Badge> <span>{r.message}</span>
          </p>
          {r.provider_error && <p>Provider said: {r.provider_error}</p>}
          {r.reply && <p>Reply: {r.reply}</p>}
          <p className="text-slate-500">
            {r.latency_ms} ms
            {r.status === "ok" ? ` · ${r.priced ? `$${r.cost_usd}` : "no price"}` : ""}
          </p>
        </div>
      )}
    </div>
  );
}
