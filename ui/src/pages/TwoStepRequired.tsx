import { useQueryClient } from "@tanstack/react-query";
import { ThemeSwitch } from "@/components/ThemeSwitch";
import { TwoStepSetup } from "@/components/TwoStep";
import { Button } from "@/components/ui/button";

/** TwoStepRequired replaces the pages until the user has set up two-step login. */
export function TwoStepRequired({ onSignOut }: { onSignOut: () => void }) {
  const qc = useQueryClient();
  return (
    <div className="mx-auto max-w-md space-y-4 px-4 pt-20">
      <div className="card space-y-4 sm:p-6">
        <h1 className="text-xl font-semibold">Set up two-step login</h1>
        <p className="text-sm">An administrator requires it before you can continue.</p>
        <TwoStepSetup onDone={() => void qc.invalidateQueries({ queryKey: ["me"] })} />
      </div>
      <Button variant="outline" size="sm" onClick={onSignOut}>
        Sign out
      </Button>
      <ThemeSwitch />
    </div>
  );
}
