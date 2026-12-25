package openaicompat

import "github.com/zapway/zapway/pkg/provider"

func init() { provider.Register(Factory) }
