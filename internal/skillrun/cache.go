package skillrun

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/internal/tools"
)

func usage(prompt, completion int) canonical.Usage {
	return canonical.Usage{PromptTokens: prompt, CompletionTokens: completion, TotalTokens: prompt + completion}
}

// cacheKey covers all but the input, which is compared after opening it, so
// that nothing derived from it is stored in the clear.
func cacheKey(run store.SkillRun, fingerprint string) string {
	h := sha256.New()
	for _, part := range []string{run.SkillID, strconv.Itoa(run.SkillVersion), run.Model, run.KeyID,
		strconv.FormatBool(run.OrgWide), fingerprint} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// cached returns the ending of an earlier run with the same input whose tools
// would still answer the same, or nil. Only the gateway's own read-only tools
// are asked again.
func (x *execution) cached(set *tools.Set, input string) (*ending, error) {
	r := x.r
	earlier, err := r.c.Store.ListCachedSkillRuns(x.ctx, x.run.OrgID, x.run.CacheKey, r.c.Now().Add(-r.c.CacheFor))
	if err != nil {
		return nil, err
	}
	for _, old := range earlier {
		in, output, steps, err := r.Read(x.ctx, old)
		if err != nil {
			return nil, err
		}
		if in != input {
			continue
		}
		for _, s := range steps {
			if s.Kind != "tool" {
				continue
			}
			res, err := x.call(set, s.Name, s.Detail.Arguments)
			if err != nil {
				return nil, err
			}
			if res.Text != s.Detail.Result {
				return nil, nil
			}
		}
		return &ending{status: store.RunDone, output: output, cached: old.ID}, nil
	}
	return nil, nil
}
