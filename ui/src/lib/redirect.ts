/** safeRedirect accepts only a same-origin path: one leading "/", never "//" or "/\". */
export function safeRedirect(value: unknown): string {
  if (typeof value !== "string") return "/overview";
  if (!value.startsWith("/") || value.startsWith("//") || value.startsWith("/\\")) return "/overview";
  if (value === "/login" || value.startsWith("/login?")) return "/overview";
  return value;
}
