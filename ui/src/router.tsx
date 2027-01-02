import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createRootRouteWithContext,
  createRoute,
  createRouter,
  type RouterHistory,
  Outlet,
  redirect,
  RouterProvider,
} from "@tanstack/react-router";
import { ApiError, createApiClient, type ApiClient } from "@/api/client";
import { ApiContext, meQuery } from "@/api/queries";
import { AppShell } from "@/components/AppShell";
import { safeRedirect } from "@/lib/redirect";
import { AuditPage } from "@/pages/AuditPage";
import { AnalyticsPage } from "@/pages/AnalyticsPage";
import { PoliciesPage } from "@/pages/PoliciesPage";
import { KeyPage } from "@/pages/KeyPage";
import { OverviewPage } from "@/pages/OverviewPage";
import { GuardrailsPage } from "@/pages/GuardrailsPage";
import { MCPPage } from "@/pages/MCPPage";
import { SkillsPage } from "@/pages/SkillsPage";
import { ToolsPage } from "@/pages/ToolsPage";
import { DatasetsPage } from "@/pages/DatasetsPage";
import { BenchmarksPage } from "@/pages/BenchmarksPage";
import { BenchmarkPage } from "@/pages/BenchmarkPage";
import { PlaygroundPage } from "@/pages/PlaygroundPage";
import { ConfigsPage } from "@/pages/ConfigsPage";
import { KeysPage } from "@/pages/KeysPage";
import { LoginPage } from "@/pages/LoginPage";
import { LogsPage } from "@/pages/LogsPage";
import { ModelsPage } from "@/pages/ModelsPage";
import { ProviderDetailPage } from "@/pages/ProviderDetailPage";
import { ProvidersPage } from "@/pages/ProvidersPage";
import { ForgotPasswordPage, ResetPasswordPage } from "@/pages/ResetPages";
import { SecurityPage } from "@/pages/SecurityPage";
import { AlertsPage } from "@/pages/AlertsPage";
import { SmartRoutingPage } from "@/pages/SmartRoutingPage";
import { SettingsPage } from "@/pages/SettingsPage";
import { ServiceAccountPage } from "@/pages/ServiceAccountPage";
import { TeamDetailPage } from "@/pages/TeamDetailPage";
import { TeamsPage } from "@/pages/TeamsPage";
import { UsersPage } from "@/pages/UsersPage";

interface RouterContext {
  api: ApiClient;
  queryClient: QueryClient;
}

const rootRoute = createRootRouteWithContext<RouterContext>()({ component: Outlet });

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/login",
  validateSearch: (s: Record<string, unknown>): { redirect?: string } =>
    typeof s.redirect === "string" ? { redirect: s.redirect } : {},
  component: LoginPage,
});

const forgotRoute = createRoute({ getParentRoute: () => rootRoute, path: "/forgot-password", component: ForgotPasswordPage });
const resetRoute = createRoute({ getParentRoute: () => rootRoute, path: "/reset-password", component: ResetPasswordPage });

const indexRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  beforeLoad: () => {
    throw redirect({ to: "/overview" });
  },
});

// The guard: every page below needs a session.
const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: "app",
  beforeLoad: async ({ context, location }) => {
    try {
      await context.queryClient.fetchQuery(meQuery(context.api));
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        throw redirect({ to: "/login", search: { redirect: location.href } });
      }
      throw e;
    }
  },
  component: AppShell,
});

const overviewRoute = createRoute({ getParentRoute: () => appRoute, path: "/overview", component: OverviewPage });
const analyticsRoute = createRoute({ getParentRoute: () => appRoute, path: "/analytics", component: AnalyticsPage });
const logsRoute = createRoute({ getParentRoute: () => appRoute, path: "/logs", component: LogsPage });
const auditRoute = createRoute({ getParentRoute: () => appRoute, path: "/audit", component: AuditPage });
const securityRoute = createRoute({ getParentRoute: () => appRoute, path: "/security", component: SecurityPage });
const alertsRoute = createRoute({ getParentRoute: () => appRoute, path: "/alerts", component: AlertsPage });
const smartRoutingRoute = createRoute({ getParentRoute: () => appRoute, path: "/smart-routing", component: SmartRoutingPage });
const settingsRoute = createRoute({ getParentRoute: () => appRoute, path: "/settings", component: SettingsPage });
const providersRoute = createRoute({ getParentRoute: () => appRoute, path: "/providers", component: ProvidersPage });
const providerRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/providers/$providerId",
  component: ProviderDetailPage,
});
const modelsRoute = createRoute({ getParentRoute: () => appRoute, path: "/models", component: ModelsPage });
const configsRoute = createRoute({ getParentRoute: () => appRoute, path: "/configs", component: ConfigsPage });
const keysRoute = createRoute({ getParentRoute: () => appRoute, path: "/keys", component: KeysPage });

const teamsRoute = createRoute({ getParentRoute: () => appRoute, path: "/teams", component: TeamsPage });
const teamRoute = createRoute({ getParentRoute: () => appRoute, path: "/teams/$teamId", component: TeamDetailPage });
const accountRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/service-accounts/$accountId",
  component: ServiceAccountPage,
});
const policiesRoute = createRoute({ getParentRoute: () => appRoute, path: "/policies", component: PoliciesPage });
const guardrailsRoute = createRoute({ getParentRoute: () => appRoute, path: "/guardrails", component: GuardrailsPage });
// The Budgets page became Policies; old links still work.
const budgetsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/budgets",
  beforeLoad: () => {
    throw redirect({ to: "/policies" });
  },
});
const keyRoute = createRoute({ getParentRoute: () => appRoute, path: "/keys/$keyId", component: KeyPage });
const usersRoute = createRoute({ getParentRoute: () => appRoute, path: "/users", component: UsersPage });

const playgroundRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/playground",
  validateSearch: (s: Record<string, unknown>): { config?: string } => (typeof s.config === "string" ? { config: s.config } : {}),
  component: PlaygroundPage,
});

const toolsRoute = createRoute({ getParentRoute: () => appRoute, path: "/skill-tools", component: ToolsPage });
const mcpRoute = createRoute({ getParentRoute: () => appRoute, path: "/mcp-servers", component: MCPPage });

const skillsRoute = createRoute({ getParentRoute: () => appRoute, path: "/skills", component: SkillsPage });

const datasetsRoute = createRoute({ getParentRoute: () => appRoute, path: "/datasets", component: DatasetsPage });

const benchmarksRoute = createRoute({
  getParentRoute: () => appRoute,
  path: "/benchmarks",
  validateSearch: (s: Record<string, unknown>): { models?: string } => (typeof s.models === "string" ? { models: s.models } : {}),
  component: BenchmarksPage,
});
const benchmarkRoute = createRoute({ getParentRoute: () => appRoute, path: "/benchmarks/$benchmarkId", component: BenchmarkPage });

const routeTree = rootRoute.addChildren([
  loginRoute, forgotRoute, resetRoute,
  indexRoute,
  appRoute.addChildren([overviewRoute, analyticsRoute, logsRoute, auditRoute, securityRoute,
    alertsRoute,
    settingsRoute, providersRoute, providerRoute, modelsRoute, configsRoute, keysRoute, teamsRoute, teamRoute, accountRoute, budgetsRoute, policiesRoute, keyRoute, usersRoute, playgroundRoute, mcpRoute, skillsRoute, toolsRoute, datasetsRoute, benchmarksRoute, benchmarkRoute, guardrailsRoute, smartRoutingRoute]),
]);

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof createAppRouter>;
  }
}

function createAppRouter(context: RouterContext, history?: RouterHistory) {
  return createRouter({ routeTree, context, ...(history ? { history } : {}), defaultPreload: false });
}

/** AppOptions lets tests inject the fake API and a memory history. */
export interface AppOptions {
  fetch?: typeof fetch;
  history?: RouterHistory;
}

/** createApp wires the API client, Query cache and router into one element. */
export function createApp(o: AppOptions = {}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } },
  });
  // The client's 401 handler needs the router, and the router needs the client.
  const holder: { router?: ReturnType<typeof createAppRouter> } = {};
  const api = createApiClient({
    ...(o.fetch ? { fetch: o.fetch } : {}),
    onUnauthorized: () => {
      const router = holder.router;
      if (!router || router.state.location.pathname === "/login") return;
      const here = router.state.location.href;
      queryClient.clear();
      void router.navigate({ to: "/login", search: { redirect: safeRedirect(here) } });
    },
  });
  const router = createAppRouter({ api, queryClient }, o.history);
  holder.router = router;
  const element = (
    <ApiContext.Provider value={api}>
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </ApiContext.Provider>
  );
  return { element, router, queryClient, api };
}
