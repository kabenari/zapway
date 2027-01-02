import { useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { errorMessage } from "@/api/client";
import {
  useConfirmTwoStep,
  useDisableTwoStep,
  useNewRecoveryCodes,
  useStartTwoStep,
  useTwoStep,
} from "@/api/lockdown";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

function Field(props: { id: string; label: string; value: string; onChange: (v: string) => void; secret?: boolean }) {
  return (
    <div className="space-y-1">
      <Label htmlFor={props.id}>{props.label}</Label>
      <Input
        id={props.id}
        type={props.secret ? "password" : "text"}
        autoComplete={props.secret ? "current-password" : "one-time-code"}
        value={props.value}
        onChange={(e) => props.onChange(e.target.value)}
      />
    </div>
  );
}

/** RecoveryCodes shows new codes once. */
function RecoveryCodes({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  return (
    <div className="space-y-3">
      <p className="text-sm">
        Save these recovery codes somewhere safe. Each signs you in once if you lose your phone. They will not be shown
        again.
      </p>
      <ul aria-label="Recovery codes" className="grid gap-1 rounded bg-soft p-3 font-mono text-sm">
        {codes.map((c) => (
          <li key={c} className="break-all">
            {c}
          </li>
        ))}
      </ul>
      <div className="flex justify-end gap-2">
        <Button variant="outline" onClick={() => void navigator.clipboard.writeText(codes.join("\n"))}>
          Copy
        </Button>
        <Button onClick={onDone}>I saved them</Button>
      </div>
    </div>
  );
}

/** TwoStepSetup walks through turning two-step login on. onDone runs after the codes are saved. */
export function TwoStepSetup({ onDone }: { onDone: () => void }) {
  const start = useStartTwoStep();
  const confirm = useConfirmTwoStep();
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");

  if (confirm.data) return <RecoveryCodes codes={confirm.data.recovery_codes} onDone={onDone} />;

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (!start.data) start.mutate(password, { onSuccess: () => setPassword("") });
    else confirm.mutate(code.trim());
  };
  const error = start.error ?? confirm.error;
  return (
    <form noValidate onSubmit={submit} className="space-y-4">
      {!start.data ? (
        <>
          <p className="text-sm text-muted">You need an authenticator app on your phone. Confirm your password to begin.</p>
          <Field id="two-step-password" label="Password" value={password} onChange={setPassword} secret />
        </>
      ) : (
        <>
          <p className="text-sm">
            Add this key to your authenticator app (time based, 6 digits), or{" "}
            <a className="underline" href={start.data.otpauth_url}>
              open it in the app
            </a>
            . Then enter the code the app shows.
          </p>
          <code aria-label="Authenticator key" className="block rounded bg-soft p-3 text-sm break-all">
            {start.data.secret}
          </code>
          <Field id="two-step-code" label="Code" value={code} onChange={setCode} />
        </>
      )}
      {error && <Alert>{errorMessage(error)}</Alert>}
      <div className="flex justify-end">
        <Button type="submit" disabled={start.isPending || confirm.isPending}>
          {start.data ? "Turn on" : "Continue"}
        </Button>
      </div>
    </form>
  );
}

// Changing the second factor needs the password and a current code.
function Manage({ left, onClose }: { left: number; onClose: () => void }) {
  const codes = useNewRecoveryCodes();
  const disable = useDisableTwoStep();
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  if (codes.data) return <RecoveryCodes codes={codes.data.recovery_codes} onDone={onClose} />;
  if (disable.isSuccess) return <p className="text-sm">Two-step login is off.</p>;
  const body = { password, code: code.trim() };
  const error = codes.error ?? disable.error;
  return (
    <form noValidate onSubmit={(e) => e.preventDefault()} className="space-y-4">
      <p className="text-sm">Two-step login is on. {left} recovery codes left.</p>
      <Field id="two-step-password" label="Password" value={password} onChange={setPassword} secret />
      <Field id="two-step-code" label="Code from the app, or a recovery code" value={code} onChange={setCode} />
      {error && <Alert>{errorMessage(error)}</Alert>}
      <div className="flex flex-wrap justify-end gap-2">
        <Button type="button" variant="outline" disabled={disable.isPending} onClick={() => disable.mutate(body)}>
          Turn off
        </Button>
        <Button type="button" disabled={codes.isPending} onClick={() => codes.mutate(body)}>
          New recovery codes
        </Button>
      </div>
    </form>
  );
}

// Mounted only while open, so closing it drops what was typed and shown.
function TwoStepDialog({ onClose }: { onClose: () => void }) {
  const q = useTwoStep();
  const qc = useQueryClient();
  // Which form to show is decided when the dialog opens: turning it on must
  // not swap the codes away.
  const [wasOn, setWasOn] = useState<boolean>();
  if (q.data && wasOn === undefined) setWasOn(q.data.enabled);
  const done = () => {
    void qc.invalidateQueries({ queryKey: ["me"] });
    onClose();
  };
  return (
    <Dialog open onOpenChange={(o) => !o && done()}>
      <DialogContent>
        <DialogTitle>Two-step login</DialogTitle>
        <DialogDescription>A code from your phone as well as your password.</DialogDescription>
        {q.error && <Alert>{errorMessage(q.error)}</Alert>}
        {q.data && !q.data.available ? (
          <p className="text-sm">It is not available: the gateway needs GW_MASTER_KEY, and a local account.</p>
        ) : wasOn === true ? (
          <Manage left={q.data?.recovery_codes_left ?? 0} onClose={done} />
        ) : wasOn === false ? (
          <TwoStepSetup onDone={done} />
        ) : null}
      </DialogContent>
    </Dialog>
  );
}

/** TwoStep is a button that opens the two-step login dialog. */
export function TwoStep() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button variant="outline" size="sm" onClick={() => setOpen(true)}>
        Two-step login
      </Button>
      {open && <TwoStepDialog onClose={() => setOpen(false)} />}
    </>
  );
}
