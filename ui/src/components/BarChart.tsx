/** Bar is one labelled value of a chart. */
export interface Bar {
  label: string;
  value: number;
  /** text is the formatted value. */
  text: string;
}

/** BarList draws one horizontal bar per item, scaled to the largest. */
export function BarList({ label, bars }: { label: string; bars: Bar[] }) {
  const max = Math.max(1, ...bars.map((b) => b.value));
  return (
    <ul aria-label={label} className="space-y-1 text-sm">
      {bars.map((b, i) => (
        <li key={i} className="grid grid-cols-[minmax(0,2fr)_minmax(0,3fr)_auto] sm:grid-cols-[14rem_1fr_8rem] items-center gap-3" title={`${b.label}: ${b.text}`}>
          <span className="truncate">{b.label}</span>
          <svg aria-hidden="true" className="h-3 w-full">
            <rect width={`${(100 * b.value) / max}%`} height="100%" rx="4" className="fill-accent" />
          </svg>
          <span className="text-right tabular-nums">{b.text}</span>
        </li>
      ))}
    </ul>
  );
}

/** ColumnChart draws one column per point in time order, with a hover title on each slot. */
export function ColumnChart({ label, bars }: { label: string; bars: Bar[] }) {
  const max = Math.max(0, ...bars.map((b) => b.value));
  const slot = 100 / Math.max(1, bars.length);
  const peak = bars.find((b) => b.value === max);
  return (
    <figure className="space-y-1 text-xs text-muted">
      <figcaption>
        {label}. Peak: {max > 0 && peak ? `${peak.text} (${peak.label})` : "none"}
      </figcaption>
      <svg role="img" aria-label={label} className="h-40 w-full border-b border-line">
        {bars.map((b, i) => {
          const h = max > 0 ? (100 * b.value) / max : 0;
          return (
            <g key={i}>
              <title>{`${b.label}: ${b.text}`}</title>
              <rect x={`${i * slot}%`} width={`${slot}%`} height="100%" fill="transparent" />
              <rect x={`${i * slot + slot * 0.1}%`} y={`${100 - h}%`} width={`${slot * 0.8}%`} height={`${h}%`} rx="2" className="fill-accent" />
            </g>
          );
        })}
      </svg>
      <div className="flex justify-between">
        <span>{bars[0]?.label}</span>
        <span>{bars[bars.length - 1]?.label}</span>
      </div>
      {/* The same numbers for a screen reader, which cannot read the columns. */}
      <div className="sr-only">
        <table aria-label={`${label}, as a table`}>
          <tbody>
            {bars.map((b, i) => (
              <tr key={i}>
                <th scope="row">{b.label}</th>
                <td>{b.text}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </figure>
  );
}
