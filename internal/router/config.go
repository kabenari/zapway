package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/zapway/zapway/internal/snapshot"
)

// Parse limits. They bound the work a stored config body can cause.
const (
	maxBodyBytes     = 64 << 10
	maxDepth         = 6
	maxNodes         = 64
	maxConditions    = 32
	maxStatusCodes   = 64
	maxRetries       = 5
	maxTimeoutMS     = 600_000
	maxTotalMS       = 3_600_000
	defaultDelayMS   = 200
	defaultMaxDelay  = 5000
	strategySingle   = "single"
	strategyFallback = "fallback"
	strategyLB       = "loadbalance"
	strategyRR       = "roundrobin"
	strategyHeadroom = "headroom"
	strategySmart    = "smart"
)

// Backoff names.
const (
	backoffNone        = "none"
	backoffFixed       = "fixed"
	backoffExponential = "exponential"
)

// ErrInvalidConfig marks a config body that cannot be used. Every error from
// Parse and Validate wraps it.
var ErrInvalidConfig = errors.New("router: invalid config")

// ConfigError says which part of a config body is wrong. Path is a field path
// such as "targets[1].retry.attempts" and Reason is a fixed category. Neither
// ever holds text taken from the body.
type ConfigError struct{ Path, Reason string }

// Error implements error.
func (e *ConfigError) Error() string {
	if e.Path == "" {
		return "router: invalid config: " + e.Reason
	}
	return "router: invalid config: " + e.Path + ": " + e.Reason
}

// Is reports target == ErrInvalidConfig.
func (e *ConfigError) Is(target error) bool { return target == ErrInvalidConfig }

func bad(path, reason string) error { return &ConfigError{Path: path, Reason: reason} }

// retryPolicy is the effective retry setting of a node.
type retryPolicy struct {
	attempts int
	backoff  string
	delay    time.Duration
	maxDelay time.Duration
	onStatus []int // empty: retry on gwerr.KindRetryable only
}

// node is one validated config node. A leaf has slug set; a group has kids.
// retry and timeout are the effective values after inheritance.
type node struct {
	slug     string
	mode     string
	weight   float64
	kids     []*node
	onStatus []int // fallback groups: statuses that fall back
	retry    retryPolicy
	timeout  time.Duration // 0: use the router default
	saver    *saver        // headroom groups; nil when there is none
	smart    *Smart        // smart groups; kids are its targets
}

// saver is the cheaper model a headroom group moves to when the caller's
// budget use reaches atPercent.
type saver struct {
	atPercent int
	leaf      *node
}

// weighted reports whether the mode turns off a target with weight 0.
func weighted(mode string) bool {
	return mode == strategyLB || mode == strategyRR || mode == strategyHeadroom
}

type cond struct {
	ms   []matcher
	then *node
}

// Config is the parsed, validated form of one configs.body. It is immutable
// and safe for concurrent use.
type Config struct {
	root  *node // nil when the body only has conditions
	conds []cond
	total time.Duration
	idle  time.Duration
	cache Cache
}

type wireStrategy struct {
	Mode          string     `json:"mode"`
	OnStatusCodes []int      `json:"on_status_codes"`
	Saver         *wireSaver `json:"saver"`
	Smart         *wireSmart `json:"smart"`
}

type wireSaver struct {
	AtPercent int    `json:"at_percent"`
	Model     string `json:"model"`
}

type wireRetry struct {
	Attempts      *int   `json:"attempts"`
	Backoff       string `json:"backoff"`
	DelayMS       *int64 `json:"delay_ms"`
	MaxDelayMS    *int64 `json:"max_delay_ms"`
	OnStatusCodes []int  `json:"on_status_codes"`
}

type wireCond struct {
	If   map[string]json.RawMessage `json:"if"`
	Then *wireNode                  `json:"then"`
}

type wireNode struct {
	Model               string        `json:"model"`
	Weight              *float64      `json:"weight"`
	Strategy            *wireStrategy `json:"strategy"`
	Targets             *[]wireNode   `json:"targets"`
	Retry               *wireRetry    `json:"retry"`
	RequestTimeoutMS    *int64        `json:"request_timeout_ms"`
	TotalTimeoutMS      *int64        `json:"total_timeout_ms"`
	StreamIdleTimeoutMS *int64        `json:"stream_idle_timeout_ms"`
	Conditions          *[]wireCond   `json:"conditions"`
	Cache               *wireCache    `json:"cache"`
	// Of a smart config's targets only.
	Name           string `json:"name"`
	Tools          *bool  `json:"tools"`
	Images         *bool  `json:"images"`
	MaxInputTokens *int   `json:"max_input_tokens"`
}

type parser struct {
	nodes      int
	underSmart bool // parsing below a smart target
}

// where says what a node is to the one above it.
type where int

const (
	atRoot   where = iota // the config root
	atThen                // the "then" of a condition
	atTarget              // a target of a group
	atSmart               // a target of a smart group
)

// Parse decodes and validates a config body. The error wraps ErrInvalidConfig,
// is a *ConfigError and never echoes body content.
func Parse(raw json.RawMessage) (*Config, error) {
	if len(raw) == 0 {
		return nil, bad("", "empty body")
	}
	if len(raw) > maxBodyBytes {
		return nil, bad("", "body too large")
	}
	var w wireNode
	if err := json.Unmarshal(raw, &w); err != nil {
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			if ute.Field == "" {
				return nil, bad("", "body must be an object")
			}
			return nil, bad(ute.Field, "wrong type")
		}
		return nil, bad("", "malformed JSON")
	}
	p := &parser{}
	c := &Config{}
	var cerr error
	if c.cache, cerr = parseCache(w.Cache); cerr != nil {
		return nil, cerr
	}
	if w.TotalTimeoutMS != nil {
		if *w.TotalTimeoutMS < 1 || *w.TotalTimeoutMS > maxTotalMS {
			return nil, bad("total_timeout_ms", "out of range")
		}
		c.total = time.Duration(*w.TotalTimeoutMS) * time.Millisecond
	}
	if w.StreamIdleTimeoutMS != nil {
		if *w.StreamIdleTimeoutMS < 0 || *w.StreamIdleTimeoutMS > maxTotalMS {
			return nil, bad("stream_idle_timeout_ms", "out of range")
		}
		c.idle = time.Duration(*w.StreamIdleTimeoutMS) * time.Millisecond
	}

	rootRetry, err := parseRetry(w.Retry, "retry", retryPolicy{backoff: backoffNone, delay: defaultDelayMS * time.Millisecond, maxDelay: defaultMaxDelay * time.Millisecond})
	if err != nil {
		return nil, err
	}
	rootTimeout, err := parseTimeout(w.RequestTimeoutMS, "request_timeout_ms", 0)
	if err != nil {
		return nil, err
	}

	hasBody := w.Model != "" || w.Targets != nil || w.Strategy != nil
	if hasBody {
		c.root, err = p.node(&w, "", 1, rootRetry, rootTimeout, atRoot)
		if err != nil {
			return nil, err
		}
	}
	if w.Conditions != nil {
		conds := *w.Conditions
		if len(conds) == 0 || len(conds) > maxConditions {
			return nil, bad("conditions", "must hold 1 to 32 entries")
		}
		for i, wc := range conds {
			path := fmt.Sprintf("conditions[%d]", i)
			ms, err := compileIf(wc.If, path+".if")
			if err != nil {
				return nil, err
			}
			if wc.Then == nil {
				return nil, bad(path+".then", "missing")
			}
			then, err := p.node(wc.Then, path+".then", 2, rootRetry, rootTimeout, atThen)
			if err != nil {
				return nil, err
			}
			c.conds = append(c.conds, cond{ms: ms, then: then})
		}
	}
	if c.root == nil && len(c.conds) == 0 {
		return nil, bad("", "no model, targets or conditions")
	}
	return c, nil
}

// Validate is Parse for callers that only want the verdict. The admin API and
// apply call it before writing a row.
func Validate(raw json.RawMessage) error {
	_, err := Parse(raw)
	return err
}

func parseTimeout(v *int64, path string, inherit time.Duration) (time.Duration, error) {
	if v == nil {
		return inherit, nil
	}
	if *v < 1 || *v > maxTimeoutMS {
		return 0, bad(path, "out of range")
	}
	return time.Duration(*v) * time.Millisecond, nil
}

func checkCodes(codes []int, path string) error {
	if len(codes) > maxStatusCodes {
		return bad(path, "too many status codes")
	}
	for _, c := range codes {
		if c < 100 || c > 599 {
			return bad(path, "status code out of range")
		}
	}
	return nil
}

// parseRetry resolves a node's retry. A present retry replaces the inherited
// one as a whole; an absent one inherits.
func parseRetry(w *wireRetry, path string, inherit retryPolicy) (retryPolicy, error) {
	if w == nil {
		return inherit, nil
	}
	r := retryPolicy{delay: defaultDelayMS * time.Millisecond, maxDelay: defaultMaxDelay * time.Millisecond}
	if w.Attempts != nil {
		if *w.Attempts < 0 || *w.Attempts > maxRetries {
			return r, bad(path+".attempts", "must be 0 to 5")
		}
		r.attempts = *w.Attempts
	}
	switch w.Backoff {
	case "":
		r.backoff = backoffNone
		if r.attempts > 0 {
			r.backoff = backoffExponential
		}
	case backoffNone, backoffFixed, backoffExponential:
		r.backoff = w.Backoff
	default:
		return r, bad(path+".backoff", "unknown backoff")
	}
	if w.DelayMS != nil {
		if *w.DelayMS < 0 || *w.DelayMS > maxTimeoutMS {
			return r, bad(path+".delay_ms", "out of range")
		}
		r.delay = time.Duration(*w.DelayMS) * time.Millisecond
	}
	if w.MaxDelayMS != nil {
		if *w.MaxDelayMS < 0 || *w.MaxDelayMS > maxTimeoutMS {
			return r, bad(path+".max_delay_ms", "out of range")
		}
		r.maxDelay = time.Duration(*w.MaxDelayMS) * time.Millisecond
	}
	if r.maxDelay < r.delay {
		r.maxDelay = r.delay
	}
	if err := checkCodes(w.OnStatusCodes, path+".on_status_codes"); err != nil {
		return r, err
	}
	r.onStatus = w.OnStatusCodes
	return r, nil
}

func join(path, field string) string {
	if path == "" {
		return field
	}
	return path + "." + field
}

// node validates one wire node. Only the config root may carry conditions and
// the total and idle timeouts; only it and a condition's "then" may be smart.
func (p *parser) node(w *wireNode, path string, depth int, inRetry retryPolicy, inTimeout time.Duration, at where) (*node, error) {
	if depth > maxDepth {
		return nil, bad(path, "nested too deep")
	}
	if p.nodes++; p.nodes > maxNodes {
		return nil, bad(path, "too many nodes")
	}
	if at != atRoot && (w.Conditions != nil || w.Cache != nil || w.TotalTimeoutMS != nil || w.StreamIdleTimeoutMS != nil) {
		return nil, bad(path, "conditions, cache and root timeouts are allowed only at the root")
	}
	if at != atSmart && (w.Tools != nil || w.Images != nil || w.MaxInputTokens != nil) {
		return nil, bad(path, "tools, images and max_input_tokens belong to a smart target")
	}
	n := &node{weight: 1}
	if w.Weight != nil {
		if math.IsNaN(*w.Weight) || math.IsInf(*w.Weight, 0) || *w.Weight < 0 {
			return nil, bad(join(path, "weight"), "must be a finite number >= 0")
		}
		n.weight = *w.Weight
	}
	var err error
	if n.retry, err = parseRetry(w.Retry, join(path, "retry"), inRetry); err != nil {
		return nil, err
	}
	if n.timeout, err = parseTimeout(w.RequestTimeoutMS, join(path, "request_timeout_ms"), inTimeout); err != nil {
		return nil, err
	}
	mode := ""
	if w.Strategy != nil {
		mode = w.Strategy.Mode
		if err := checkCodes(w.Strategy.OnStatusCodes, join(path, "strategy.on_status_codes")); err != nil {
			return nil, err
		}
		n.onStatus = w.Strategy.OnStatusCodes
	}
	switch mode {
	case "", strategySingle, strategyFallback, strategyLB, strategyRR, strategyHeadroom:
	case strategySmart:
		if at != atRoot && at != atThen {
			return nil, bad(join(path, "strategy.mode"), "smart is allowed at the root and in a condition only")
		}
	default:
		return nil, bad(join(path, "strategy.mode"), "unknown mode")
	}
	if len(n.onStatus) > 0 && mode != strategyFallback {
		return nil, bad(join(path, "strategy.on_status_codes"), "applies to fallback only")
	}
	if w.Strategy != nil && w.Strategy.Smart != nil && mode != strategySmart {
		return nil, bad(join(path, "strategy.smart"), "applies to smart only")
	}
	if w.Strategy != nil && w.Strategy.Saver != nil {
		s, sp := w.Strategy.Saver, join(path, "strategy.saver")
		switch {
		case mode != strategyHeadroom || w.Targets == nil:
			return nil, bad(sp, "applies to headroom only")
		case p.underSmart:
			// A saver could move a conversation to a weaker model.
			return nil, bad(sp, "not allowed under a smart target")
		case s.AtPercent < 1 || s.AtPercent > 99:
			return nil, bad(sp+".at_percent", "must be 1 to 99")
		}
		if _, _, ok := snapshot.SplitSlug(s.Model); !ok {
			return nil, bad(sp+".model", "must be provider/model")
		}
		n.saver = &saver{atPercent: s.AtPercent,
			leaf: &node{slug: s.Model, mode: strategySingle, weight: 1, retry: n.retry, timeout: n.timeout}}
	}

	if mode == strategySmart && w.Targets == nil {
		return nil, bad(join(path, "targets"), "smart takes 2 to 4 targets")
	}
	switch {
	case w.Model != "" && w.Targets != nil:
		return nil, bad(path, "a node is a model or a group, not both")
	case w.Model != "":
		if _, _, ok := snapshot.SplitSlug(w.Model); !ok {
			return nil, bad(join(path, "model"), "must be provider/model")
		}
		if mode != "" && mode != strategySingle {
			return nil, bad(join(path, "strategy.mode"), "a model node has no strategy")
		}
		n.slug, n.mode = w.Model, strategySingle
		return n, nil
	case w.Targets != nil:
		kids := *w.Targets
		if len(kids) == 0 {
			return nil, bad(join(path, "targets"), "empty")
		}
		switch {
		case mode == "" && len(kids) == 1:
			mode = strategySingle
		case mode == "":
			return nil, bad(join(path, "strategy.mode"), "required with two or more targets")
		case mode == strategySingle && len(kids) > 1:
			return nil, bad(join(path, "strategy.mode"), "single allows one target")
		}
		n.mode = mode
		next := atTarget
		if mode == strategySmart {
			var err error
			var ws *wireSmart
			if w.Strategy != nil {
				ws = w.Strategy.Smart
			}
			if n.smart, err = parseSmart(ws, kids, path); err != nil {
				return nil, err
			}
			next = atSmart
			p.underSmart = true // smart nodes do not nest
			defer func() { p.underSmart = false }()
		}
		positive := false
		for i := range kids {
			kp := fmt.Sprintf("%s[%d]", join(path, "targets"), i)
			k, err := p.node(&kids[i], kp, depth+1, n.retry, n.timeout, next)
			if err != nil {
				return nil, err
			}
			if (mode == strategyRR || mode == strategyHeadroom) && k.slug == "" {
				return nil, bad(kp, mode+" takes model targets only")
			}
			positive = positive || k.weight > 0
			n.kids = append(n.kids, k)
		}
		if weighted(mode) && !positive {
			return nil, bad(join(path, "targets"), mode+" needs a target with weight > 0")
		}
		return n, nil
	}
	return nil, bad(path, "needs a model or targets")
}
