# Plans

One file per work item: `WI-NNN.md`, written from [TEMPLATE.md](TEMPLATE.md).
Only this file and the template are public. The spec, the work items and the
per-item plans are kept by the maintainers, so the agent scripts below do not run
in a public clone.
The top half (Goal → Spec deviations) is written in the **plan** phase; the
bottom half (Execution log → Result) is filled in the **execute** phase.

## The agent loop

Each work item goes through two headless Claude Code runs, both on
`claude-sonnet-5-5` by default:

```
scripts/agent/run-item.sh <id>
  1. checks every item in `needs` is done (override: --force)
  2. PLAN    read-only agent → docs/plans/WI-NNN.md
  3. pause for review (skip: --yes)
  4. EXECUTE agent implements the plan on branch wi/NNN-<slug>, fills the log
  5. GATE    make check (build, vet, lint, tests)
  6. status  → done | blocked in docs/work-items.json
```

Useful flags:

| Flag | Effect |
|---|---|
| `--plan-only` | Stop after writing the plan |
| `--exec-only` | Skip planning; execute an existing plan |
| `--yes` | Don't pause between plan and execute |
| `--force` | Ignore unmet dependencies |
| `--commit` | Commit on the item branch when the gate passes |

Environment: `AGENT_MODEL` (default `claude-sonnet-5-5`), `AGENT_BUDGET_USD`
(per phase, default 5), `AGENT_EFFORT` (default `high`).

Run a whole milestone in order: `scripts/agent/run-milestone.sh M0`. It stops at
the first blocked item.

Raw transcripts land in `.agent-runs/` (gitignored).

## Reviewing

Read the plan before execution: the Design, Files and Spec deviations sections
are where mistakes are cheapest to catch. After execution, review the diff, the
Execution log and the gate output like any other PR.
