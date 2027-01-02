# Outside attack test before a release

The built-in self-test (Security page, or `gwctl selftest`) only reads settings,
calls the gateway's own handlers without credentials and sends a few fixed
sample prompts. It never tries to break in. Before a release, have someone
attack a **throwaway copy** as an outsider would. zapway ships no attack tool;
use the ones you already trust.

## Rules

- Only a copy you run for this, on a machine or network you own. Never
  production, and never a system that belongs to someone else.
- Fake data only: a new database, a new `GW_MASTER_KEY`, made-up users.
- Fake provider keys. Point providers at a stand-in server of your own, or use
  a provider key with a hard spend limit that you delete afterwards.
- Write down the commit you tested and what was tried.

## Set up the copy

1. Start the gateway with an empty database and `GW_MODEL_WATCH=off`.
2. Create an admin, a member, a viewer, two teams, and keys with and without
   limits, allowed addresses and guardrails.
3. Put it behind the same kind of proxy and TLS setup you recommend to users.
4. Run the self-test and fix what it reports.

## What to try

| Area | Try |
|---|---|
| Sign-in | Password and code guessing, reuse of a code or reset link, session use after sign-out or password change |
| Roles | Every admin API call as member and viewer; another user's key, logs, dataset |
| Keys | No key, revoked, expired, paused, wrong source address, forged `X-Forwarded-For` |
| Limits | Parallel requests past a budget or rate limit; very large and very slow requests |
| Outbound calls | Provider, webhook, guardrail and MCP addresses aimed at private, metadata and redirecting hosts |
| Input | Malformed JSON, huge headers, odd encodings, script in names shown by the UI |
| Secrets | Provider keys and second-factor secrets in responses, logs, metrics, exports and error text |
| Guardrails | Reworded, translated, split and encoded versions of blocked content, also in streams and tool results |

## Afterwards

File each finding privately (see `SECURITY.md`), fix it with a test, then delete
the copy, its database and any provider key used.
