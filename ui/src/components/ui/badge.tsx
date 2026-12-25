import type { HTMLAttributes } from "react";
import { cn } from "@/lib/utils";

const tones = {
  green: "bg-green-100 text-green-800",
  gray: "bg-slate-200 text-slate-700",
  red: "bg-red-100 text-red-800",
} as const;

export function Badge({ tone = "gray", className, ...props }: HTMLAttributes<HTMLSpanElement> & { tone?: keyof typeof tones }) {
  return <span className={cn("inline-flex rounded-full px-2 py-0.5 text-xs font-medium", tones[tone], className)} {...props} />;
}
