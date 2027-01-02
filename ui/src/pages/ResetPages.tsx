import { Link, useRouterState } from "@tanstack/react-router";
import { type FormEvent, type ReactNode, useState } from "react";
import { errorMessage } from "@/api/client";
import { useConfirmReset, useRequestReset } from "@/api/lockdown";
import { Icon } from "@/components/Icon";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

function Shell({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="mx-auto max-w-sm space-y-4 px-4 pt-20">
      <div className="flex items-center gap-2 text-lg font-semibold">
        <Icon name="logo" className="size-6 text-accent" />
        zapway
      </div>
      <div className="card space-y-4 sm:p-6">
        <h1 className="text-xl font-semibold">{title}</h1>
        {children}
        <p className="text-sm">
          <Link to="/login" className="underline">
            Back to sign in
          </Link>
        </p>
      </div>
    </div>
  );
}

/** ForgotPasswordPage asks for a reset link. The answer is the same for any address. */
export function ForgotPasswordPage() {
  const ask = useRequestReset();
  const [email, setEmail] = useState("");
  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (email.trim() !== "") ask.mutate(email.trim());
  };
  return (
    <Shell title="Reset your password">
      {ask.isSuccess ? (
        <p role="status" className="text-sm">
          If an account has that address, a link is on its way. It works once, for 30 minutes.
        </p>
      ) : (
        <form noValidate onSubmit={submit} className="space-y-4">
          <div className="space-y-1">
            <Label htmlFor="email">Email</Label>
            <Input id="email" type="email" autoComplete="username" value={email} onChange={(e) => setEmail(e.target.value)} />
          </div>
          {ask.error && <Alert>{errorMessage(ask.error)}</Alert>}
          <Button type="submit" className="w-full" disabled={ask.isPending}>
            Send the link
          </Button>
        </form>
      )}
    </Shell>
  );
}

/** ResetPasswordPage sets a new password with the token in the link's fragment. */
export function ResetPasswordPage() {
  const hash = useRouterState({ select: (s) => s.location.hash });
  const token = new URLSearchParams(hash).get("token") ?? "";
  const set = useConfirmReset();
  const [password, setPassword] = useState("");
  const [repeat, setRepeat] = useState("");
  const [problem, setProblem] = useState<string>();

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    const invalid =
      password.length < 12 || password.length > 256
        ? "The password needs 12 to 256 characters."
        : password !== repeat
          ? "The passwords do not match."
          : undefined;
    setProblem(invalid);
    if (!invalid) set.mutate({ token, password });
  };

  return (
    <Shell title="Choose a new password">
      {token === "" ? (
        <Alert>This link is not complete. Open it again from the e-mail.</Alert>
      ) : set.isSuccess ? (
        <p role="status" className="text-sm">
          Password changed. Every session was signed out. Sign in with the new password.
        </p>
      ) : (
        <form noValidate onSubmit={submit} className="space-y-4">
          <div className="space-y-1">
            <Label htmlFor="new-password">New password</Label>
            <Input id="new-password" type="password" autoComplete="new-password" value={password} onChange={(e) => setPassword(e.target.value)} />
          </div>
          <div className="space-y-1">
            <Label htmlFor="repeat-password">Repeat new password</Label>
            <Input id="repeat-password" type="password" autoComplete="new-password" value={repeat} onChange={(e) => setRepeat(e.target.value)} />
          </div>
          {problem && <Alert>{problem}</Alert>}
          {set.error && <Alert>{errorMessage(set.error)}</Alert>}
          <Button type="submit" className="w-full" disabled={set.isPending}>
            Set password
          </Button>
        </form>
      )}
    </Shell>
  );
}
