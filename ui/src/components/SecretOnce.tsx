import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";

/**
 * SecretOnce shows a plaintext key exactly once. The value lives only in the
 * caller's state: closing the dialog calls onClose, which must drop it.
 */
export function SecretOnce({
  secret,
  onClose,
  title = "Your new key",
  note = "Copy it now. It will not be shown again. The gateway may take a moment to accept a new key.",
  label = "New key",
}: {
  secret: string;
  onClose: () => void;
  title?: string;
  note?: string;
  label?: string;
}) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    await navigator.clipboard.writeText(secret);
    setCopied(true);
  };
  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription>{note}</DialogDescription>
        <code aria-label={label} className="block rounded bg-soft p-3 text-sm break-all">
          {secret}
        </code>
        <div className="flex justify-end gap-2">
          <Button variant="outline" onClick={() => void copy()}>
            {copied ? "Copied" : "Copy"}
          </Button>
          <Button onClick={onClose}>Done</Button>
        </div>
      </DialogContent>
    </Dialog>
  );
}
