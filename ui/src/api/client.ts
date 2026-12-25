import createClient, { type Client, type Middleware } from "openapi-fetch";
import type { paths } from "./schema";

/** ApiClient is the typed client for the admin API. */
export type ApiClient = Client<paths>;

/** ApiClientOptions configures createApiClient. */
export interface ApiClientOptions {
  /** fetch lets tests inject the fake API. */
  fetch?: typeof fetch;
  /** onUnauthorized is called on any 401 except the one from /auth/login. */
  onUnauthorized?: () => void;
  /** baseUrl defaults to the spec's servers[0].url. */
  baseUrl?: string;
}

/** ApiError is thrown for any non-2xx answer. */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string | undefined;
  readonly retryAfter: number | undefined;
  constructor(status: number, message: string, code?: string, retryAfter?: number) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.retryAfter = retryAfter;
  }
}

const generic = "Something went wrong. Try again.";

function errorBody(err: unknown): { code?: string; message?: string } | undefined {
  if (typeof err !== "object" || err === null || !("error" in err)) return undefined;
  const inner = (err as { error: unknown }).error;
  if (typeof inner !== "object" || inner === null) return undefined;
  const { code, message } = inner as { code?: unknown; message?: unknown };
  return {
    code: typeof code === "string" ? code : undefined,
    message: typeof message === "string" ? message : undefined,
  };
}

/** errorMessage returns error.message from the spec's Error body, else a generic string. */
export function errorMessage(err: unknown): string {
  if (err instanceof ApiError) return err.message;
  return errorBody(err)?.message ?? generic;
}

/** retryAfterSeconds parses Retry-After on a 429. */
export function retryAfterSeconds(res: Response): number | undefined {
  if (res.status !== 429) return undefined;
  const n = Number.parseInt(res.headers.get("Retry-After") ?? "", 10);
  return Number.isFinite(n) && n >= 0 ? n : undefined;
}

/** toApiError converts an openapi-fetch result's error and response into an ApiError. */
export function toApiError(error: unknown, response: Response): ApiError {
  const body = errorBody(error);
  return new ApiError(response.status, body?.message ?? generic, body?.code, retryAfterSeconds(response));
}

/** createApiClient builds the only object in the app that touches the network. */
export function createApiClient(o: ApiClientOptions = {}): ApiClient {
  // Node's Request (tests) rejects a relative URL, so resolve it against the page origin. In a browser this is the same URL.
  const origin = globalThis.location?.origin ?? "http://localhost";
  const client = createClient<paths>({
    baseUrl: new URL(o.baseUrl ?? "/api/v1", origin).href.replace(/\/$/, ""),
    ...(o.fetch ? { fetch: o.fetch } : {}),
    credentials: "same-origin",
  });
  const mw: Middleware = {
    onResponse({ response, schemaPath }) {
      if (response.status === 401 && schemaPath !== "/auth/login") o.onUnauthorized?.();
      return undefined;
    },
  };
  client.use(mw);
  return client;
}
