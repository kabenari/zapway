import { ChangePassword } from "@/components/ChangePassword";
import { ThemeSwitch } from "@/components/ThemeSwitch";
import { TwoStep } from "@/components/TwoStep";
import { Button } from "@/components/ui/button";

/** RoleNotice replaces the pages for an account that is not an admin. */
export function RoleNotice({ onSignOut }: { onSignOut: () => void }) {
  return (
    <div className="mx-auto max-w-md space-y-4 p-8">
      <h1 className="text-xl font-semibold">No access</h1>
      <p>This account cannot manage the gateway yet: the web UI is for administrators only.</p>
      <div className="flex gap-2">
        <Button onClick={onSignOut}>Sign out</Button>
        <ChangePassword />
        <TwoStep />
      </div>
      <ThemeSwitch />
    </div>
  );
}
