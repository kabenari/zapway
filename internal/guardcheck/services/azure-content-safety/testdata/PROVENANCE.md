# azure-content-safety fixtures

All of suite.json and the *.golden requests are **hand-written**: written from
https://learn.microsoft.com/azure/ai-services/content-safety/quickstart-text,
https://learn.microsoft.com/azure/ai-services/content-safety/quickstart-jailbreak and the limits in
https://learn.microsoft.com/azure/ai-services/content-safety/overview, not recorded, never tried live.
Credentials and text are made up. Regenerate goldens with `go test -update` and read the diff.
