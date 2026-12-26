import { useQueryClient } from "@tanstack/react-query";
import { Link, Outlet, useNavigate } from "@tanstack/react-router";
import { useLogout, useMe } from "@/api/queries";
import { ChangePassword } from "@/components/ChangePassword";
import { Button } from "@/components/ui/button";
import { RoleNotice } from "@/pages/RoleNotice";

/** AppShell is the layout behind the login guard: navigation, the user and Sign out. */
export function AppShell() {
  const me = useMe();
  const logout = useLogout();
  const qc = useQueryClient();
  const navigate = useNavigate();

  const signOut = () => {
    // Clear the cache whether or not the server call worked: the user asked to leave.
    logout.mutate(undefined, {
      onSettled: () => {
        qc.clear();
        void navigate({ to: "/login" });
      },
    });
  };

  const user = me.data;
  if (user && user.role !== "admin") return <RoleNotice onSignOut={signOut} />;

  const link = "rounded px-2 py-1 text-sm hover:bg-slate-200";
  return (
    <div className="min-h-screen">
      <header className="flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-slate-200 bg-white px-6 py-3">
        <span className="font-semibold">zapway</span>
        <nav aria-label="Main" className="flex flex-wrap gap-1">
          <Link to="/overview" className={link} activeProps={{ className: "bg-slate-200" }}>
            Overview
          </Link>
          <Link to="/analytics" className={link} activeProps={{ className: "bg-slate-200" }}>
            Analytics
          </Link>
          <Link to="/logs" className={link} activeProps={{ className: "bg-slate-200" }}>
            Logs
          </Link>
          <Link to="/providers" className={link} activeProps={{ className: "bg-slate-200" }}>
            Providers
          </Link>
          <Link to="/models" className={link} activeProps={{ className: "bg-slate-200" }}>
            Models
          </Link>
          <Link to="/configs" className={link} activeProps={{ className: "bg-slate-200" }}>
            Configs
          </Link>
          <Link to="/keys" className={link} activeProps={{ className: "bg-slate-200" }}>
            Keys
          </Link>
          <Link to="/budgets" className={link} activeProps={{ className: "bg-slate-200" }}>
            Budgets
          </Link>
          <Link to="/teams" className={link} activeProps={{ className: "bg-slate-200" }}>
            Teams
          </Link>
          <Link to="/users" className={link} activeProps={{ className: "bg-slate-200" }}>
            Users
          </Link>
          <Link to="/audit" className={link} activeProps={{ className: "bg-slate-200" }}>
            Audit
          </Link>
          <Link to="/playground" className={link} activeProps={{ className: "bg-slate-200" }}>
            Playground
          </Link>
        </nav>
        <div className="ml-auto flex items-center gap-3 text-sm">
          <span>{user?.email}</span>
          <ChangePassword />
          <Button variant="outline" size="sm" onClick={signOut}>
            Sign out
          </Button>
        </div>
      </header>
      <main className="mx-auto max-w-6xl space-y-6 p-6">
        <Outlet />
      </main>
    </div>
  );
}
