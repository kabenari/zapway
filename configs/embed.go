// Package configs embeds the shipped, read-only configuration data.
package configs

import "embed"

//go:embed pricing.yaml
var files embed.FS

// PricingYAML returns the shipped model catalogue (pricing.yaml).
func PricingYAML() []byte {
	b, err := files.ReadFile("pricing.yaml")
	if err != nil {
		// Unreachable: go:embed fails the build when the file is missing.
		return nil
	}
	return b
}
