package deploy

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// read returns a file of this package's directory (the deploy/ folder) or of
// the repository root when the name starts with "../".
func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name) //nolint:gosec // fixed repo paths named by the tests
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

// dockerfileLines returns the Dockerfile's instructions with comments and
// blank lines removed and backslash continuations joined.
func dockerfileLines(t *testing.T) []string {
	t.Helper()
	var out []string
	var cur strings.Builder
	sc := bufio.NewScanner(strings.NewReader(read(t, "Dockerfile")))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if cur.Len() == 0 && (line == "" || strings.HasPrefix(line, "#")) {
			continue
		}
		if joined, ok := strings.CutSuffix(line, "\\"); ok {
			cur.WriteString(strings.TrimSpace(joined) + " ")
			continue
		}
		cur.WriteString(line)
		out = append(out, cur.String())
		cur.Reset()
	}
	return out
}

func TestDockerfileInvariants(t *testing.T) {
	lines := dockerfileLines(t)
	text := strings.Join(lines, "\n")

	var froms, args, envs []string
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "FROM "):
			froms = append(froms, l)
		case strings.HasPrefix(l, "ARG "):
			args = append(args, l)
		case strings.HasPrefix(l, "ENV "):
			envs = append(envs, l)
		}
	}

	t.Run("final stage is distroless nonroot", func(t *testing.T) {
		if len(froms) != 3 {
			t.Fatalf("got %d FROM lines, want 3 (ui, build, runtime): %v", len(froms), froms)
		}
		if got := froms[len(froms)-1]; got != "FROM ${RUNTIME_IMAGE}" {
			t.Errorf("final FROM = %q, want the RUNTIME_IMAGE argument", got)
		}
		if !strings.Contains(text, "ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot") {
			t.Error("RUNTIME_IMAGE does not default to gcr.io/distroless/static-debian12:nonroot")
		}
	})
	t.Run("build stage copies configs before go build", func(t *testing.T) {
		// cmd/gateway imports the configs package (the embedded catalogue); a
		// missing COPY would fail only in `make docker-build`, not in make check.
		copyAt, buildAt := slices.Index(lines, "COPY configs/ configs/"), -1
		for i, l := range lines {
			if strings.HasPrefix(l, "RUN go build") {
				buildAt = i
				break
			}
		}
		if copyAt < 0 || buildAt < 0 || copyAt > buildAt {
			t.Errorf("want COPY configs/ configs/ before RUN go build, got copy at %d and build at %d", copyAt, buildAt)
		}
	})
	t.Run("runtime settings", func(t *testing.T) {
		for _, want := range []string{
			"USER 65532:65532",
			`ENTRYPOINT ["/gateway"]`,
			"ENV GW_DB_PATH=/data/zapway.db",
			// The binary defaults to loopback; a published port needs all interfaces.
			"GW_ADMIN_ADDR=:8081",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("Dockerfile lacks %q", want)
			}
		}
		if !regexp.MustCompile(`(?m)^HEALTHCHECK .*CMD \["/gateway", "-healthcheck"\]$`).MatchString(text) {
			t.Error(`HEALTHCHECK does not run ["/gateway", "-healthcheck"]`)
		}
		if regexp.MustCompile(`(?m)^CMD `).MatchString(text) {
			t.Error("Dockerfile has a CMD: flags must append to the ENTRYPOINT")
		}
	})
	t.Run("no secret ENV or ARG", func(t *testing.T) {
		secret := regexp.MustCompile(`(?i)KEY|PASSWORD|SECRET|TOKEN`)
		for _, l := range append(slices.Clone(args), envs...) {
			// Look at the names only: a value such as a path may contain "key".
			for pair := range strings.FieldsSeq(strings.TrimPrefix(strings.TrimPrefix(l, "ARG "), "ENV ")) {
				name, _, _ := strings.Cut(pair, "=")
				if secret.MatchString(name) {
					t.Errorf("%q declares a secret-looking name %q", l, name)
				}
			}
		}
	})
	t.Run("no remote ADD, pipe-to-shell or latest", func(t *testing.T) {
		if regexp.MustCompile(`(?m)^ADD\s+\S*://`).MatchString(text) {
			t.Error("ADD of a URL")
		}
		if regexp.MustCompile(`(curl|wget)[^\n]*\|\s*(ba)?sh`).MatchString(text) {
			t.Error("curl | sh")
		}
		for _, l := range append(slices.Clone(froms), args...) {
			if strings.Contains(l, "_IMAGE=") || strings.HasPrefix(l, "FROM ") {
				if strings.Contains(l, ":latest") {
					t.Errorf("%q uses the latest tag", l)
				}
			}
		}
		for _, l := range args {
			if name, _, ok := strings.Cut(strings.TrimPrefix(l, "ARG "), "="); ok && strings.HasSuffix(name, "_IMAGE") {
				if !strings.Contains(strings.TrimPrefix(l, "ARG "+name+"="), ":") {
					t.Errorf("%q has no tag", l)
				}
			}
		}
	})
	t.Run("base images are pinned by digest", func(t *testing.T) {
		pinned := regexp.MustCompile(`^ARG [A-Z]+_IMAGE=[^@]+:[^@]+@sha256:[0-9a-f]{64}$`)
		var n int
		for _, l := range args {
			if name, _, ok := strings.Cut(strings.TrimPrefix(l, "ARG "), "="); ok && strings.HasSuffix(name, "_IMAGE") {
				n++
				if !pinned.MatchString(l) {
					t.Errorf("%q is not name:tag@sha256:digest", l)
				}
			}
		}
		if n != 3 {
			t.Errorf("got %d image arguments, want 3", n)
		}
	})
	t.Run("licences travel with the binary", func(t *testing.T) {
		if !slices.Contains(lines, "COPY LICENSE THIRD_PARTY_NOTICES /licenses/") {
			t.Error("the image does not copy LICENSE and THIRD_PARTY_NOTICES")
		}
	})
	t.Run("UI is built before the Go build and copied into it", func(t *testing.T) {
		makeUI := strings.Index(text, "make ui")
		goBuild := strings.Index(text, "go build")
		if makeUI < 0 || goBuild < 0 || makeUI > goBuild {
			t.Fatalf("want `make ui` (at %d) before `go build` (at %d)", makeUI, goBuild)
		}
		if !strings.Contains(text, "COPY --from=ui /src/internal/admin/dist/ internal/admin/dist/") {
			t.Error("the Go stage does not copy internal/admin/dist from the ui stage")
		}
		if !strings.Contains(text, "CGO_ENABLED=0") {
			t.Error("the binary is not built with CGO_ENABLED=0")
		}
	})
}

func TestDockerignoreAllowlist(t *testing.T) {
	var rules []string
	for l := range strings.SplitSeq(read(t, "../.dockerignore"), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			rules = append(rules, l)
		}
	}
	if len(rules) == 0 || rules[0] != "*" {
		t.Fatalf("first rule = %v, want *", rules)
	}
	has := func(r string) bool { return slices.Contains(rules, r) }
	for _, r := range []string{"**/.env", "**/*.db", "!go.mod", "!go.sum", "!cmd/", "!internal/", "!pkg/", "!providers/", "!configs/", "!ee/", "!ui/", "!Makefile", "!LICENSE", "!THIRD_PARTY_NOTICES"} {
		if !has(r) {
			t.Errorf(".dockerignore lacks %q", r)
		}
	}
	for _, r := range rules {
		if strings.HasPrefix(r, "!docs") || strings.HasPrefix(r, "!.git") || strings.HasPrefix(r, "!deploy") {
			t.Errorf(".dockerignore re-includes %q", r)
		}
	}
	// The built UI is never taken from the host: only .gitkeep may be re-included,
	// and it must come after the rule that excludes the rest.
	exclude, keep := slices.Index(rules, "internal/admin/dist/*"), slices.Index(rules, "!internal/admin/dist/.gitkeep")
	if exclude < 0 || keep < exclude {
		t.Errorf("want internal/admin/dist/* excluded and then !internal/admin/dist/.gitkeep re-included, got %v", rules)
	}
}

// composeFile is the part of docker-compose.yml the invariants look at.
type composeFile struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
	Volumes  map[string]any            `yaml:"volumes"`
}

type composeService struct {
	Image       string            `yaml:"image"`
	Environment map[string]string `yaml:"environment"`
	Ports       []string          `yaml:"ports"`
	Volumes     []string          `yaml:"volumes"`
	ReadOnly    bool              `yaml:"read_only"`
	CapDrop     []string          `yaml:"cap_drop"`
	SecurityOpt []string          `yaml:"security_opt"`
	StopGrace   string            `yaml:"stop_grace_period"`
	DependsOn   any               `yaml:"depends_on"`
	Healthcheck *struct {
		Test        []string `yaml:"test"`
		StartPeriod string   `yaml:"start_period"`
	} `yaml:"healthcheck"`
}

func loadCompose(t *testing.T) composeFile {
	t.Helper()
	var c composeFile
	if err := yaml.Unmarshal([]byte(read(t, "docker-compose.yml")), &c); err != nil {
		t.Fatalf("parse docker-compose.yml: %v", err)
	}
	return c
}

func TestComposeServices(t *testing.T) {
	c := loadCompose(t)
	var names []string
	for n := range c.Services {
		names = append(names, n)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"gateway", "ollama"}) {
		t.Errorf("services = %v, want exactly [gateway ollama]", names)
	}
	if c.Name != "zapway" {
		t.Errorf("project name = %q, want zapway", c.Name)
	}
}

func TestComposeNoLiteralSecrets(t *testing.T) {
	c := loadCompose(t)
	secret := regexp.MustCompile(`KEY|PASSWORD|SECRET|TOKEN`)
	required := regexp.MustCompile(`^\$\{[A-Z_]+:\?`)
	for svc, s := range c.Services {
		for name, v := range s.Environment {
			// An optional secret may default to empty: that commits no value.
			if secret.MatchString(name) && !required.MatchString(v) && v != "${"+name+":-}" {
				t.Errorf("%s: %s = %q: a secret must be a required ${VAR:?msg} with no default", svc, name, v)
			}
		}
	}
	gw := c.Services["gateway"].Environment
	for _, name := range []string{"GW_MASTER_KEY", "GW_ADMIN_PASSWORD"} {
		if _, ok := gw[name]; !ok {
			t.Errorf("gateway does not pass %s", name)
		}
	}
}

func TestComposePortsAreLoopbackByDefault(t *testing.T) {
	c := loadCompose(t)
	gw := c.Services["gateway"]
	if len(gw.Ports) != 2 {
		t.Fatalf("gateway ports = %v, want the data and admin ports", gw.Ports)
	}
	for _, p := range gw.Ports {
		if !strings.HasPrefix(p, "${ZW_PUBLISH_HOST:-127.0.0.1}:") {
			t.Errorf("port %q is not bound to ZW_PUBLISH_HOST defaulting to 127.0.0.1", p)
		}
	}
	if got := c.Services["ollama"].Ports; len(got) != 0 {
		t.Errorf("ollama publishes %v: it has no authentication and must stay internal", got)
	}
}

func TestComposeGatewayHardening(t *testing.T) {
	gw := loadCompose(t).Services["gateway"]
	if !gw.ReadOnly {
		t.Error("gateway root filesystem is not read_only")
	}
	if !slices.Contains(gw.CapDrop, "ALL") {
		t.Errorf("cap_drop = %v, want ALL", gw.CapDrop)
	}
	if !slices.Contains(gw.SecurityOpt, "no-new-privileges:true") {
		t.Errorf("security_opt = %v, want no-new-privileges:true", gw.SecurityOpt)
	}
	d, err := time.ParseDuration(gw.StopGrace)
	if err != nil || d <= 30*time.Second {
		t.Errorf("stop_grace_period = %q (%v), want more than the gateway's 30s shutdown deadline", gw.StopGrace, err)
	}
}

func TestComposeVolumes(t *testing.T) {
	c := loadCompose(t)
	for _, tt := range []struct{ svc, mount string }{
		{"gateway", "gateway-data:/data"},
		{"ollama", "ollama-models:/root/.ollama"},
	} {
		if !slices.Contains(c.Services[tt.svc].Volumes, tt.mount) {
			t.Errorf("%s volumes = %v, want %q", tt.svc, c.Services[tt.svc].Volumes, tt.mount)
		}
		name, _, _ := strings.Cut(tt.mount, ":")
		if _, ok := c.Volumes[name]; !ok {
			t.Errorf("volume %q is not declared at the top level", name)
		}
	}
}

func TestComposeGatewayIndependentOfOllama(t *testing.T) {
	if d := loadCompose(t).Services["gateway"].DependsOn; d != nil {
		t.Errorf("gateway depends_on = %v: readiness must not hinge on an upstream", d)
	}
}

func TestComposeOllamaHealthcheckWaitsForModel(t *testing.T) {
	hc := loadCompose(t).Services["ollama"].Healthcheck
	if hc == nil {
		t.Fatal("ollama has no healthcheck")
	}
	test := strings.Join(hc.Test, " ")
	if !strings.Contains(test, "ollama list") || !strings.Contains(test, "ZW_OLLAMA_MODEL") {
		t.Errorf("healthcheck %q must check that ZW_OLLAMA_MODEL is listed", test)
	}
	d, err := time.ParseDuration(hc.StartPeriod)
	if err != nil || d < 600*time.Second {
		t.Errorf("start_period = %q (%v), want at least 600s for the first model download", hc.StartPeriod, err)
	}
}

func TestComposeImagesArePinned(t *testing.T) {
	img := loadCompose(t).Services["ollama"].Image
	_, tag, ok := strings.Cut(img, ":")
	if !ok || tag == "" || tag == "latest" {
		t.Errorf("ollama image %q must have an explicit tag other than latest", img)
	}
}

func TestEnvExampleHasNoSecrets(t *testing.T) {
	env := read(t, ".env.example")
	vars := map[string]string{}
	for l := range strings.SplitSeq(env, "\n") {
		if l = strings.TrimSpace(l); l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, _ := strings.Cut(l, "=")
		vars[k] = v
	}
	for _, k := range []string{"GW_MASTER_KEY", "GW_ADMIN_PASSWORD"} {
		if v, ok := vars[k]; !ok || v != "" {
			t.Errorf(".env.example: %s = %q, want present and empty", k, v)
		}
	}
	// Every ${VAR...} the compose file references must be documented.
	for _, m := range regexp.MustCompile(`\$\{([A-Z_]+)[:}-]`).FindAllStringSubmatch(read(t, "docker-compose.yml"), -1) {
		if _, ok := vars[m[1]]; !ok {
			t.Errorf("docker-compose.yml references %s, which .env.example does not document", m[1])
		}
	}
}

func TestScriptsAreSafe(t *testing.T) {
	scripts, err := filepath.Glob("*.sh")
	if err != nil {
		t.Fatal(err)
	}
	scripts = append(scripts, "ollama/entrypoint.sh")
	if len(scripts) < 4 {
		t.Fatalf("found only %v", scripts)
	}
	shebang := regexp.MustCompile(`\A#!(/usr/bin/env bash|/bin/bash)\n`)
	flags := regexp.MustCompile(`(?m)^set -(euo|uo) pipefail$`)
	sourcesEnv := regexp.MustCompile(`(?m)^\s*(\.|source)\s+\S*\.env\b`)
	passwordOnCmdline := regexp.MustCompile(`(-d|--data|--data-binary|--data-raw)\s+["'][^\n]*PASSWORD`)
	for _, s := range scripts {
		body := read(t, s)
		if !shebang.MatchString(body) {
			t.Errorf("%s: want a bash shebang on line 1", s)
		}
		if !flags.MatchString(body) {
			t.Errorf("%s: want `set -euo pipefail` or `set -uo pipefail`", s)
		}
		if sourcesEnv.MatchString(body) {
			t.Errorf("%s: sources an .env file; parse it with grep instead", s)
		}
		if passwordOnCmdline.MatchString(body) {
			t.Errorf("%s: puts a password on a curl command line", s)
		}
	}
	if !strings.Contains(read(t, "init-env.sh"), "umask 077") {
		t.Error("init-env.sh does not set umask 077")
	}
}

// ignoredDocs matches a path under docs/ that .gitignore keeps out of the
// public repository. The patterns name files, so prose such as "docs/spec" in a
// repo map does not count.
var ignoredDocs = regexp.MustCompile(`docs/(spec/|work-items|plans/WI-\d)`)

// A public clone has no spec, work items or plans, so a public file must not
// link to them.
func TestPublicFilesDoNotLinkToPrivateDocs(t *testing.T) {
	link := regexp.MustCompile(`\]\(([^)\s]+)\)`)
	files := []string{"../ee/LICENSE", "../docs/plans/README.md", "../docs/plans/TEMPLATE.md"}
	for _, pattern := range []string{"../*.md", "../docs/guidelines/*.md", "../.github/*.md", "../.github/*/*.md", "../providers/*/testdata/*.md", "../scripts/*/README.md"} {
		m, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	for _, f := range files {
		body := read(t, f)
		for _, m := range link.FindAllStringSubmatch(body, -1) {
			if ignoredDocs.MatchString(m[1]) {
				t.Errorf("%s links to %s, which is not in the public repository", f, m[1])
			}
		}
		if f == "../ee/LICENSE" && ignoredDocs.MatchString(body) {
			t.Errorf("%s names a private document", f)
		}
	}
}

func TestWorkflowActionsArePinned(t *testing.T) {
	files, err := filepath.Glob("../.github/workflows/*.y*ml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}
	// A workflow of this repository ("./...") runs at the same commit.
	pinned := regexp.MustCompile(`^(\./.+|[\w.-]+/[\w./-]+@[0-9a-f]{40})$`)
	for _, f := range files {
		var w workflow
		if err := yaml.Unmarshal([]byte(read(t, f)), &w); err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		for name, job := range w.Jobs {
			uses := []string{job.Uses}
			for _, s := range job.Steps {
				uses = append(uses, s.Uses)
			}
			for _, u := range uses {
				if u != "" && !pinned.MatchString(u) {
					t.Errorf("%s job %s: %q is not pinned by commit SHA", f, name, u)
				}
			}
		}
	}
}

// workflow is the part of release.yml the invariants look at.
type workflow struct {
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		Permissions map[string]string `yaml:"permissions"`
		Needs       any               `yaml:"needs"`
		Uses        string            `yaml:"uses"`
		Steps       []struct {
			Uses string `yaml:"uses"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func TestReleaseWorkflow(t *testing.T) {
	var w workflow
	if err := yaml.Unmarshal([]byte(read(t, "../.github/workflows/release.yml")), &w); err != nil {
		t.Fatalf("parse release.yml: %v", err)
	}
	if len(w.Permissions) != 1 || w.Permissions["contents"] != "read" {
		t.Errorf("workflow permissions = %v, want only contents: read", w.Permissions)
	}
	writers := map[string][]string{}
	pinned := regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40}$`)
	for name, job := range w.Jobs {
		for scope, level := range job.Permissions {
			if level == "write" {
				writers[scope] = append(writers[scope], name)
			}
		}
		for _, s := range job.Steps {
			if s.Uses != "" && !pinned.MatchString(s.Uses) {
				t.Errorf("job %s: %q is not pinned by commit SHA", name, s.Uses)
			}
		}
	}
	for scope, want := range map[string][]string{
		"packages": {"image", "manifest"},
		"id-token": {"binaries", "manifest"},
		"contents": {"release"},
	} {
		slices.Sort(writers[scope])
		if !slices.Equal(writers[scope], want) {
			t.Errorf("%s: write is granted to %v, want %v", scope, writers[scope], want)
		}
	}
	if len(writers) != 3 {
		t.Errorf("write permissions = %v, want only packages, id-token and contents", writers)
	}
	if w.Jobs["ci"].Uses != "./.github/workflows/ci.yml" || w.Jobs["image"].Needs != "ci" || w.Jobs["binaries"].Needs != "ci" {
		t.Error("publishing jobs must wait for the whole CI workflow")
	}
}
