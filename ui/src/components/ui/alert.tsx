import type { HTMLAttributes } from "react";
import { cn } from "@/lib/utils";

export function Alert({ variant = "error", className, ...props }: HTMLAttributes<HTMLDivElement> & { variant?: "error" | "info" }) {
  return (
    <div
      role={variant === "error" ? "alert" : "status"}
      className={cn(
        "rounded-lg border px-3 py-2 text-sm",
        variant === "error" ? "border-danger-line bg-danger-soft text-danger" : "border-line bg-soft text-ink",
        className,
      )}
      {...props}
    />
  );
}
