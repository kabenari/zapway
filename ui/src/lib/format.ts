const count = new Intl.NumberFormat("en-US");

/** formatCount groups thousands. */
export const formatCount = (n: number) => count.format(n);

/** formatUsd shows a nano-USD amount. Small amounts keep enough digits to be non-zero. */
export function formatUsd(nano: number): string {
  const usd = nano / 1e9;
  const digits = usd !== 0 && Math.abs(usd) < 1 ? 6 : 2;
  return `$${usd.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: digits })}`;
}

/** formatMs shows a latency; null means there were no requests. */
export function formatMs(ms: number | null | undefined): string {
  return ms === null || ms === undefined ? "–" : `${formatCount(ms)} ms`;
}

/** formatPercent shows part of whole, or a dash when whole is zero. */
export function formatPercent(part: number, whole: number): string {
  return whole > 0 ? `${((100 * part) / whole).toFixed(1)}%` : "–";
}
