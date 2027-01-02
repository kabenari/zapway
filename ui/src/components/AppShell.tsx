import { useQueryClient } from "@tanstack/react-query";
import { Navigate, Outlet, useNavigate, useRouterState } from "@tanstack/react-router";
import { useLogout, useMe } from "@/api/queries";
import { StoppedBanner } from "@/components/Protection";
import { Sidebar } from "@/components/Sidebar";
import { RoleNotice } from "@/pages/RoleNotice";
import { TwoStepRequired } from "@/pages/TwoStepRequired";

/** AppShell is the layout behind the login guard: the sidebar and the current page. */
export function AppShell() {
  const me = useMe();
  const logout = useLogout();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const path = useRouterState({ select: (s) => s.location.pathname });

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
  if (user?.two_step_required) return <TwoStepRequired onSignOut={signOut} />;
  // Members see their own keys, key pages, skills, datasets and benchmarks; viewers have no pages yet.
  const member = user?.role === "member";
  if (user && user.role !== "admin" && !member) return <RoleNotice onSignOut={signOut} />;
  if (member && !/^\/(keys|skills|skill-tools|datasets|benchmarks)(\/|$)/.test(path)) return <Navigate to="/keys" />;

  return (
    <div className="min-h-screen md:flex">
      <a href="#content" className="sr-only focus:not-sr-only focus:absolute focus:z-10 focus:bg-page focus:p-2">
        Skip to content
      </a>
      <Sidebar member={member} email={user?.email} onSignOut={signOut} />
      <main id="content" tabIndex={-1} className="mx-auto w-full max-w-6xl min-w-0 space-y-6 p-6">
        <StoppedBanner enabled={user?.role === "admin"} />
        <Outlet />
      </main>
    </div>
  );
}
