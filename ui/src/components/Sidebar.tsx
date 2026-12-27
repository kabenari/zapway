import { Link, useRouterState } from "@tanstack/react-router";
import { Dialog as DialogPrimitive } from "radix-ui";
import { useState, useSyncExternalStore } from "react";
import { ChangePassword } from "@/components/ChangePassword";
import { Button } from "@/components/ui/button";
import { readCollapsed, saveCollapsed } from "@/lib/sidebarPref";

const groups = [
  {
    name: "Monitor",
    links: [
      { to: "/overview", label: "Overview" },
      { to: "/analytics", label: "Analytics" },
      { to: "/logs", label: "Logs" },
      { to: "/audit", label: "Audit" },
      { to: "/security", label: "Security" },
    ],
  },
  {
    name: "Models",
    links: [
      { to: "/providers", label: "Providers" },
      { to: "/models", label: "Models" },
      { to: "/configs", label: "Configs" },
    ],
  },
  {
    name: "Access",
    links: [
      { to: "/keys", label: "Keys" },
      { to: "/policies", label: "Policies" },
      { to: "/teams", label: "Teams" },
      { to: "/users", label: "Users" },
    ],
  },
  {
    name: "Tools",
    links: [
      { to: "/playground", label: "Playground" },
      { to: "/mcp-servers", label: "MCP servers" },
      { to: "/skills", label: "Skills" },
    ],
  },
] as const;

const PHONE = "(max-width: 767px)";

function subscribe(onChange: () => void) {
  const query = window.matchMedia?.(PHONE);
  query?.addEventListener("change", onChange);
  return () => query?.removeEventListener("change", onChange);
}

const isPhone = () => window.matchMedia?.(PHONE).matches ?? false;

/** A member's sidebar holds their keys and the skills library. */
const memberGroups = [
  { name: "Access", links: [{ to: "/keys", label: "Keys" }] },
  { name: "Tools", links: [{ to: "/skills", label: "Skills" }] },
] as const;

interface SidebarProps {
  member?: boolean;
  email: string | undefined;
  onSignOut: () => void;
}

/**
 * Sidebar is the main navigation: a collapsible column on wide screens, and a
 * Menu button opening the same links on phones.
 */
export function Sidebar(props: SidebarProps) {
  const phone = useSyncExternalStore(subscribe, isPhone);
  return phone ? <PhoneMenu {...props} /> : <Column {...props} />;
}

function Column(props: SidebarProps) {
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const toggle = () => {
    setCollapsed(!collapsed);
    saveCollapsed(!collapsed);
  };
  return (
    <div
      className={`sticky top-0 flex h-screen shrink-0 flex-col border-r border-slate-200 bg-white ${collapsed ? "w-14" : "w-56"}`}
    >
      <div className="flex items-center justify-between gap-2 p-3">
        {!collapsed && <span className="px-2 font-semibold">zapway</span>}
        <Button
          variant="ghost"
          size="sm"
          aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"}
          aria-expanded={!collapsed}
          onClick={toggle}
        >
          <span aria-hidden="true">{collapsed ? "»" : "«"}</span>
        </Button>
      </div>
      {!collapsed && <Contents {...props} />}
    </div>
  );
}

function PhoneMenu(props: SidebarProps) {
  const [open, setOpen] = useState(false);
  return (
    <header className="flex items-center gap-3 border-b border-slate-200 bg-white px-4 py-2">
      <DialogPrimitive.Root open={open} onOpenChange={setOpen}>
        <DialogPrimitive.Trigger asChild>
          <Button variant="outline" size="sm">
            Menu
          </Button>
        </DialogPrimitive.Trigger>
        <DialogPrimitive.Portal>
          <DialogPrimitive.Overlay className="fixed inset-0 bg-black/40" />
          <DialogPrimitive.Content
            aria-describedby={undefined}
            className="fixed inset-y-0 left-0 flex w-64 max-w-[85vw] flex-col bg-white shadow-lg"
          >
            <div className="flex items-center justify-between p-3">
              <DialogPrimitive.Title className="px-2 font-semibold">zapway</DialogPrimitive.Title>
              <DialogPrimitive.Close asChild>
                <Button variant="ghost" size="sm">
                  Close
                </Button>
              </DialogPrimitive.Close>
            </div>
            <Contents {...props} onNavigate={() => setOpen(false)} />
          </DialogPrimitive.Content>
        </DialogPrimitive.Portal>
      </DialogPrimitive.Root>
      <span className="font-semibold">zapway</span>
    </header>
  );
}

function Contents({ member, email, onSignOut, onNavigate }: SidebarProps & { onNavigate?: () => void }) {
  // A service account page is reached from Teams, so Teams stays highlighted on it.
  const onAccount = useRouterState({ select: (s) => s.location.pathname.startsWith("/service-accounts/") });
  const link = "block rounded px-2 py-1.5 text-sm hover:bg-slate-100";
  const current = "bg-slate-200 font-medium";
  return (
    <>
      <nav aria-label="Main" className="flex-1 space-y-4 overflow-y-auto px-3 pb-3">
        {(member ? memberGroups : groups).map((group) => (
          <div key={group.name}>
            <h2 id={`nav-${group.name}`} className="px-2 pb-1 text-xs font-semibold tracking-wide text-slate-500 uppercase">
              {group.name}
            </h2>
            <ul aria-labelledby={`nav-${group.name}`}>
              {group.links.map(({ to, label }) => (
                <li key={to}>
                  <Link
                    to={to}
                    className={onAccount && to === "/teams" ? `${link} ${current}` : link}
                    activeProps={{ className: current }}
                    onClick={onNavigate}
                    {...(onAccount && to === "/teams" ? { "aria-current": "true" as const } : {})}
                  >
                    {label}
                  </Link>
                </li>
              ))}
            </ul>
          </div>
        ))}
      </nav>
      <div className="space-y-2 border-t border-slate-200 p-3 text-sm">
        <p className="truncate px-2" title={email}>
          {email}
        </p>
        <div className="flex flex-col gap-2">
          <ChangePassword />
          <Button variant="outline" size="sm" onClick={onSignOut}>
            Sign out
          </Button>
        </div>
      </div>
    </>
  );
}
