import { Dialog as DialogPrimitive } from "radix-ui";
import type { ReactElement, ReactNode } from "react";
import { Icon } from "@/components/Icon";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

interface Props {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description?: ReactNode;
  /** trigger is the button that opens the panel; focus returns to it on close. */
  trigger?: ReactElement;
  wide?: boolean;
  children: ReactNode;
}

/** SidePanel is where things are created: a dialog down the right side of the page. */
export function SidePanel({ open, onOpenChange, title, description, trigger, wide, children }: Props) {
  return (
    <DialogPrimitive.Root open={open} onOpenChange={onOpenChange}>
      {trigger && <DialogPrimitive.Trigger asChild>{trigger}</DialogPrimitive.Trigger>}
      <DialogPrimitive.Portal>
        <DialogPrimitive.Overlay className="fixed inset-0 bg-overlay" />
        <DialogPrimitive.Content
          {...(description ? {} : { "aria-describedby": undefined })}
          className={cn(
            "fixed inset-y-0 right-0 flex w-full flex-col border-l border-line bg-page text-ink shadow-xl",
            wide ? "sm:max-w-2xl" : "sm:max-w-md",
          )}
        >
          <div className="flex items-start justify-between gap-3 border-b border-line p-4">
            <div className="space-y-1">
              <DialogPrimitive.Title className="text-lg font-semibold">{title}</DialogPrimitive.Title>
              {description && <DialogPrimitive.Description className="text-sm text-muted">{description}</DialogPrimitive.Description>}
            </div>
            <DialogPrimitive.Close asChild>
              <Button variant="ghost" size="sm" aria-label="Close panel">
                <Icon name="close" />
              </Button>
            </DialogPrimitive.Close>
          </div>
          <div className="flex-1 space-y-4 overflow-y-auto p-4">{children}</div>
        </DialogPrimitive.Content>
      </DialogPrimitive.Portal>
    </DialogPrimitive.Root>
  );
}

/** Step is one numbered part of a panel. */
export function Step({ n, title, children }: { n: number; title: string; children: ReactNode }) {
  return (
    <section className="space-y-3">
      <h3 className="flex items-center gap-2 text-sm font-semibold">
        <span aria-hidden="true" className="flex size-6 items-center justify-center rounded-full bg-accent-soft text-xs text-accent-ink">
          {n}
        </span>
        {title}
      </h3>
      {children}
    </section>
  );
}
