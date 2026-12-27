/** RANGES are the time ranges the usage screens offer. */
export const RANGES = { "24h": "Last 24 hours", "7d": "Last 7 days", "30d": "Last 30 days", month: "Month to date" };
export type Range = keyof typeof RANGES;

const HOUR = 3_600_000;

/** rangeStart is the start of a range, as the API takes it. Months are UTC. */
export function rangeStart(range: Range): string {
  const now = new Date();
  if (range === "month") return new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), 1)).toISOString();
  const hours = { "24h": 24, "7d": 24 * 7, "30d": 24 * 30 }[range];
  return new Date(now.getTime() - hours * HOUR).toISOString();
}

/** pointLabel is a series time, to the hour or the day. */
export const pointLabel = (time: string, range: Range) => time.slice(0, range === "24h" ? 16 : 10).replace("T", " ");
