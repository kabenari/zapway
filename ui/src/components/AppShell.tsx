import { useQueryClient } from "@tanstack/react-query";
import { Outlet, useNavigate } from "@tanstack/react-router";
import { useLogout, useMe } from "@/api/queries";
import { Sidebar } from "@/components/Sidebar";
import { RoleNotice } from "@/pages/RoleNotice";

/** AppShell is the layout behind the login guard: the sidebar and the current page. */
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

  return (
    <div className="min-h-screen md:flex">
      <a href="#content" className="sr-only focus:not-sr-only focus:absolute focus:z-10 focus:bg-white focus:p-2">
        Skip to content
      </a>
      <Sidebar email={user?.email} onSignOut={signOut} />
      <main id="content" tabIndex={-1} className="mx-auto w-full max-w-6xl min-w-0 space-y-6 p-6">
        <Outlet />
      </main>
    </div>
  );
}
