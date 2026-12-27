// Command notices writes THIRD_PARTY_NOTICES: the licence and NOTICE texts of
// every third-party component that ships in a release, which is the Go standard
// library, the Go modules linked into cmd/gateway on any release platform, and
// the npm packages bundled into the admin UI.
//
// Run it from the repository root, with ui/node_modules installed:
//
//	go run ./scripts/release/notices          # write the file
//	go run ./scripts/release/notices -check   # fail if it is stale
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const outFile = "THIRD_PARTY_NOTICES"

// platforms are the release targets; keep in step with scripts/release/build.sh.
var platforms = []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"}

// buildOnly are entries of ui/package.json "dependencies" that run at build
// time and put none of their code in the bundle.
var buildOnly = map[string]bool{"@tailwindcss/vite": true}

// noLicenceFile lists packages reviewed as publishing no licence text. Each one
// is named in the output with what its package.json declares; no text is
// written on the author's behalf. An entry is tied to one version so that an
// upgrade is reviewed again.
var noLicenceFile = map[string]string{
	"react-remove-scroll-bar@2.3.8": "The published package contains no licence file. Its package.json declares the MIT licence.",
}

// allowed are the licences a shipped component may carry.
var allowed = map[string]bool{
	"0BSD": true, "Apache-2.0": true, "BSD": true, "BSD-2-Clause": true,
	"BSD-3-Clause": true, "ISC": true, "MIT": true, "Unlicense": true,
}

var licenceFile = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice|patents)`)

// component is one shipped dependency.
type component struct {
	Name, Version string
	Dir           string // where its licence files are
	Licence       string // declared (npm); empty means classify the text (Go)
}

func (c component) id() string { return strings.TrimSpace(c.Name + " " + c.Version) }

func main() {
	check := flag.Bool("check", false, "compare with the committed file instead of writing it")
	flag.Parse()
	if err := run(*check); err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func run(check bool) error {
	goComps, err := goComponents()
	if err != nil {
		return err
	}
	npmComps, err := npmComponents("ui")
	if err != nil {
		return err
	}
	out, err := render(goComps, npmComps)
	if err != nil {
		return err
	}
	list, err := npmList(npmComps)
	if err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		body []byte
	}{{outFile, out}, {npmListFile, list}} {
		if !check {
			if err := os.WriteFile(f.name, f.body, 0o644); err != nil { //nolint:gosec // a public text file
				return err
			}
			continue
		}
		have, err := os.ReadFile(f.name)
		if err != nil {
			return err
		}
		if !bytes.Equal(have, f.body) {
			return errors.New(f.name + " is stale: run `make notices` and commit the result")
		}
	}
	return nil
}

// npmListFile is embedded in the gateway, which matches it against
// vulnerability advisories.
const npmListFile = "internal/security/npm_components.json"

// npmList is the name and version of every npm component, sorted.
func npmList(comps []component) ([]byte, error) {
	type entry struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	list := make([]entry, len(comps))
	for i, c := range comps {
		list[i] = entry{c.Name, c.Version}
	}
	slices.SortFunc(list, func(a, b entry) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version))
	})
	b, err := json.MarshalIndent(slices.Compact(list), "", "  ")
	return append(b, '\n'), err
}

func goOutput(env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(context.Background(), "go", args...) //nolint:gosec // fixed arguments
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}

// goComponents returns the standard library and the union, over the release
// platforms, of the modules that provide a package linked into the gateway.
func goComponents() ([]component, error) {
	root, err := goOutput(nil, "env", "GOROOT")
	if err != nil {
		return nil, err
	}
	comps := []component{{Name: "Go standard library", Dir: strings.TrimSpace(root)}}
	seen := map[string]bool{}
	for _, p := range platforms {
		goos, goarch, _ := strings.Cut(p, "/")
		out, err := goOutput([]string{"GOOS=" + goos, "GOARCH=" + goarch, "CGO_ENABLED=0"},
			"list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}", "./cmd/gateway")
		if err != nil {
			return nil, err
		}
		for line := range strings.SplitSeq(out, "\n") {
			f := strings.Split(line, "\t")
			if len(f) != 3 || seen[f[0]] {
				continue
			}
			seen[f[0]] = true
			comps = append(comps, component{Name: f[0], Version: f[1], Dir: f[2]})
		}
	}
	return comps, nil
}

type lockPackage struct {
	Version      string            `json:"version"`
	License      string            `json:"license"`
	Dependencies map[string]string `json:"dependencies"`
	Peers        map[string]string `json:"peerDependencies"`
	PeersMeta    map[string]struct {
		Optional bool `json:"optional"`
	} `json:"peerDependenciesMeta"`
}

// npmComponents returns the runtime dependency closure of the UI. It follows
// the lockfile from the "dependencies" of package.json, skips build-only roots
// and optional (platform-specific) packages, and so gives the same answer on
// every machine.
func npmComponents(uiDir string) ([]component, error) {
	var lock struct {
		Packages map[string]lockPackage `json:"packages"`
	}
	b, err := os.ReadFile(filepath.Join(uiDir, "package-lock.json")) //nolint:gosec // fixed repo path
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &lock); err != nil {
		return nil, fmt.Errorf("package-lock.json: %w", err)
	}
	type edge struct{ from, name string }
	var queue []edge
	for name := range lock.Packages[""].Dependencies {
		if !buildOnly[name] {
			queue = append(queue, edge{"", name})
		}
	}
	seen := map[string]bool{}
	var comps []component
	for len(queue) > 0 {
		e := queue[0]
		queue = queue[1:]
		key, ok := resolve(lock.Packages, e.from, e.name)
		if !ok {
			return nil, fmt.Errorf("package-lock.json: %q needed by %q is not listed", e.name, e.from)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		p := lock.Packages[key]
		comps = append(comps, component{Name: e.name, Version: p.Version, Licence: p.License, Dir: filepath.Join(uiDir, key)})
		for name := range p.Dependencies {
			queue = append(queue, edge{key, name})
		}
		for name := range p.Peers {
			if !p.PeersMeta[name].Optional {
				queue = append(queue, edge{key, name})
			}
		}
	}
	return comps, nil
}

// resolve finds name as Node would when required from the package at key from.
func resolve(pkgs map[string]lockPackage, from, name string) (string, bool) {
	for {
		key := path.Join(from, "node_modules", name)
		if _, ok := pkgs[key]; ok {
			return key, true
		}
		if from == "" {
			return "", false
		}
		if i := strings.LastIndex(from, "/node_modules/"); i >= 0 {
			from = from[:i]
		} else {
			from = ""
		}
	}
}

// classify names the licence of a text, or returns "" when it is not one of the
// recognised ones.
func classify(text string) string {
	t := strings.Join(strings.Fields(text), " ")
	switch {
	case strings.Contains(t, "GNU GENERAL PUBLIC LICENSE"), strings.Contains(t, "GNU AFFERO"), strings.Contains(t, "GNU LESSER"):
		return "GPL-family"
	case strings.Contains(t, "Mozilla Public License"):
		return "MPL"
	case strings.Contains(t, "Apache License") && strings.Contains(t, "Version 2.0"):
		return "Apache-2.0"
	case strings.Contains(t, "Permission is hereby granted, free of charge"):
		return "MIT"
	case strings.Contains(t, "Redistribution and use in source and binary forms"):
		return "BSD"
	case strings.Contains(t, "Permission to use, copy, modify, and/or distribute"):
		return "ISC"
	}
	return ""
}

// texts reads the licence files of c, normalised, in file name order.
func texts(c component) (string, error) {
	entries, err := os.ReadDir(c.Dir)
	if err != nil {
		return "", fmt.Errorf("%s: %w (are dependencies installed?)", c.id(), err)
	}
	var b strings.Builder
	var licences []string
	for _, e := range entries {
		if e.IsDir() || !licenceFile.MatchString(e.Name()) || strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(c.Dir, e.Name()))
		if err != nil {
			return "", err
		}
		lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], " \t")
		}
		text := strings.Trim(strings.Join(lines, "\n"), "\n")
		if l := strings.ToLower(e.Name()); !strings.HasPrefix(l, "notice") && !strings.HasPrefix(l, "patents") {
			licences = append(licences, text)
		}
		fmt.Fprintf(&b, "--- %s ---\n\n%s\n\n", e.Name(), text)
	}
	note, excepted := noLicenceFile[c.Name+"@"+c.Version]
	switch {
	case len(licences) == 0 && !excepted:
		return "", fmt.Errorf("%s: no licence text in %s", c.id(), c.Dir)
	case len(licences) == 0:
		b.WriteString(note + "\n\n")
	}
	declared := c.Licence
	if declared == "" && len(licences) > 0 {
		declared = classify(licences[0])
	}
	if !allowed[declared] {
		return "", fmt.Errorf("%s: licence %q is not on the allowlist", c.id(), declared)
	}
	return b.String(), nil
}

// render writes the file. Components with identical texts share one section.
func render(goComps, npmComps []component) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("THIRD-PARTY NOTICES\n\n" +
		"zapway includes the third-party components listed below, under their own\n" +
		"licences. This file is generated by `make notices`; do not edit it.\n")
	var failures []error
	for _, group := range []struct {
		title string
		comps []component
	}{{"Go", goComps}, {"Admin UI (npm)", npmComps}} {
		slices.SortFunc(group.comps, func(a, c component) int { return strings.Compare(a.id(), c.id()) })
		names := map[string][]string{}
		var order []string
		for _, c := range group.comps {
			t, err := texts(c)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if names[t] == nil {
				order = append(order, t)
			}
			names[t] = append(names[t], c.id())
		}
		for _, t := range order {
			fmt.Fprintf(&b, "\n%s\n%s\n\n%s\n\n%s", strings.Repeat("=", 72), group.title,
				strings.Join(slices.Compact(names[t]), "\n"), t)
		}
	}
	if len(failures) > 0 {
		return nil, errors.Join(failures...)
	}
	return b.Bytes(), nil
}
