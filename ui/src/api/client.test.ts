import { describe, expect, it, vi } from "vitest";
import { ApiError, createApiClient, errorMessage, retryAfterSeconds } from "./client";

const jsonResponse = (status: number, body: unknown, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } });

describe("errorMessage", () => {
  it.each([
    ["the spec error body", { error: { code: "conflict", message: "Slug taken." } }, "Slug taken."],
    ["an ApiError", new ApiError(409, "Already there.", "conflict"), "Already there."],
    ["a network failure", new TypeError("Failed to fetch"), "Something went wrong. Try again."],
    ["a text body", "Bad Gateway", "Something went wrong. Try again."],
    ["undefined", undefined, "Something went wrong. Try again."],
  ])("handles %s", (_name, input, want) => {
    expect(errorMessage(input)).toBe(want);
  });
});

describe("retryAfterSeconds", () => {
  it.each([
    ["a 429 with the header", new Response(null, { status: 429, headers: { "Retry-After": "30" } }), 30],
    ["a 429 without the header", new Response(null, { status: 429 }), undefined],
    ["a 429 with junk", new Response(null, { status: 429, headers: { "Retry-After": "soon" } }), undefined],
    ["another status", new Response(null, { status: 500, headers: { "Retry-After": "30" } }), undefined],
  ])("parses %s", (_name, res, want) => {
    expect(retryAfterSeconds(res)).toBe(want);
  });
});

describe("401 middleware", () => {
  it("calls onUnauthorized for any operation except login", async () => {
    const onUnauthorized = vi.fn();
    const fetchFn = vi.fn(async () => jsonResponse(401, { error: { code: "unauthorized", message: "no" } }));
    const api = createApiClient({ fetch: fetchFn as unknown as typeof fetch, onUnauthorized });

    await api.POST("/auth/login", { body: { email: "a", password: "b" } });
    expect(onUnauthorized).not.toHaveBeenCalled();

    await api.GET("/auth/me");
    expect(onUnauthorized).toHaveBeenCalledTimes(1);

    await api.GET("/keys");
    expect(onUnauthorized).toHaveBeenCalledTimes(2);
  });

  it("does not call onUnauthorized for other errors", async () => {
    const onUnauthorized = vi.fn();
    const fetchFn = vi.fn(async () => jsonResponse(403, { error: { code: "forbidden", message: "no" } }));
    const api = createApiClient({ fetch: fetchFn as unknown as typeof fetch, onUnauthorized });
    await api.GET("/keys");
    expect(onUnauthorized).not.toHaveBeenCalled();
  });
});
