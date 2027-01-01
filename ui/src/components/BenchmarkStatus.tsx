import { Badge } from "@/components/ui/badge";

/** BenchmarkStatus shows where a run is. */
export function BenchmarkStatus({ status }: { status: string }) {
  return <Badge tone={status === "done" ? "green" : status === "failed" || status === "partial" ? "red" : "gray"}>{status}</Badge>;
}
