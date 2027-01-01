# openai-moderation fixtures

All of suite.json and the *.golden requests are **hand-written**: written from
https://platform.openai.com/docs/api-reference/moderations and
https://platform.openai.com/docs/guides/moderation, not recorded, never tried live.
Credentials and text are made up. Regenerate goldens with `go test -update` and read the diff.
