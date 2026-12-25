import { createMemoryHistory } from "@tanstack/react-router";
import { render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createApp } from "@/router";
import { createFakeApi, type FakeApi, type FakeState } from "./fakeApi";

/**
 * renderApp mounts the whole app on a memory history against the fake API.
 * loggedIn starts with a live session so the guard lets the page through.
 */
export async function renderApp(
  path: string,
  opts: { loggedIn?: boolean; state?: Partial<FakeState>; wrapFetch?: (inner: typeof fetch) => typeof fetch } = {},
) {
  const fake: FakeApi = createFakeApi({ session: opts.loggedIn ?? true, ...opts.state });
  const app = createApp({ fetch: opts.wrapFetch ? opts.wrapFetch(fake.fetch) : fake.fetch, history: createMemoryHistory({ initialEntries: [path] }) });
  const user = userEvent.setup();
  const view = render(app.element);
  await app.router.load();
  return { fake, app, user, ...view };
}
