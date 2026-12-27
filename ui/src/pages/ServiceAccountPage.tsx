import { Link, useParams } from "@tanstack/react-router";
import { useMe } from "@/api/queries";
import { useAccountKeys, useServiceAccount } from "@/api/serviceAccountQueries";
import { ErrorNotice } from "@/components/ErrorNotice";
import { ScopeBudgets } from "@/components/ScopeBudgets";
import { ScopePolicy } from "@/components/ScopePolicy";
import { CreateKeyDialog, KeyTable } from "@/pages/KeysPage";
import { PageHeader } from "@/components/PageHeader";
import { EmptyState } from "@/components/EmptyState";

/** ServiceAccountPage manages one service account: its keys, budgets and policy. */
export function ServiceAccountPage() {
  const { accountId } = useParams({ from: "/app/service-accounts/$accountId" });
  const account = useServiceAccount(accountId);
  const keys = useAccountKeys(accountId);
  const me = useMe();
  if (account.error) return <ErrorNotice error={account.error} />;
  if (!account.data) return <p>Loading…</p>;
  const a = account.data;
  // Keyed by account, so no draft survives a move to another one.
  return (
    <section key={accountId} className="space-y-4">
      <PageHeader title={`Service account ${a.name}`} purpose="An identity for a program: its keys, budget and policy." />
      <p className="text-sm">
        <Link to="/teams/$teamId" params={{ teamId: a.team_id }} className="link">
          Back to its team
        </Link>
        {a.disabled ? " · Disabled: all its keys are refused." : ""}
      </p>
      <div className="flex items-center justify-between">
        <h2 className="text-lg font-semibold">Keys</h2>
        <CreateKeyDialog accountId={accountId} />
      </div>
      <ErrorNotice error={keys.error} />
      {keys.isSuccess && keys.data.length === 0 && (
        <EmptyState title="This account has no keys yet" action={<CreateKeyDialog accountId={accountId} label="Create its first key" variant="outline" />} />
      )}
      {keys.data && keys.data.length > 0 && (
        <KeyTable label="Service account keys" rows={keys.data} me={me.data?.id} now={keys.dataUpdatedAt} />
      )}
      <h2 className="pt-4 text-lg font-semibold">Account budget</h2>
      <p className="text-sm text-muted">All keys of this account spend from it, on top of their own and the team&apos;s limits.</p>
      <ScopeBudgets accountId={accountId} />
      <h2 className="pt-4 text-lg font-semibold">Account policy</h2>
      <ScopePolicy accountId={accountId} />
    </section>
  );
}
