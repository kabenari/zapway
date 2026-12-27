package security

import (
	"crypto/sha256"
	_ "embed" // the npm component list
	"encoding/hex"
	"encoding/json"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
)

// Ecosystems, as OSV names them.
const (
	ecoGo  = "Go"
	ecoNPM = "npm"
)

// gatewayModule is the gateway's own component name.
const gatewayModule = "github.com/zapway/zapway"

// Component is one part of the gateway, matched against advisories.
type Component struct{ Ecosystem, Name, Version string }

// npmList is the UI's runtime dependency closure, written by `make notices`.
//
//go:embed npm_components.json
var npmList []byte

// Components lists what this binary is made of: the Go standard library and
// modules linked in, the UI's npm packages and, for a release, the gateway
// itself at version.
func Components(version string) []Component {
	info, _ := debug.ReadBuildInfo()
	return components(info, version, npmList)
}

func components(info *debug.BuildInfo, version string, npm []byte) []Component {
	var out []Component
	add := func(eco, name, v string) {
		if _, ok := canonical(v); ok {
			out = append(out, Component{eco, name, strings.TrimPrefix(v, "v")})
		}
	}
	if info != nil {
		add(ecoGo, "stdlib", stdlibVersion(info.GoVersion))
		for _, m := range info.Deps {
			if m.Replace != nil {
				m = m.Replace
			}
			add(ecoGo, m.Path, m.Version)
		}
	}
	add(ecoGo, gatewayModule, version)
	var list []struct{ Name, Version string }
	// The file is generated and tested; it cannot be malformed in a release.
	_ = json.Unmarshal(npm, &list)
	for _, p := range list {
		add(ecoNPM, p.Name, p.Version)
	}
	return out
}

var goVersion = regexp.MustCompile(`^go(\d+\.\d+)(\.\d+)?(?:(rc|beta)(\d+))?`)

// stdlibVersion turns "go1.27rc1" into "1.27.0-rc.1".
func stdlibVersion(v string) string {
	m := goVersion.FindStringSubmatch(v)
	if m == nil {
		return ""
	}
	out := m[1] + m[2]
	if m[2] == "" {
		out += ".0"
	}
	if m[3] != "" {
		out += "-" + m[3] + "." + m[4]
	}
	return out
}

// namesHash identifies the set of component names, so that a new dependency
// triggers a download at once.
func namesHash(cs []Component) string {
	names := make([]string, len(cs))
	for i, c := range cs {
		names[i] = c.Ecosystem + " " + c.Name
	}
	slices.Sort(names)
	sum := sha256.Sum256([]byte(strings.Join(slices.Compact(names), "\n")))
	return hex.EncodeToString(sum[:])
}
