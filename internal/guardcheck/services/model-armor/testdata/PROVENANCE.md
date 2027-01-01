# model-armor fixtures

All of suite.json and the *.golden requests are **hand-written**: written from
https://cloud.google.com/security-command-center/docs/sanitize-prompts-responses and
https://cloud.google.com/security-command-center/docs/reference/model-armor/rest/v1/SanitizationResult, not recorded, never tried live.
Credentials and text are made up. Regenerate goldens with `go test -update` and read the diff.
