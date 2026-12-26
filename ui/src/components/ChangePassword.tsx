import { type FormEvent, useState } from "react";
import { errorMessage } from "@/api/client";
import { useChangePassword } from "@/api/queries";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

/** ChangePassword is a button that opens the change-your-password dialog. */
export function ChangePassword() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button variant="outline" size="sm" onClick={() => setOpen(true)}>
        Change password
      </Button>
      {open && <PasswordDialog onClose={() => setOpen(false)} />}
    </>
  );
}

// Mounted only while open, so closing it drops what was typed.
function PasswordDialog({ onClose }: { onClose: () => void }) {
  const change = useChangePassword();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [repeat, setRepeat] = useState("");
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const invalid =
      current === ""
        ? "Enter your current password."
        : next.length < 12 || next.length > 256
          ? "The new password needs 12 to 256 characters."
          : next !== repeat
            ? "The new passwords do not match."
            : undefined;
    setProblem(invalid);
    if (!invalid) change.mutate({ current_password: current, new_password: next });
  };

  const fields = [
    ["current-password", "Current password", "current-password", current, setCurrent],
    ["new-password", "New password", "new-password", next, setNext],
    ["repeat-password", "Repeat new password", "new-password", repeat, setRepeat],
  ] as const;

  return (
    <Dialog open onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogTitle>Change password</DialogTitle>
        {change.isSuccess ? (
          <>
            <DialogDescription>Password changed. Your other sessions were signed out.</DialogDescription>
            <Button onClick={onClose}>Done</Button>
          </>
        ) : (
          <form noValidate onSubmit={submit} className="space-y-4">
            <DialogDescription>This signs out your other sessions.</DialogDescription>
            {fields.map(([id, label, autoComplete, value, set]) => (
              <div key={id} className="space-y-1">
                <Label htmlFor={id}>{label}</Label>
                <Input id={id} type="password" autoComplete={autoComplete} value={value} onChange={(e) => set(e.target.value)} />
              </div>
            ))}
            {problem && <Alert>{problem}</Alert>}
            {change.error && <Alert>{errorMessage(change.error)}</Alert>}
            <div className="flex justify-end gap-2">
              <Button type="button" variant="outline" onClick={onClose}>
                Cancel
              </Button>
              <Button type="submit" disabled={change.isPending}>
                Save
              </Button>
            </div>
          </form>
        )}
      </DialogContent>
    </Dialog>
  );
}
