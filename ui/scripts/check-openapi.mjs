// api:check regenerates the client into a temp file and fails on any diff
// against the committed schema.d.ts or the committed stamp.
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { specHash } from "./stamp-openapi.mjs";

const root = fileURLToPath(new URL("..", import.meta.url));
const dir = mkdtempSync(join(tmpdir(), "zw-api-"));
const tmp = join(dir, "schema.d.ts");
let bad = false;
try {
  execFileSync("npx", ["openapi-typescript", "../internal/admin/openapi.yaml", "--default-non-nullable=false", "-o", tmp], { cwd: root, stdio: "ignore" });
  if (readFileSync(tmp, "utf8") !== readFileSync(join(root, "src/api/schema.d.ts"), "utf8")) {
    console.error("src/api/schema.d.ts is stale: run make ui-api");
    bad = true;
  }
  if (readFileSync(join(root, "src/api/openapi.sha256"), "utf8").trim() !== specHash()) {
    console.error("src/api/openapi.sha256 is stale: run make ui-api");
    bad = true;
  }
} finally {
  rmSync(dir, { recursive: true, force: true });
}
process.exit(bad ? 1 : 0);
