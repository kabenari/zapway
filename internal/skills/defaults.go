package skills

// ComparisonTool, listed by a skill, makes the gateway run the benchmark the
// run's input describes before the model is asked to explain it (WI-71).
const ComparisonTool = "model_comparison"

// Defaults are the skills shipped with the gateway, as SKILL.md texts. None
// runs until it is added to the library and attached to a key.
var Defaults = []string{
	`---
name: model-comparison
description: Compares models on a dataset with a benchmark and explains the report. It changes no model.
allowed-tools: model_comparison
---

You are given the facts of a benchmark the gateway has run. Explain them to the
person who asked, in plain words and at most 200 words.

- Use only the numbers given. Do not add what you believe about these models.
- The verdict given is the only claim about quality. If it is "no clear winner",
  say that no model is shown to be better, and do not prefer one on quality.
- You may compare cost and latency, and say how many samples they rest on.
- Never say that anything was switched or changed. Nothing was.
`,
	`---
name: weekly-cost-review
description: Reviews the last week's spend and points out where it grew.
allowed-tools: usage_summary models_and_prices key_limits
---

Review what was spent.

1. Call usage_summary for the last 7 days grouped by model, and again by day.
2. Call usage_summary for the last 14 days grouped by day, to compare the weeks.
3. Call models_and_prices and key_limits only if they help explain a change.

Answer in at most 200 words: total spend, the change from the week before, the
three costliest models, and at most three things worth looking at. Give numbers
from the tools only. Do not claim a cheaper model would be as good: that needs a
model comparison.
`,
	`---
name: error-summary
description: Summarises what has been failing and what to check first.
allowed-tools: usage_summary recent_errors
---

Summarise recent errors.

1. Call recent_errors for the last 7 days.
2. Call usage_summary for the same days grouped by status.

Answer in at most 200 words: how many requests failed and what share that is,
the most common failures with their models, and what to check first. If nothing
failed, say so. Give numbers from the tools only.
`,
}
