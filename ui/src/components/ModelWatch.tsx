import { Link } from "@tanstack/react-router";
import { type ModelProblem, useAllowModelFeed, useModelWatch } from "@/api/modelWatch";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Button } from "@/components/ui/button";
import { Table, TBody, TD, TH, THead, TR } from "@/components/ui/table";

const day = 24 * 60 * 60 * 1000;

function age(at: string) {
  const days = Math.floor((Date.now() - new Date(at).getTime()) / day);
  return days < 1 ? "less than a day old" : `${days} day${days === 1 ? "" : "s"} old`;
}

function describe(p: ModelProblem) {
  if (p.kind === "removed") return "No longer in the provider's model list";
  if (p.kind === "missing_region") return `Not offered in region ${p.region}`;
  if (p.kind === "duplicate") return "Set up more than once on the same provider and region";
  if (!p.shutdown_date) return "Marked legacy by the provider";
  const date = p.shutdown_date.slice(0, 10);
  const from = p.date_source === "public_feed" ? " (public feed)" : "";
  return `${new Date(p.shutdown_date) <= new Date() ? "Shutdown date passed:" : "Shuts down on"} ${date}${from}`;
}

function suggestion(p: ModelProblem) {
  const r = p.replacement;
  if (!r) return "";
  const price = r.input_per_mtok === null ? "price unknown" : `$${r.input_per_mtok} in, $${r.output_per_mtok} out per 1M tokens`;
  return `${r.upstream_id}, ${price}${r.source === "similar_name" ? " (similar name; check before switching)" : ""}`;
}

/** candidates are the current model and the suggested replacement, as slugs. */
function candidates(p: ModelProblem) {
  const current = p.models[0] ?? "";
  const provider = current.slice(0, current.indexOf("/"));
  return [current, `${provider}/${p.replacement?.upstream_id ?? ""}`];
}

/** ModelWatch shows the set-up models that need attention. */
export function ModelWatch() {
  const q = useModelWatch();
  const allow = useAllowModelFeed();
  const data = q.data;
  const failed = data?.providers.filter((p) => p.error) ?? [];
  const unchecked = data?.providers.filter((p) => !p.supported).map((p) => p.provider) ?? [];
  return (
    <section aria-labelledby="watch-title" className="space-y-2">
      <h2 id="watch-title" className="text-lg font-semibold">
        Model watch
      </h2>
      <ErrorNotice error={q.error ?? allow.error} />
      {data && (
        <>
          {!data.enabled && <p role="status">The model watch is turned off on this gateway.</p>}
          {data.problems.length === 0 && <p className="text-sm text-muted">No problems found.</p>}
          {data.problems.length > 0 && (
            <Table aria-label="Model problems">
              <THead>
                <TR>
                  <TH>Models</TH>
                  <TH>Problem</TH>
                  <TH>Consider</TH>
                </TR>
              </THead>
              <TBody>
                {data.problems.map((p) => (
                  <TR key={`${p.kind} ${p.models.join()}`}>
                    <TD className="font-mono">{p.models.join(", ")}</TD>
                    <TD>
                      {describe(p)}
                      {p.checked_at && <span className="block text-xs text-muted">List {age(p.checked_at)}</span>}
                    </TD>
                    <TD>
                      {suggestion(p)}
                      {p.replacement && (
                        <Link className="link block" to="/benchmarks" search={{ models: candidates(p).join(",") }}>
                          Benchmark
                        </Link>
                      )}
                    </TD>
                  </TR>
                ))}
              </TBody>
            </Table>
          )}
          {failed.map((p) => (
            <p key={p.provider_id} className="text-sm text-muted">
              {p.provider}: the last check failed ({p.error}){" "}
              {p.fetched_at ? `The list in use is ${age(p.fetched_at)}.` : "Its models have not been checked."}
            </p>
          ))}
          {unchecked.length > 0 && <p className="text-sm text-muted">No model list to check for: {unchecked.join(", ")}.</p>}
          <p className="max-w-2xl text-sm text-muted">
            Shutdown dates come from the provider where it gives them. A public feed (deprecations.info, run by a community) adds dates for OpenAI,
            Anthropic and Gemini. It needs internet access and nothing about this installation is sent. It is {data.feed.enabled ? "allowed" : "off"}.
            {data.feed.enabled && (data.feed.fetched_at ? ` The copy is ${age(data.feed.fetched_at)}.` : " Not downloaded yet.")}
            {data.feed.error && ` Last try: ${data.feed.error}.`}
          </p>
          <Button variant="outline" size="sm" disabled={allow.isPending} onClick={() => allow.mutate(!data.feed.enabled)}>
            {data.feed.enabled ? "Stop the public feed" : "Allow the public feed"}
          </Button>
        </>
      )}
    </section>
  );
}
