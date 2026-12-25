// Writes the sha256 of internal/admin/openapi.yaml next to the generated client.
// A Go test (TestUIAPIClientIsCurrent) compares it, so `make check` catches an
// OpenAPI change that skipped `make ui-api` without needing Node.
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const spec = fileURLToPath(new URL("../../internal/admin/openapi.yaml", import.meta.url));
const out = fileURLToPath(new URL("../src/api/openapi.sha256", import.meta.url));

export function specHash() {
  return createHash("sha256").update(readFileSync(spec)).digest("hex");
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  writeFileSync(out, specHash() + "\n");
}
