// Package all links every outside service into a binary. Each one is added here
// as a blank import, which runs its init() registration.
package all

import (
	_ "github.com/zapway/zapway/internal/guardcheck/services/azure-content-safety"
	_ "github.com/zapway/zapway/internal/guardcheck/services/bedrock"
	_ "github.com/zapway/zapway/internal/guardcheck/services/lakera"
	_ "github.com/zapway/zapway/internal/guardcheck/services/model-armor"
	_ "github.com/zapway/zapway/internal/guardcheck/services/openai-moderation"
	_ "github.com/zapway/zapway/internal/guardcheck/services/presidio"
)
