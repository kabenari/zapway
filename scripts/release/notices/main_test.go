package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const mit = "Copyright (c) someone\n\nPermission is hereby granted, free of charge, to any person.\n"

func dir(t *testing.T, files map[string]string) string {
	t.Helper()
	d := t.TempDir()
	for name, body := range files {
		p := filepath.Join(d, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestRenderFails(t *testing.T) {
	for name, tt := range map[string]struct {
		c    component
		want string
	}{
		"missing text":        {component{Name: "a", Dir: dir(t, map[string]string{"README": "x"})}, "no licence text"},
		"notice only":         {component{Name: "a", Licence: "MIT", Dir: dir(t, map[string]string{"NOTICE": "x"})}, "no licence text"},
		"disallowed declared": {component{Name: "a", Licence: "MPL-2.0", Dir: dir(t, map[string]string{"LICENSE": mit})}, "allowlist"},
		"disallowed text":     {component{Name: "a", Dir: dir(t, map[string]string{"LICENSE": "GNU GENERAL PUBLIC LICENSE"})}, "allowlist"},
		"unknown text":        {component{Name: "a", Dir: dir(t, map[string]string{"LICENSE": "do not copy"})}, "allowlist"},
		"not installed":       {component{Name: "a", Dir: filepath.Join(t.TempDir(), "gone")}, "installed"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := render([]component{tt.c}, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestRenderIsStableAndGroups(t *testing.T) {
	d := dir(t, map[string]string{"LICENSE": strings.ReplaceAll(mit, "\n", "\r\n"), "NOTICE.txt": "keep me"})
	comps := []component{{Name: "b", Version: "1", Dir: d}, {Name: "a", Version: "2", Dir: d}}
	first, err := render(slices.Clone(comps), nil)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(comps)
	second, err := render(comps, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Error("output depends on the input order")
	}
	s := string(first)
	if strings.Count(s, "Permission is hereby granted") != 1 || !strings.Contains(s, "a 2\nb 1\n") {
		t.Errorf("identical texts are not grouped:\n%s", s)
	}
	if !strings.Contains(s, "keep me") || strings.Contains(s, "\r") {
		t.Errorf("want the NOTICE text and no carriage returns:\n%s", s)
	}
}

func TestNPMClosure(t *testing.T) {
	d := dir(t, map[string]string{"package-lock.json": `{"packages":{
		"":{"dependencies":{"app":"1","@tailwindcss/vite":"1"}},
		"node_modules/@tailwindcss/vite":{"version":"1","dependencies":{"tool":"1"}},
		"node_modules/tool":{"version":"1"},
		"node_modules/app":{"version":"1","dependencies":{"dep":"2"},"peerDependencies":{"peer":"1","maybe":"1"},
			"peerDependenciesMeta":{"maybe":{"optional":true}}},
		"node_modules/app/node_modules/dep":{"version":"2"},
		"node_modules/dep":{"version":"1"},
		"node_modules/peer":{"version":"1"},
		"node_modules/maybe":{"version":"1"}}}`})
	comps, err := npmComponents(d)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range comps {
		got = append(got, c.id())
	}
	slices.Sort(got)
	if want := []string{"app 1", "dep 2", "peer 1"}; !slices.Equal(got, want) {
		t.Errorf("closure = %v, want %v", got, want)
	}
}
