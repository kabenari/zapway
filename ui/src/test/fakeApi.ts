import type { components } from "@/api/schema";
import type { ModelDeployment } from "@/api/deploymentQueries";
import type { ProviderLimit } from "@/api/providerLimitQueries";
import type { Alias, Budget, Config, KeyPolicy } from "@/api/wi24Queries";
import type { Credential, Key, Model, Provider, ProviderManifest, User } from "@/api/queries";

/** Call is one request the fake saw. */
export interface Call {
  method: string;
  path: string;
  query: URLSearchParams;
  body: unknown;
}

interface Override {
  method: string;
  path: RegExp;
  status: number;
  body?: unknown;
  headers?: Record<string, string>;
}

const NOW = "2026-06-01T12:00:00Z";
export const adminUser: User = { id: "usr_admin", org_id: "org_1", email: "admin@example.com", name: "Admin", role: "admin" };
export const ADMIN_PASSWORD = "correct horse battery staple";
/** The token the fake returns in the login body. Tests assert it is never stored. */
export const SESSION_TOKEN = "zws_fake_session_token_value";

export const openaiCompat: ProviderManifest = {
  id: "openai-compatible",
  name: "OpenAI-compatible",
  base_url_required: true,
  default_base_url: "http://localhost:11434/v1",
  capabilities: ["chat"],
  auth_modes: [
    {
      id: "api_key",
      name: "API key",
      fields: [{ name: "api_key", label: "API key", type: "password", required: false, secret: true }],
    },
  ],
};

export function alertChannel(
  over: Partial<components["schemas"]["AlertChannel"]> = {},
): components["schemas"]["AlertChannel"] {
  return {
    id: "alch_1",
    name: "ops",
    type: "slack",
    server: false,
    enabled: true,
    kinds: ["provider_down"],
    team_ids: [],
    secrets_set: ["url"],
    host: "hooks.example.com",
    last_result: null,
    ...over,
  };
}

export function requestTypes(
  over: Partial<components["schemas"]["RequestTypes"]> = {},
): components["schemas"]["RequestTypes"] {
  return {
    configured: false,
    enabled: false,
    model: "",
    backup: "",
    pay_key_id: "",
    share: 10,
    key_ids: [],
    policy_ids: [],
    daily_cap_usd: 1,
    answers: {
      difficulty: [
        { value: "simple", description: "d" },
        { value: "hard", description: "d" },
      ],
      kinds: [
        { value: "chat", description: "d" },
        { value: "code", description: "d" },
      ],
    },
    compare: {},
    receivers: [],
    updated_at: null,
    ...over,
  };
}

export function provider(over: Partial<Provider> = {}): Provider {
  return {
    id: "prov_1",
    slug: "ollama",
    type: "openai-compatible",
    name: "Ollama",
    base_url: "http://localhost:11434/v1",
    settings: { auth_mode: "api_key" },
    enabled: true,
    created_at: NOW,
    updated_at: NOW,
    ...over,
  };
}

export function key(over: Partial<Key> = {}): Key {
  return {
    id: "key_1",
    name: "ci",
    prefix: "gw-abcd",
    user_id: adminUser.id,
    team_id: null,
    service_account_id: null,
    config_id: null,
    metadata: {},
    disabled: false,
    expires_at: null,
    created_at: NOW,
    updated_at: NOW,
    has_limits: true,
    budget_ids: [],
    policy_id: null,
    ...over,
  };
}

export function limitPolicy(over: Partial<components["schemas"]["LimitPolicy"]> = {}): components["schemas"]["LimitPolicy"] {
  return {
    id: "lpol_1",
    name: "tier-1",
    budget_mode: "per_key",
    allowed_models: ["*"],
    denied_models: [],
    rate_limits: { rpm: 60, tpm: 0 },
    budgets: [{ period: "monthly", limit_usd: 50, spent_usd: 0, reset_at: null }],
    unlimited_budget: false,
    provider_budget_ids: [],
    request_logging: null,
    zero_retention: null,
    complete: true,
    key_count: 0,
    created_at: NOW,
    updated_at: NOW,
    ...over,
  };
}

export interface FakeState {
  limitPolicies: components["schemas"]["LimitPolicy"][];
  guardrails: components["schemas"]["NamedGuardrail"][];
  policyRequests: components["schemas"]["PolicyRequest"][];
  session: boolean;
  alertChannels: components["schemas"]["AlertChannel"][];
  alertHistory: components["schemas"]["AlertDelivery"][];
  settings: components["schemas"]["Settings"];
  requestTypes: components["schemas"]["RequestTypes"];
  requestTypeSummary: components["schemas"]["RequestTypeSummary"];
  routePicks: components["schemas"]["RoutePick"][];
  routePickSummary: components["schemas"]["RoutePickSummary"];
  user: User;
  types: ProviderManifest[];
  providers: Provider[];
  credentials: Credential[];
  /** commitments is keyed by provider id. */
  commitments: Record<string, components["schemas"]["ProviderCommitment"]>;
  /** providerLimits is keyed by provider or credential id. */
  providerLimits: Record<string, Partial<ProviderLimit>>;
  models: Model[];
  modelWatch: components["schemas"]["ModelWatch"];
  keys: Key[];
  configs: Config[];
  aliases: Alias[];
  modelDeployments: ModelDeployment[];
  /** upstream is what the fake provider reports it serves. */
  upstream: string[];
  policy: KeyPolicy;
  budgets: Budget[];
  sharedBudgets: components["schemas"]["SharedBudget"][];
  /** dataPlaneUrl is GW_PUBLIC_URL; "" when unset. */
  dataPlaneUrl: string;
  /** succeeded is how many requests usage analytics reports as answered. */
  succeeded: number;
  /** pageSize limits list pages so tests can exercise "Load more". */
  pageSize: number;
}

/** FakeApi is an in-memory admin API behind a fetch function. */
export interface FakeApi {
  fetch: typeof fetch;
  state: FakeState;
  calls: Call[];
  /** fail makes the next matching request answer with status and an Error body (one shot). */
  fail(method: string, path: RegExp, status: number, code: string, message: string, headers?: Record<string, string>): void;
  callsTo(method: string, path: RegExp): Call[];
}

const json = (status: number, body: unknown, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } });
const errBody = (code: string, message: string) => ({ error: { code, message } });

function page<T extends { id: string }>(items: T[], q: URLSearchParams, size: number) {
  const after = q.get("after");
  const start = after ? items.findIndex((i) => i.id === after) + 1 : 0;
  const slice = items.slice(start, start + size);
  const more = start + size < items.length;
  return { data: slice, next_after: more ? (slice[slice.length - 1]?.id ?? null) : null };
}

/** sse answers with an event stream holding the given chunks. */
export function sse(chunks: string[]): Response {
  const encoder = new TextEncoder();
  const stream = new ReadableStream<Uint8Array>({
    start(c) {
      chunks.forEach((x) => c.enqueue(encoder.encode(x)));
      c.close();
    },
  });
  return new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } });
}

export const textFrame = (content: string) => `data: ${JSON.stringify({ choices: [{ index: 0, delta: { content } }] })}\n\n`;

export function traceFrame(model: string, over: Record<string, unknown> = {}): string {
  const [provider = "", name = model] = model.split("/");
  const trace = {
    trace_id: "tr_1", provider, model: name, outcome: "ok", error_kind: "", status: 200, ttfb_ms: 210, latency_ms: 1430,
    usage: { prompt_tokens: 12, completion_tokens: 80 }, usage_source: "provider", cost_usd: "0.000412", priced: true,
    attempts: 1, fallbacks: 0, ...over,
  };
  return `event: gw.trace\ndata: ${JSON.stringify(trace)}\n\n`;
}

const playgroundFrames = (model: string) => [textFrame("echo from "), textFrame(model), "data: [DONE]\n\n", traceFrame(model)];

/** createFakeApi starts logged out with one provider type and nothing else. */
export function createFakeApi(init: Partial<FakeState> = {}): FakeApi {
  const state: FakeState = {
    session: false,
    user: adminUser,
    types: [openaiCompat],
    providers: [],
    credentials: [],
    providerLimits: {},
    commitments: {},
    models: [],
    modelWatch: { enabled: true, feed: { enabled: false, fetched_at: null, error: "" }, problems: [], providers: [] },
    keys: [],
    configs: [],
    aliases: [],
    modelDeployments: [],
    upstream: [],
    policy: {},
    budgets: [],
    sharedBudgets: [],
    limitPolicies: [],
    guardrails: [],
    alertChannels: [],
    alertHistory: [],
    settings: {
      security_checks: { value: true, source: "default" },
      model_watch: { value: false, source: "server" },
      log_retention: { days: 7, source: "default", available: true },
      server_only: [{ name: "Master key", env: "GW_MASTER_KEY", set: true }],
    },
    requestTypes: requestTypes(),
    routePicks: [],
    routePickSummary: {
      from: NOW, to: NOW, requests: 0, groups: [], label_cost_usd: 0, asked: 0, mean_label_ms: 0, p95_label_ms: 0, dropped: 0,
    },
    requestTypeSummary: {
      from: NOW, to: NOW, group: "key", labelled: 0, private: 0, failed: 0, groups: [], models: [],
      difficulty_confidence: 0, kind_confidence: 0, label_cost_usd: 0, label_ms: 0, dropped: 0, capped: 0, estimate: null,
    },
    policyRequests: [],
    dataPlaneUrl: "https://gw.example.test",
    succeeded: 0,
    pageSize: 100,
    ...init,
  };
  const calls: Call[] = [];
  const overrides: Override[] = [];
  let seq = 0;
  const id = (p: string) => `${p}_n${++seq}`;
  const limitOf = (scope: string): ProviderLimit => ({
    rpm: 0, tpm: 0, budget_usd: 0, budget_period: "", used_requests: 0, used_tokens: 0, spent_usd: 0, resets_at: null, full: "",
    ...state.providerLimits[scope],
  });

  const handle = async (req: Request): Promise<Response> => {
    const url = new URL(req.url, "http://gw.test");
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const text = await req.clone().text();
    const body: unknown = text ? JSON.parse(text) : undefined;
    calls.push({ method: req.method, path, query: url.searchParams, body });

    const oi = overrides.findIndex((o) => o.method === req.method && o.path.test(path));
    if (oi >= 0) {
      const [o] = overrides.splice(oi, 1);
      if (o) return json(o.status, o.body, o.headers);
    }

    if (req.method === "GET" && path === "/auth/options") return json(200, { password_reset: false });
    if (req.method === "POST" && path === "/auth/password-reset") return new Response(null, { status: 202 });
    if (req.method === "POST" && path === "/auth/password-reset/confirm") return new Response(null, { status: 204 });
    if (req.method === "POST" && path === "/auth/login") {
      const b = body as { email: string; password: string };
      if (b.email !== state.user.email || b.password !== ADMIN_PASSWORD) {
        return json(401, errBody("invalid_credentials", "Invalid email or password."));
      }
      state.session = true;
      return json(200, { token: SESSION_TOKEN, expires_at: "2026-06-02T12:00:00Z", user: state.user });
    }
    if (!state.session) return json(401, errBody("unauthorized", "Log in first."));
    if (req.method === "POST" && path === "/auth/logout") {
      state.session = false;
      return new Response(null, { status: 204 });
    }
    if (req.method === "GET" && path === "/auth/me") return json(200, state.user);
    if (path === "/protection" || path.startsWith("/traffic/")) {
      const stopped_at = path === "/traffic/stop" ? "2026-06-01T12:00:00Z" : null;
      return json(200, { mode: "off", available: true, stopped_at, keys: [] });
    }
    if (/^\/keys\/[^/]+\/(protection|resume)$/.test(path)) {
      return json(200, { key_id: "key_1", key_name: "k", exempt: false, paused_at: null, would_pause_at: null, reason: "" });
    }
    if (req.method === "GET" && path === "/auth/two-step") {
      return json(200, { enabled: false, recovery_codes_left: 0, required: false, available: true });
    }
    if (req.method === "POST" && path === "/auth/two-step/setup") {
      return json(200, { secret: "JBSWY3DPEHPK3PXP", otpauth_url: "otpauth://totp/zapway" });
    }
    if (req.method === "POST" && path === "/auth/two-step/confirm") return json(200, { recovery_codes: ["aaaa-bbbb", "cccc-dddd"] });
    if (req.method === "GET" && path === "/security/sign-in") return json(200, { require_two_step: false, available: true });
    if (/^\/keys\/[^/]+\/allowed-sources$/.test(path)) {
      return json(200, { sources: req.method === "PUT" ? (body as { sources: string[] }).sources : [] });
    }
    if (req.method === "POST" && path === "/auth/password") {
      const b = body as { current_password: string };
      if (b.current_password !== ADMIN_PASSWORD) {
        return json(400, errBody("invalid_credentials", "current password is incorrect"));
      }
      return new Response(null, { status: 204 });
    }
    if (req.method === "GET" && path === "/provider-types") return json(200, { data: state.types });

    let m: RegExpMatchArray | null;
    // shared budgets
    if (path === "/shared-budgets") {
      if (req.method === "GET") return json(200, page(state.sharedBudgets, url.searchParams, state.pageSize));
      const b = body as { name: string; provider_id?: string; budgets: { period: "daily"; limit_usd: number }[] };
      const made = {
        id: `sbud_${state.sharedBudgets.length + 1}`,
        name: b.name,
        provider_id: b.provider_id ?? null,
        budgets: b.budgets.map((x) => ({ ...x, spent_usd: 0, reset_at: null })),
        key_count: 0,
        created_at: "2026-06-01T12:00:00Z",
        updated_at: "2026-06-01T12:00:00Z",
      };
      state.sharedBudgets.push(made);
      return json(201, made);
    }
    if ((m = path.match(/^\/shared-budgets\/([^/]+)$/)) && req.method === "DELETE") {
      const sb = state.sharedBudgets.find((x) => x.id === m?.[1]);
      if (sb && sb.key_count > 0) return json(409, errBody("in_use", "The resource is still referenced by another resource."));
      state.sharedBudgets = state.sharedBudgets.filter((x) => x !== sb);
      return new Response(null, { status: 204 });
    }

    // providers
    if (path === "/providers") {
      if (req.method === "GET") return json(200, page(state.providers, url.searchParams, state.pageSize));
      if (req.method === "POST") {
        const b = body as Partial<Provider>;
        if (state.providers.some((p) => p.slug === b.slug)) return json(409, errBody("conflict", "A provider with this slug already exists."));
        const p = provider({ id: id("prov"), slug: b.slug ?? "", type: b.type ?? "", name: b.name ?? b.slug ?? "", base_url: b.base_url ?? "", settings: b.settings ?? {} });
        state.providers.push(p);
        return json(201, p);
      }
    }
    if ((m = path.match(/^\/providers\/([^/]+)$/))) {
      const p = state.providers.find((x) => x.id === m?.[1]);
      if (!p) return json(404, errBody("not_found", "Provider not found."));
      if (req.method === "GET") return json(200, p);
      if (req.method === "PATCH") return json(200, Object.assign(p, body));
      if (req.method === "DELETE") {
        state.providers = state.providers.filter((x) => x !== p);
        return new Response(null, { status: 204 });
      }
    }
    // provider commitment
    if ((m = path.match(/^\/providers\/([^/]+)\/commitment$/))) {
      const id = m[1] ?? "";
      if (req.method === "DELETE") {
        delete state.commitments[id];
        return new Response(null, { status: 204 });
      }
      if (req.method === "PUT") {
        const v = body as components["schemas"]["ProviderCommitmentValues"];
        state.commitments[id] = { ...v, used_before_usd: v.used_before_usd ?? 0, used_usd: v.used_before_usd ?? 0, per_day_usd: 0, warnings: [] };
      }
      return json(200, { commitment: state.commitments[id] ?? null, note: "Only calls through this gateway are counted." });
    }

    // provider limits
    if ((m = path.match(/^\/providers\/([^/]+)(?:\/credentials\/([^/]+))?\/limits$/))) {
      const id = m[2] ?? m[1] ?? "";
      if (req.method === "PUT") {
        state.providerLimits[id] = body as Partial<ProviderLimit>;
        return json(200, limitOf(id));
      }
      return json(200, {
        provider: limitOf(id),
        credentials: state.credentials.filter((c) => c.provider_id === m?.[1]).map((c) => ({ id: c.id, label: c.label, enabled: c.enabled, limit: limitOf(c.id) })),
      });
    }

    // credentials
    if ((m = path.match(/^\/providers\/([^/]+)\/credentials$/))) {
      const pid = m[1] ?? "";
      if (req.method === "GET") return json(200, page(state.credentials.filter((c) => c.provider_id === pid), url.searchParams, state.pageSize));
      if (req.method === "POST") {
        const b = body as { label?: string; weight?: number };
        const c: Credential = { id: id("cred"), provider_id: pid, label: b.label ?? "", weight: b.weight ?? 1, enabled: true, key_version: 1, created_at: NOW, updated_at: NOW };
        state.credentials.push(c);
        return json(201, c);
      }
    }
    if ((m = path.match(/^\/providers\/([^/]+)\/credentials\/([^/]+)$/))) {
      const c = state.credentials.find((x) => x.id === m?.[2]);
      if (!c) return json(404, errBody("not_found", "Credential not found."));
      if (req.method === "PATCH") {
        const rest = { ...(body as Record<string, unknown>) };
        delete rest.secret; // a rotated secret is never stored in the fake or echoed back
        return json(200, Object.assign(c, rest));
      }
      if (req.method === "DELETE") {
        state.credentials = state.credentials.filter((x) => x !== c);
        return new Response(null, { status: 204 });
      }
    }
    // models
    if (path === "/models") {
      if (req.method === "GET") {
        const pid = url.searchParams.get("provider_id");
        return json(200, page(state.models.filter((x) => !pid || x.provider_id === pid), url.searchParams, state.pageSize));
      }
      if (req.method === "POST") {
        const b = body as { provider_id: string; name: string; upstream_id?: string };
        const prov = state.providers.find((p) => p.id === b.provider_id);
        const mod: Model = { id: id("mod"), provider_id: b.provider_id, name: b.name, slug: `${prov?.slug ?? "?"}/${b.name}`, upstream_id: b.upstream_id ?? b.name, pricing_override: {}, capabilities: [], enabled: true, created_at: NOW, updated_at: NOW };
        state.models.push(mod);
        return json(201, mod);
      }
    }
    if ((m = path.match(/^\/models\/([^/]+)$/)) && req.method === "DELETE") {
      state.models = state.models.filter((x) => x.id !== m?.[1]);
      return new Response(null, { status: 204 });
    }
    // WI-57: a model test fails for an upstream id holding "wrong".
    if ((m = path.match(/^\/models\/([^/]+)\/test$/))) {
      const mod = state.models.find((x) => x.id === m?.[1]);
      const ok = !mod?.upstream_id.includes("wrong");
      return json(200, {
        status: ok ? "ok" : "failed", kind: "chat", message: ok ? "The model answered." : "Not found. (HTTP 404)",
        provider_error: ok ? "" : "The model does not exist", reply: ok ? "hello there" : "", latency_ms: 42,
        input_tokens: ok ? 5 : 0, output_tokens: ok ? 2 : 0, priced: ok, cost_usd: ok ? "0.000009" : "",
      });
    }
    if (path === "/playground/embed") {
      const { model } = body as { model: string };
      const trace = JSON.parse(traceFrame(model).split("data: ")[1] ?? "{}") as Record<string, unknown>;
      return json(200, { trace, dimensions: 1536, preview: [0.25, -0.5] });
    }
    // WI-24: connection test, discovery, configs, aliases, key policy and budgets
    if (/^\/providers\/[^/]+\/test$/.test(path)) {
      return json(200, { status: "ok", method: "list_models", identity: "", details: { models: "2" }, message: "Connection succeeded.", latency_ms: 4 });
    }
    if ((m = path.match(/^\/providers\/([^/]+)\/upstream-models$/))) {
      const have = state.models.filter((x) => x.provider_id === m?.[1]).map((x) => x.upstream_id);
      const data = state.upstream.map((u) => ({ id: u, display_name: u, context_window: 0, max_output_tokens: 0, capabilities: [], imported: have.includes(u) }));
      return json(200, { supported: true, data });
    }
    if ((m = path.match(/^\/providers\/([^/]+)\/models\/import$/))) {
      const pid = m[1] ?? "";
      const slug = state.providers.find((p) => p.id === pid)?.slug ?? "?";
      const created = (body as { models: { upstream_id: string }[] }).models.map((u) => {
        const mod: Model = { id: id("mod"), provider_id: pid, name: u.upstream_id, slug: `${slug}/${u.upstream_id}`, upstream_id: u.upstream_id, pricing_override: {}, capabilities: [], enabled: true, created_at: NOW, updated_at: NOW };
        state.models.push(mod);
        return mod;
      });
      return json(200, { created, skipped: [] });
    }
    if (path === "/configs") {
      if (req.method === "GET") return json(200, page(state.configs, url.searchParams, state.pageSize));
      const c: Config = { id: id("cfg"), version: 1, created_at: NOW, updated_at: NOW, ...(body as { name: string; body: Record<string, never> }) };
      state.configs.push(c);
      return json(201, c);
    }
    if ((m = path.match(/^\/configs\/([^/]+)$/))) {
      const c = state.configs.find((x) => x.id === m?.[1]);
      if (c && req.method === "PATCH") return json(200, Object.assign(c, body));
    }
    if (path === "/aliases") {
      if (req.method === "GET") return json(200, page(state.aliases, url.searchParams, state.pageSize));
      const a: Alias = { id: id("als"), created_at: NOW, updated_at: NOW, ...(body as { name: string; config_id: string }) };
      state.aliases.push(a);
      return json(201, a);
    }
    if (path === "/model-watch") return json(200, state.modelWatch);
    if (path === "/model-watch/feed") {
      state.modelWatch.feed.enabled = (body as { enabled: boolean }).enabled;
      return json(200, state.modelWatch);
    }
    if (path === "/model-deployments") {
      if (req.method === "GET") return json(200, page(state.modelDeployments, url.searchParams, state.pageSize));
      const b = body as { name: string; deployments: { model: string; weight?: number }[] };
      const d = { id: id("als"), config_id: id("cfg"), created_at: NOW, updated_at: NOW, name: b.name, deployments: b.deployments.map((x) => ({ weight: 1, ...x })) };
      state.modelDeployments.push(d);
      return json(201, d);
    }
    if ((m = path.match(/^\/model-deployments\/([^/]+)$/))) {
      const d = state.modelDeployments.find((x) => x.id === m?.[1]);
      if (!d) return json(404, errBody("not_found", "Model not found."));
      if (req.method === "DELETE") {
        state.modelDeployments = state.modelDeployments.filter((x) => x !== d);
        return new Response(null, { status: 204 });
      }
      const b = body as { name: string; deployments: { model: string; weight?: number }[] };
      return json(200, Object.assign(d, { name: b.name, deployments: b.deployments.map((x) => ({ weight: 1, ...x })) }));
    }
    if (/^\/keys\/[^/]+\/policy$/.test(path)) {
      if (req.method === "PUT") state.policy = body as KeyPolicy;
      return json(200, state.policy);
    }
    // WI-65: limit policies, the key page and its requests
    if (path === "/limit-policies") {
      if (req.method === "GET") return json(200, { data: state.limitPolicies, next_after: null });
      const b = body as components["schemas"]["LimitPolicyWrite"];
      const made = limitPolicy({ ...b, id: id("lpol"), budgets: (b.budgets ?? []).map((x) => ({ ...x, spent_usd: 0, reset_at: null })) });
      state.limitPolicies.push(made);
      return json(201, made);
    }
    if ((m = path.match(/^\/limit-policies\/([^/]+)$/)) && req.method === "PUT") {
      const p = state.limitPolicies.find((x) => x.id === m?.[1]);
      return p ? json(200, p) : json(404, errBody("not_found", "Policy not found."));
    }
    if ((m = path.match(/^\/keys\/([^/]+)\/limits$/)) && req.method === "GET") {
      const k = state.keys.find((x) => x.id === m?.[1]);
      if (!k) return json(404, errBody("not_found", "Key not found."));
      const p = state.limitPolicies.find((x) => x.id === k.policy_id);
      return json(200, {
        policy: p ? { id: p.id, name: p.name } : null,
        budget_mode: p?.budget_mode ?? "",
        allowed_models: p?.allowed_models ?? [],
        denied_models: [],
        rpm: p?.rate_limits?.rpm ?? null,
        tpm: p?.rate_limits?.tpm ?? null,
        unlimited_budget: false,
        request_logging: null,
        budgets: [{ source: "key", name: "", provider_id: null, period: "monthly", limit_usd: 50, spent_usd: 20, left_usd: 30, reset_at: NOW }],
        config: null,
        owner: state.user.email,
        expires_at: k.expires_at,
      });
    }
    if (path === "/policy-requests") return json(200, { data: state.policyRequests.filter((r) => r.status === "pending") });
    if ((m = path.match(/^\/keys\/([^/]+)\/policy-requests$/))) {
      const kid = m[1] ?? "";
      if (req.method === "GET") return json(200, { data: state.policyRequests.filter((r) => r.key_id === kid) });
      const b = body as { policy_id: string; reason: string };
      const made = {
        id: id("preq"), key_id: kid, key_name: state.keys.find((k) => k.id === kid)?.name ?? "", policy_id: b.policy_id,
        policy_name: state.limitPolicies.find((p) => p.id === b.policy_id)?.name ?? "", requested_by: state.user.id,
        requester: state.user.email, reason: b.reason, status: "pending" as const, decided_by: "", note: "", created_at: NOW, decided_at: null,
      };
      state.policyRequests.push(made);
      return json(201, made);
    }
    if ((m = path.match(/^\/keys\/[^/]+\/policy-requests\/([^/]+)\/(approve|reject)$/))) {
      const r = state.policyRequests.find((x) => x.id === m?.[1]);
      if (!r) return json(404, errBody("not_found", "Request not found."));
      r.status = m[2] === "approve" ? "approved" : "rejected";
      return json(200, r);
    }
    if (/^\/keys\/[^/]+\/usage$/.test(path)) {
      const stats = { requests: 0, errors: 0, input_tokens: 0, output_tokens: 0, cached_tokens: 0, cost_nanousd: 0, latency_avg_ms: null, latency_p95_ms: null, limit_rejections: 0 };
      return json(200, { from: NOW, to: NOW, totals: stats, groups: [], truncated: false, series: [], tag_keys: [] });
    }
    if (path === "/analytics/requests" || /^\/keys\/[^/]+\/requests$/.test(path)) return json(200, { data: [] });
    if (/^\/keys\/[^/]+\/budgets$/.test(path)) return json(200, { data: state.budgets });
    if ((m = path.match(/^\/keys\/[^/]+\/budgets\/([^/]+)$/))) {
      if (req.method === "DELETE") return new Response(null, { status: 204 });
      return json(200, { period: m[1], limit_usd: (body as { limit_usd: number }).limit_usd, spent_usd: 0, reset_at: null });
    }
    // WI-25: playground
    if (path === "/playground/info") return json(200, { data_plane_url: state.dataPlaneUrl });
    if (path === "/playground/run") {
      const model = (body as { request: { model: string } }).request.model;
      return sse(playgroundFrames(model));
    }
    if (path === "/service-accounts" && req.method === "GET") return json(200, { data: [], next_after: null });
    // keys
    if (path === "/keys") {
      if (req.method === "GET") return json(200, page(state.keys, url.searchParams, state.pageSize));
      if (req.method === "POST") {
        const b = body as { name: string; expires_at: string | null };
        const k = key({ id: id("key"), name: b.name, expires_at: b.expires_at, prefix: "gw-newk", policy_id: (body as { policy_id?: string }).policy_id ?? null });
        state.keys.push(k);
        return json(201, { ...k, key: "gw-PLAINTEXT-ONLY-ONCE" });
      }
    }
    if ((m = path.match(/^\/keys\/([^/]+)$/))) {
      const k = state.keys.find((x) => x.id === m?.[1]);
      if (!k) return json(404, errBody("not_found", "Key not found."));
      if (req.method === "GET") return json(200, k);
      if (req.method === "PATCH") return json(200, Object.assign(k, body));
      if (req.method === "DELETE") {
        state.keys = state.keys.filter((x) => x !== k);
        return new Response(null, { status: 204 });
      }
    }
    if (req.method === "GET" && path === "/analytics/usage") {
      const totals = {
        requests: state.succeeded, errors: 0, input_tokens: 0, output_tokens: 0, cached_tokens: 0, cost_nanousd: 0,
        latency_avg_ms: null, latency_p95_ms: null, limit_rejections: 0,
      };
      return json(200, { from: NOW, to: NOW, totals, groups: [], series: [], truncated: false, tag_keys: [] });
    }
    if (path === "/guardrail-templates") {
      return json(200, {
        data: [
          { id: "secrets", name: "Keys and secrets", does: "Finds API keys.", misses: "Passwords.", rules: [{ type: "secrets", action: "audit" }] },
        ],
      });
    }
    if (path === "/guardrails") {
      if (req.method === "GET") return json(200, { data: state.guardrails, next_after: null });
      const b = body as components["schemas"]["GuardrailCreate"];
      const check = b.check && { check: b.check, receiver: "hooks.example.com", secrets_set: Object.keys(b.secrets ?? {}) };
      const made = { id: id("grl"), name: b.name, template: b.template, rules: b.rules ?? [], ...check, enabled: false, targets: [], hits_7d: 0, created_at: NOW, updated_at: NOW };
      state.guardrails.push(made);
      return json(201, made);
    }
    if (path === "/guardrails/kinds") {
      const field = (name: string, type: "url" | "secret" | "textarea" | "model" | "key", label: string, destination = false) => ({
        name, type, label, help: `${label}.`, required: type !== "secret", destination,
      });
      return json(200, {
        data: [
          {
            id: "webhook", name: "Your own web service", does: "Asks your service.", misses: "What it misses.", docs: "", can_hide: true, outside: false,
            fields: [field("url", "url", "Address", true), field("secret", "secret", "Credential")],
          },
          {
            id: "lakera", name: "Lakera Guard", does: "Sends the text to Lakera.", misses: "What it misses.", docs: "https://docs.lakera.ai/docs/api/guard",
            can_hide: true, outside: true, fields: [field("api_key", "secret", "API key")],
          },
        ],
      });
    }
    if (path === "/guardrails/try") return json(200, { verdict: "hidden", text: "a [REDACTED_SECRET] b", matches: [] });
    if (/^\/guardrails\/[^/]+\/hits$/.test(path)) return json(200, { data: [{ date: "2026-06-01", blocked: 1, redacted: 2, recorded: 3 }] });
    if ((m = path.match(/^\/guardrails\/([^/]+)$/))) {
      const g = state.guardrails.find((x) => x.id === m?.[1]);
      if (!g) return json(404, errBody("not_found", "Guardrail not found."));
      if (req.method === "DELETE") {
        state.guardrails = state.guardrails.filter((x) => x !== g);
        return new Response(null, { status: 204 });
      }
      const patch = body as { enabled?: boolean; name?: string };
      if (patch?.enabled !== undefined) g.enabled = patch.enabled;
      if (patch?.name !== undefined) g.name = patch.name;
      return json(200, g);
    }
    if (/^\/keys\/[^/]+\/guardrails$/.test(path)) {
      return json(200, { data: state.guardrails.map((g) => ({ id: g.id, name: g.name, enabled: g.enabled, scope: "org", source: "Acme" })) });
    }
    if (path === "/alert-channels" && req.method === "GET") return json(200, { data: state.alertChannels });
    if (path === "/alert-channels") {
      const b = body as components["schemas"]["AlertChannelCreate"];
      const c = alertChannel({ id: "alch_new", name: b.name, type: b.type, kinds: b.kinds, team_ids: b.team_ids ?? [] });
      state.alertChannels.push(c);
      return json(201, { ...c, ...(b.type === "webhook" ? { signing_secret: "whsec_fake_once" } : {}) });
    }
    if (/^\/alert-channels\/[^/]+\/test$/.test(path)) return json(200, { ok: false, error: "answered with status 404" });
    if (/^\/alert-channels\/[^/]+\/signing-secret$/.test(path)) {
      return json(200, { ...state.alertChannels[0], signing_secret: "whsec_fake_new" });
    }
    if ((m = path.match(/^\/alert-channels\/([^/]+)$/))) {
      const c = state.alertChannels.find((x) => x.id === m?.[1]);
      if (!c) return json(404, errBody("not_found", "Channel not found."));
      if (req.method === "DELETE") {
        state.alertChannels = state.alertChannels.filter((x) => x !== c);
        return new Response(null, { status: 204 });
      }
      Object.assign(c, body);
      return json(200, c);
    }
    if (path === "/alert-history") return json(200, { data: state.alertHistory, next_after: null });
    if (path === "/request-types/settings") {
      if (req.method === "PUT") {
        const { confirm_receiver, ...b } = body as components["schemas"]["RequestTypesInput"];
        const receivers = confirm_receiver ?? state.requestTypes.receivers;
        Object.assign(state.requestTypes, b, { configured: true, receivers });
      }
      return json(200, state.requestTypes);
    }
    if (path === "/request-types/models") {
      return json(200, { data: [{ model: "dec/m", provider: "dec", provider_name: "Decider Inc", input_usd_per_mtok: 2, output_usd_per_mtok: 8 }] });
    }
    if (path === "/request-types/estimate") return json(200, { requests_7d: 0, daily_usd: null });
    if (path === "/request-types/summary") return json(200, state.requestTypeSummary);
    if (path === "/request-types/picks") return json(200, { data: state.routePicks });
    if (path === "/request-types/picks/summary") return json(200, state.routePickSummary);
    if (path === "/request-types/try") {
      return json(200, {
        private: false, difficulty: "simple", difficulty_confidence: 0.9, kind: "chat", kind_confidence: 0.8,
        model: "dec/m", compare_model: "", cost_usd: 0.00028, ms: 120,
      });
    }
    if (path === "/request-types/accuracy") {
      return json(200, {
        builtin: true, rows: 40, run: 30, unanswered: 1, private_skipped: 0, cost_usd: 0.01, stopped_early: true, capped: false,
        difficulty: [{ value: "simple", right: 9, total: 12 }], kinds: [{ value: "code", right: 5, total: 5 }],
      });
    }
    if (path === "/settings/log-retention/preview") return json(200, { days: 2, rows: 40, oldest_kept: "2026-05-29T00:00:00Z" });
    if (path === "/settings") {
      if (req.method === "PUT") {
        const b = body as components["schemas"]["SettingsUpdate"];
        const s = state.settings;
        if (b.security_checks !== undefined) s.security_checks = { value: b.security_checks, source: "saved" };
        if (b.model_watch !== undefined) s.model_watch = { value: b.model_watch, source: "saved" };
        if (b.log_retention_days !== undefined) s.log_retention = { ...s.log_retention, days: b.log_retention_days, source: "saved" };
      }
      return json(200, state.settings);
    }
    if (req.method === "GET" && ["/analytics/budgets", "/users", "/teams", "/mcp-servers", "/skills", "/service-accounts"].includes(path)) {
      return json(200, { data: [] });
    }
    return json(404, errBody("not_found", `No fake route for ${req.method} ${path}`));
  };

  return {
    state,
    calls,
    fetch: ((input: Request | string | URL, init?: RequestInit) =>
      handle(input instanceof Request ? input : new Request(new URL(String(input), "http://gw.test"), init))) as typeof fetch,
    fail(method, path, status, code, message, headers) {
      overrides.push({ method, path, status, body: errBody(code, message), ...(headers ? { headers } : {}) });
    },
    callsTo: (method, path) => calls.filter((c) => c.method === method && path.test(c.path)),
  };
}
