// Package all links every in-tree provider adapter into a binary. Each adapter
// is added here as a blank import, which runs its init() registration:
//
//	import _ "github.com/zapway/zapway/providers/openaicompat"
//
// The gateway binary and scripts/record import this package. It currently links
// openai and openai-compatible (WI-7), anthropic and gemini (WI-21), and
// azure-openai and azure-foundry (WI-18), bedrock (WI-19), vertex (WI-20),
// deepgram and elevenlabs (WI-58) and typesafe (WI-59).
package all

import (
	_ "github.com/zapway/zapway/providers/anthropic"
	_ "github.com/zapway/zapway/providers/azurefoundry"
	_ "github.com/zapway/zapway/providers/azureopenai"
	_ "github.com/zapway/zapway/providers/bedrock"
	_ "github.com/zapway/zapway/providers/deepgram"
	_ "github.com/zapway/zapway/providers/elevenlabs"
	_ "github.com/zapway/zapway/providers/gemini"
	_ "github.com/zapway/zapway/providers/openai"
	_ "github.com/zapway/zapway/providers/openaicompat"
	_ "github.com/zapway/zapway/providers/typesafe"
	_ "github.com/zapway/zapway/providers/vertex"
)
