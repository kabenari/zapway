import type { InputHTMLAttributes, SelectHTMLAttributes, TextareaHTMLAttributes } from "react";
import { cn } from "@/lib/utils";

const frame = "w-full rounded-lg border border-line-strong bg-page text-ink disabled:cursor-not-allowed disabled:bg-soft disabled:opacity-60";
const field = `flex h-9 px-3 py-1 text-sm ${frame}`;

export function Input({ className, ...props }: InputHTMLAttributes<HTMLInputElement>) {
  return <input className={cn(field, className)} {...props} />;
}

export function Select({ className, ...props }: SelectHTMLAttributes<HTMLSelectElement>) {
  return <select className={cn(field, "pr-2", className)} {...props} />;
}

export function Textarea({ className, ...props }: TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return <textarea className={cn("px-3 py-2 text-sm", frame, className)} {...props} />;
}
