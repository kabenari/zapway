import type { HTMLAttributes } from "react";
import { cn } from "@/lib/utils";

export function Alert({ variant = "error", className, ...props }: HTMLAttributes<HTMLDivElement> & { variant?: "error" | "info" }) {
  return (
    <div
      role={variant === "error" ? "alert" : "status"}
      className={cn(
        "rounded-md border px-3 py-2 text-sm",
        variant === "error" ? "border-red-300 bg-red-50 text-red-900" : "border-slate-300 bg-slate-50 text-slate-900",
        className,
      )}
      {...props}
    />
  );
}
