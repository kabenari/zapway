import { usePutSignInSettings, useSignInSettings } from "@/api/lockdown";
import { useMe } from "@/api/queries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { Button } from "@/components/ui/button";

/** SignInSettings says whether everyone must use two-step login. */
export function SignInSettings() {
  const q = useSignInSettings();
  const put = usePutSignInSettings();
  const admin = useMe().data?.role === "admin";
  return (
    <section aria-labelledby="sign-in-title" className="space-y-2">
      <h2 id="sign-in-title" className="text-lg font-semibold">
        Sign-in
      </h2>
      <p className="max-w-2xl text-sm text-muted">
        When required, each local user must set up two-step login before doing anything else. Set up your own first.
      </p>
      <ErrorNotice error={q.error ?? put.error} />
      {q.data && (
        <>
          <p className="text-sm">
            Two-step login is {q.data.require_two_step ? "required" : "optional"}.
            {!q.data.available && " It needs GW_MASTER_KEY, which is not set."}
          </p>
          {admin && (
            <Button
              variant="outline"
              size="sm"
              disabled={put.isPending || (!q.data.available && !q.data.require_two_step)}
              onClick={() => put.mutate(!q.data.require_two_step)}
            >
              {q.data.require_two_step ? "Make it optional" : "Require two-step login"}
            </Button>
          )}
        </>
      )}
    </section>
  );
}
