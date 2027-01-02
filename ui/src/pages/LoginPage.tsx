import { useQueryClient } from "@tanstack/react-query";
import { getRouteApi, Link, useNavigate } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { ApiError, errorMessage } from "@/api/client";
import { useAuthOptions } from "@/api/lockdown";
import { meQuery, useApi, useLogin } from "@/api/queries";
import { Icon } from "@/components/Icon";
import { ThemeSwitch } from "@/components/ThemeSwitch";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { safeRedirect } from "@/lib/redirect";

const route = getRouteApi("/login");

function loginError(e: unknown): string {
  if (e instanceof ApiError && e.status === 429) {
    return e.retryAfter === undefined
      ? "Too many attempts. Try again later."
      : `Too many attempts. Try again in ${e.retryAfter} s`;
  }
  return errorMessage(e);
}

/** LoginPage signs in with the local admin. The session lives in the HttpOnly cookie only. */
export function LoginPage() {
  const search = route.useSearch();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const api = useApi();
  const login = useLogin();
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [problem, setProblem] = useState<string>();
  const [code, setCode] = useState("");
  // Set once the server has accepted the password and asked for the code.
  const [needsCode, setNeedsCode] = useState(false);
  const options = useAuthOptions();
  const codeWanted = (e: unknown) => e instanceof ApiError && e.code === "second_factor_required";

  const submit = (ev: FormEvent) => {
    ev.preventDefault();
    if (email.trim() === "" || password === "") {
      setProblem("Enter your email and password.");
      return;
    }
    setProblem(undefined);
    login.mutate(
      { email: email.trim(), password, ...(needsCode ? { code: code.trim() } : {}) },
      {
        onError: (e) => {
          if (codeWanted(e)) setNeedsCode(true);
        },
        onSuccess: (user) => {
          setPassword("");
          // Seed "me" so the guard does not need a second round trip.
          qc.setQueryData(meQuery(api).queryKey, user);
          void navigate({ to: safeRedirect(search.redirect) });
        },
      },
    );
  };

  return (
    <div className="mx-auto max-w-sm space-y-4 px-4 pt-20">
      <div className="flex items-center gap-2 text-lg font-semibold">
        <Icon name="logo" className="size-6 text-accent" />
        zapway
      </div>
      <div className="card space-y-4 sm:p-6">
      <h1 className="text-xl font-semibold">Sign in to zapway</h1>
      <form noValidate onSubmit={submit} className="space-y-4">
        <div className="space-y-1">
          <Label htmlFor="email">Email</Label>
          <Input id="email" type="email" autoComplete="username" value={email} onChange={(e) => setEmail(e.target.value)} />
        </div>
        <div className="space-y-1">
          <Label htmlFor="password">Password</Label>
          <Input
            id="password"
            type="password"
            autoComplete="current-password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
        </div>
        {needsCode && (
          <div className="space-y-1">
            <Label htmlFor="code">Code from your authenticator app, or a recovery code</Label>
            <Input id="code" autoComplete="one-time-code" autoFocus value={code} onChange={(e) => setCode(e.target.value)} />
          </div>
        )}
        {problem && <Alert>{problem}</Alert>}
        {login.error && !codeWanted(login.error) && <Alert>{loginError(login.error)}</Alert>}
        <Button type="submit" className="w-full" disabled={login.isPending}>
          Sign in
        </Button>
      </form>
      {options.data?.password_reset && (
        <p className="text-sm">
          <Link to="/forgot-password" className="underline">
            Forgot your password?
          </Link>
        </p>
      )}
      </div>
      <ThemeSwitch />
    </div>
  );
}
