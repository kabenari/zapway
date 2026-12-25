import { type ClassValue, clsx } from "clsx";
import { twMerge } from "tailwind-merge";

/** cn joins class names and resolves Tailwind conflicts. */
export function cn(...inputs: ClassValue[]): string {
  return twMerge(clsx(inputs));
}
