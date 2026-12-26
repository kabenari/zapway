// This nested module exists only to keep the Go tool out of ui/. Some npm
// packages under node_modules ship .go files, which `go vet ./...` and
// golangci-lint would otherwise pick up. Nothing here is Go code.
module github.com/zapway/zapway/ui

go 1.26.12
