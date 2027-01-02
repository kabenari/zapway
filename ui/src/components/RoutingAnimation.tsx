import { useEffect, useState } from "react";
import { type RoutePick, useNewestPicks } from "@/api/routePicks";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { reasons } from "@/lib/smartConfig";

const steps = [
  "A request comes in, for example “Translate hello”.",
  "A small decision model reads it: how hard is it, and what kind of task is it? Here: easy, translate.",
  "An easy request goes to a small model.",
  "The saving adds up. A hard request, “Find this bug”, goes to a strong model instead.",
  "A request marked private goes straight to your default model. The decision model never sees it.",
];

function Box({ x, y, w, label, className }: { x: number; y: number; w: number; label: string; className?: string }) {
  return (
    <g className={className}>
      <rect x={x} y={y} width={w} height={34} rx={8} className="fill-page stroke-line-strong" />
      <text x={x + w / 2} y={y + 22} textAnchor="middle" className="fill-ink text-xs">
        {label}
      </text>
    </g>
  );
}

const STEP_MS = 4000;

const still = () => window.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;

const typeOf = (p: RoutePick) => (p.kind ? `${p.kind}, ${p.difficulty}` : (reasons[p.reason] ?? p.reason));
const modelOf = (p: RoutePick) => (p.model ? `${p.provider}/${p.model}` : "");
const spent = (p: RoutePick) => {
  if (p.reason === "slow") return `${p.label_ms} ms, cost not counted`;
  return p.label_model ? `${p.label_ms} ms, $${Number(p.label_cost_usd.toPrecision(2))}` : "no delay, no cost";
};

/** Real plays the newest routed requests, one at a time. It never has their text. */
function Real({ picks, paused, onPause }: { picks: RoutePick[]; paused: boolean; onPause: () => void }) {
  const [at, setAt] = useState(0);
  useEffect(() => {
    if (paused || still()) return;
    const t = setInterval(() => setAt((i) => i + 1), STEP_MS);
    return () => clearInterval(t);
  }, [paused]);
  const p = picks[at % picks.length] as RoutePick;
  return (
    <figure className="card space-y-3">
      <div className="flex items-center justify-between gap-3">
        <Badge>Your requests</Badge>
        <Button variant="outline" size="sm" className="motion-reduce:hidden" aria-pressed={paused} onClick={onPause}>
          {paused ? "Play" : "Pause"}
        </Button>
      </div>
      <svg viewBox="0 0 640 120" className="routing w-full" data-paused={paused} role="img" aria-label="Your newest routed requests">
        <path d="M230 55 H290 M350 55 H440" fill="none" className="stroke-line-strong" strokeDasharray="4 4" />
        <circle cx="320" cy="55" r="30" className="fill-accent-soft stroke-accent" />
        <text x="320" y="59" textAnchor="middle" className="fill-accent-ink text-xs">
          decides
        </text>
        <g key={`${p.trace_id} ${p.created_at} ${at}`} className="routing-real">
          <Box x={0} y={38} w={230} label={typeOf(p)} />
          <Box x={440} y={38} w={190} label={modelOf(p) || p.target} />
          <text x="320" y="108" textAnchor="middle" className="fill-muted text-xs">
            {spent(p)}
          </text>
        </g>
      </svg>
      <figcaption>
        <ol className="list-decimal space-y-1 pl-5 text-sm text-muted">
          {picks.map((x, i) => (
            <li key={`${x.trace_id} ${x.created_at} ${i}`}>
              {typeOf(x)}: went to {x.target}
              {x.model && ` (${modelOf(x)})`}, {spent(x)}.
            </li>
          ))}
        </ol>
      </figcaption>
    </figure>
  );
}

/**
 * RoutingAnimation shows the newest routed requests of smart configs, and with
 * none the idea of smart routing with made-up ones. It is CSS and SVG only;
 * with reduced motion it is a still picture.
 */
export function RoutingAnimation() {
  const picks = useNewestPicks().data ?? [];
  const [paused, setPaused] = useState(false);
  if (picks.length > 0) return <Real picks={picks} paused={paused} onPause={() => setPaused(!paused)} />;
  return (
    <figure className="card space-y-3">
      <div className="flex items-center justify-between gap-3">
        <Badge>Example</Badge>
        <Button variant="outline" size="sm" className="motion-reduce:hidden" aria-pressed={paused} onClick={() => setPaused(!paused)}>
          {paused ? "Play" : "Pause"}
        </Button>
      </div>
      <svg viewBox="0 0 640 250" className="routing w-full" data-paused={paused} role="img" aria-label="Example of requests being sent to different models">
        <path d="M170 55 H290 M350 55 L470 30 M350 55 L470 100 M170 200 H470" fill="none" className="stroke-line-strong" strokeDasharray="4 4" />
        <circle cx="320" cy="55" r="30" className="routing-decide fill-accent-soft stroke-accent" />
        <text x="320" y="59" textAnchor="middle" className="fill-accent-ink text-xs">
          decides
        </text>
        <g className="routing-labels">
          <text x="300" y="108" textAnchor="middle" className="fill-muted text-xs">
            easy
          </text>
          <text x="345" y="108" textAnchor="middle" className="fill-muted text-xs">
            translate
          </text>
        </g>
        <Box x={10} y={38} w={160} label="“Translate hello”" className="routing-first" />
        <Box x={10} y={100} w={160} label="“Find this bug”" className="routing-second" />
        <Box x={10} y={183} w={160} label="“My email is …” private" className="routing-third" />
        <Box x={470} y={13} w={160} label="Small model" className="routing-small" />
        <Box x={470} y={83} w={160} label="Strong model" className="routing-strong" />
        <Box x={470} y={183} w={160} label="Your default model" className="routing-default" />
        <circle r="6" className="routing-dot routing-dot-easy fill-accent" />
        <circle r="6" className="routing-dot routing-dot-hard fill-accent" />
        <circle r="6" className="routing-dot routing-dot-private fill-accent" />
        <path d="M185 184 l11 4 v6 c0 7-5 11-11 13 c-6-2-11-6-11-13 v-6z" className="routing-shield fill-accent-soft stroke-accent" />
        <text x="320" y="165" textAnchor="middle" className="routing-saved fill-ink text-xs">
          Saved so far: $0.004 (example money)
        </text>
      </svg>
      <figcaption>
        <ol className="list-decimal space-y-1 pl-5 text-sm text-muted">
          {steps.map((s) => (
            <li key={s}>{s}</li>
          ))}
        </ol>
      </figcaption>
    </figure>
  );
}
