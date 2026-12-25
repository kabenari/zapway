# Security policy

## Reporting a vulnerability

Do **not** open a public issue. Use GitHub private vulnerability reporting on
this repository, or email **[TODO(maintainer): SECURITY CONTACT]**.

Include affected version, configuration, reproduction steps and impact.
We acknowledge within 3 business days and aim to ship a fix or mitigation
within 30 days for high-severity issues. We credit reporters unless asked not to.

## Supported versions

Until 1.0, only the latest minor release receives security fixes.

## Scope

In scope: the gateway binary, admin UI, and the official Docker image.
Especially: key and credential handling, auth bypass between data and admin
planes, budget or rate-limit bypass, SSRF via provider or passthrough routes,
and any way to make the gateway persist or leak request bodies against policy.

Out of scope: vulnerabilities in upstream LLM providers, and issues that need
an already-compromised admin account.
