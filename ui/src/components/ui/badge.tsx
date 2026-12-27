import type { HTMLAttributes } from "react";
import { cn } from "@/lib/utils";

const tones = {
  green: "bg-success-soft text-success",
  gray: "bg-hover text-muted",
  red: "bg-danger-soft text-danger",
} as const;

export function Badge({ tone = "gray", className, ...props }: HTMLAttributes<HTMLSpanElement> & { tone?: keyof typeof tones }) {
  return <span className={cn("inline-flex rounded-full px-2 py-0.5 text-xs font-medium", tones[tone], className)} {...props} />;
}
