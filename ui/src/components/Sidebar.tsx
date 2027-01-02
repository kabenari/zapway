import { Link, useRouterState } from "@tanstack/react-router";
import { Dialog as DialogPrimitive } from "radix-ui";
import { useState, useSyncExternalStore } from "react";
import { ChangePassword } from "@/components/ChangePassword";
import { Icon } from "@/components/Icon";
import { ThemeSwitch } from "@/components/ThemeSwitch";
import { TwoStep } from "@/components/TwoStep";
import { Button } from "@/components/ui/button";
import { readCollapsed, saveCollapsed } from "@/lib/sidebarPref";

const groups = [
  {
    name: "Monitor",
    links: [
      { to: "/overview", label: "Overview", icon: "overview" },
      { to: "/analytics", label: "Analytics", icon: "analytics" },
      { to: "/logs", label: "Logs", icon: "logs" },
      { to: "/audit", label: "Audit", icon: "audit" },
      { to: "/security", label: "Security", icon: "security" },
      { to: "/alerts", label: "Alerts", icon: "alerts" },
      { to: "/settings", label: "Settings", icon: "settings" },
    ],
  },
  {
    name: "Models",
    links: [
      { to: "/providers", label: "Providers", icon: "providers" },
      { to: "/models", label: "Models", icon: "models" },
      { to: "/configs", label: "Configs", icon: "configs" },
      { to: "/smart-routing", label: "Smart routing", icon: "routing" },
    ],
  },
  {
    name: "Access",
    links: [
      { to: "/keys", label: "Keys", icon: "keys" },
      { to: "/policies", label: "Policies", icon: "policies" },
      { to: "/guardrails", label: "Guardrails", icon: "guardrails" },
      { to: "/teams", label: "Teams", icon: "teams" },
      { to: "/users", label: "Users", icon: "users" },
    ],
  },
  {
    name: "Tools",
    links: [
      { to: "/playground", label: "Playground", icon: "playground" },
      { to: "/mcp-servers", label: "MCP servers", icon: "mcp" },
      { to: "/skills", label: "Skills", icon: "skills" },
      { to: "/skill-tools", label: "Skill tools", icon: "configs" },
      { to: "/datasets", label: "Datasets", icon: "datasets" },
      { to: "/benchmarks", label: "Benchmarks", icon: "benchmarks" },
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

/** A member's sidebar holds their keys, the skills library, datasets and benchmarks. */
const memberGroups = [
  { name: "Access", links: [{ to: "/keys", label: "Keys", icon: "keys" }] },
  {
    name: "Tools",
    links: [
      { to: "/skills", label: "Skills", icon: "skills" },
      { to: "/skill-tools", label: "Skill tools", icon: "configs" },
      { to: "/datasets", label: "Datasets", icon: "datasets" },
      { to: "/benchmarks", label: "Benchmarks", icon: "benchmarks" },
    ],
  },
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
    <div className={`sticky top-0 flex h-screen shrink-0 flex-col border-r border-line bg-soft ${collapsed ? "w-14" : "w-56"}`}>
      <div className="flex items-center justify-between gap-2 p-3">
        {!collapsed && <Brand />}
        <Button
          variant="ghost"
          size="sm"
          aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"}
          aria-expanded={!collapsed}
          onClick={toggle}
        >
          <Icon name={collapsed ? "expand" : "collapse"} />
        </Button>
      </div>
      <Contents {...props} rail={collapsed} />
    </div>
  );
}

function Brand() {
  return (
    <span className="flex items-center gap-2 px-2 font-semibold">
      <Icon name="logo" className="size-5 text-accent" />
      zapway
    </span>
  );
}

function PhoneMenu(props: SidebarProps) {
  const [open, setOpen] = useState(false);
  return (
    <header className="flex items-center gap-3 border-b border-line bg-soft px-4 py-2">
      <DialogPrimitive.Root open={open} onOpenChange={setOpen}>
        <DialogPrimitive.Trigger asChild>
          <Button variant="outline" size="sm">
            <Icon name="menu" />
            Menu
          </Button>
        </DialogPrimitive.Trigger>
        <DialogPrimitive.Portal>
          <DialogPrimitive.Overlay className="fixed inset-0 bg-overlay" />
          <DialogPrimitive.Content
            aria-describedby={undefined}
            className="fixed inset-y-0 left-0 flex w-64 max-w-[85vw] flex-col border-r border-line bg-soft text-ink shadow-xl"
          >
            <div className="flex items-center justify-between p-3">
              <DialogPrimitive.Title>
                <Brand />
              </DialogPrimitive.Title>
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
      <Brand />
    </header>
  );
}

function Contents({ member, email, onSignOut, onNavigate, rail }: SidebarProps & { onNavigate?: () => void; rail?: boolean }) {
  // A service account page is reached from Teams, so Teams stays highlighted on it.
  const onAccount = useRouterState({ select: (s) => s.location.pathname.startsWith("/service-accounts/") });
  const link = `flex items-center gap-2 rounded-lg py-1.5 text-sm hover:bg-hover ${rail ? "justify-center" : "px-2"}`;
  const current = "bg-accent-soft font-medium text-accent-ink hover:bg-accent-soft";
  return (
    <>
      <nav aria-label="Main" className={`flex-1 overflow-y-auto pb-3 ${rail ? "space-y-2 px-2" : "space-y-4 px-3"}`}>
        {(member ? memberGroups : groups).map((group) => (
          <div key={group.name}>
            <h2 id={`nav-${group.name}`} className={rail ? "sr-only" : "px-2 pb-1 text-xs font-medium text-muted"}>
              {group.name}
            </h2>
            <ul aria-labelledby={`nav-${group.name}`}>
              {group.links.map(({ to, label, icon }) => (
                <li key={to}>
                  <Link
                    to={to}
                    className={onAccount && to === "/teams" ? `${link} ${current}` : link}
                    activeProps={{ className: current }}
                    onClick={onNavigate}
                    title={rail ? label : undefined}
                    {...(onAccount && to === "/teams" ? { "aria-current": "true" as const } : {})}
                  >
                    <Icon name={icon} />
                    <span className={rail ? "sr-only" : undefined}>{label}</span>
                  </Link>
                </li>
              ))}
            </ul>
          </div>
        ))}
      </nav>
      {!rail && (
        <div className="space-y-2 border-t border-line p-3 text-sm">
          <p className="truncate px-2" title={email}>
            {email}
          </p>
          <ThemeSwitch />
          <div className="flex flex-col gap-2">
            <ChangePassword />
            <TwoStep />
            <Button variant="outline" size="sm" onClick={onSignOut}>
              Sign out
            </Button>
          </div>
        </div>
      )}
    </>
  );
}
