# bedrock fixtures

All of suite.json and the *.golden requests are **hand-written**: written from
https://docs.aws.amazon.com/bedrock/latest/APIReference/API_runtime_ApplyGuardrail.html and
https://docs.aws.amazon.com/bedrock/latest/userguide/guardrails-use-independent-api.html, not recorded, never tried live.
Credentials and text are made up. Regenerate goldens with `go test -update` and read the diff.
