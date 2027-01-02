/** Icons drawn for zapway: plain 24x24 strokes that take the text colour. */
const paths = {
  overview: "M4 4h7v7H4zM13 4h7v4h-7zM13 11h7v9h-7zM4 14h7v6H4z",
  analytics: "M4 20h16M7 17v-6M12 17V5M17 17v-9",
  logs: "M8 6h12M8 12h12M8 18h12M4 6h.01M4 12h.01M4 18h.01",
  audit: "M6 3h9l4 4v14H6zM14 3v5h5M9 13h7M9 17h5",
  security: "M12 3l8 3v5c0 5-3.5 8.5-8 10-4.5-1.5-8-5-8-10V6zM9 12l2 2 4-4",
  alerts: "M6 16V11a6 6 0 0112 0v5l2 2H4zM10 21h4",
  settings: "M4 6h9M17 6h3M4 12h3M11 12h9M4 18h11M19 18h1M15 4v4M9 10v4M17 16v4",
  providers: "M4 5h16v5H4zM4 14h16v5H4zM8 7.5h.01M8 16.5h.01",
  models: "M12 3l8 4.5v9L12 21l-8-4.5v-9zM4 7.5l8 4.5 8-4.5M12 12v9",
  configs: "M4 7h10M18 7h2M4 17h4M12 17h8M16 5v4M10 15v4",
  routing: "M4 12h6l4-6h6M10 12l4 6h6M18 4l2 2-2 2M18 16l2 2-2 2",
  keys: "M8 19a4 4 0 100-8 4 4 0 000 8zM11 12l8-8M16 7l3 3",
  policies: "M5 4h14v16H5zM9 9l1.5 1.5L14 7M9 16h6",
  guardrails: "M12 3l8 3v5c0 5-3.5 8.5-8 10-4.5-1.5-8-5-8-10V6zM8 11.5h8",
  teams: "M9 11a3 3 0 100-6 3 3 0 000 6zM3 20c0-3.5 2.5-6 6-6s6 2.500 6 6M16 5.5a3 3 0 010 5.500M18 14c2 1 3 3 3 6",
  users: "M12 12a4 4 0 100-8 4 4 0 000 8zM4 21c0-4 3.5-6 8-6s8 2 8 6",
  playground: "M7 4l12 8-12 8z",
  mcp: "M9 3v5M15 3v5M7 8h10v4a5 5 0 01-10 0zM12 17v4",
  skills: "M12 3l2.6 5.6 6 .8-4.4 4.2 1.1 6-5.3-3-5.3 3 1.1-6L3.400 9.400l6-.8z",
  datasets: "M4 5h16v14H4zM4 10h16M4 15h16M10 5v14",
  benchmarks: "M5 20V10M12 20V4M19 20v-7M3 20h18",
  collapse: "M14 6l-6 6 6 6",
  expand: "M10 6l6 6-6 6",
  menu: "M4 6h16M4 12h16M4 18h16",
  close: "M6 6l12 12M18 6L6 18",
  logo: "M13 3L5 14h6l-1 7 9-12h-6z",
  check: "M5 12l5 5 9-10",
} as const;

export type IconName = keyof typeof paths;

/** Icon is decoration: the text beside it, or its button's label, names it. */
export function Icon({ name, className = "size-4" }: { name: IconName; className?: string }) {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      className={`shrink-0 ${className}`}
    >
      <path d={paths[name]} />
    </svg>
  );
}
