package dataplane

// Smart routing (WI-88): which of a smart config's targets a request goes to.
// One helper serves chat completions, Messages, Responses and the playground:
// it runs after admission, narrows the plan to the picked target (and the
// default behind it) and never fails a request. Everything is read from memory.

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/reqtypes/ask"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
)

const headerSmartRoute = "X-Gw-Smart-Route"

// Why a smart config picked as it did: the reason of a Pick.
const (
	SmartZeroRetention = "zero_retention" // the key keeps no data
	SmartOffShare      = "off_share"      // the conversation is not in the share
	SmartHeld          = "held"           // a tool step: the conversation's target stays
	SmartPrivate       = "private"        // tagged private, or the local rules or the size stop it
	SmartNotAllowed    = "not_allowed"    // the key does not permit the decision model
	SmartSkipped       = "skipped"        // the circuits of the decision models are open
	SmartBusy          = "busy"           // too many label calls are running
	SmartSlow          = "slow"           // no answer within the time limit
	SmartFailed        = "failed"         // an error, or an answer not on the list
	SmartUnsure        = "unsure"         // a confidence below the minimum
	SmartNoEntry       = "no_entry"       // the table has no entry for the type
	SmartLabelled      = "labelled"       // the table's target
)

// maxLabelBody is the largest request a label is asked for.
const maxLabelBody = 1 << 20

// Pick is how one request of a smart config was routed. It holds no text.
type Pick struct {
	Time                                    time.Time
	OrgID, TraceID, ConfigID, KeyID, TeamID string
	Reason                                  string
	Kind                                    string
	KindConfidence                          float64
	Difficulty                              string
	DifficultyConfidence                    float64
	Target                                  string // the target that served, or was picked
	Provider, Model                         string // what served it
	LabelModel                              string
	LabelCostNanoUSD, LabelMillis           int64 // of a label that arrived in time; millis is the delay added
}

// PickSink takes the picks to record. OfferPick must return at once: it reports
// false when the pick is dropped.
type PickSink interface{ OfferPick(Pick) bool }

// smartCall is the smart routing of one request.
type smartCall struct {
	route *router.SmartRoute
	// usable maps a target index to the leaves it can send this request to.
	usable map[int][]*router.Leaf
	// def is the default, or the nearest usable target when it is not usable.
	def int
	// floor is the strongest target the conversation has used, -1 for none.
	floor  int
	target int
	// defRefuses means the default's config says it does not take this
	// request.
	defRefuses bool
	conv       conversationID // zero: the conversation is not followed
	draw       int
	pick       Pick
}

// smartRequest is what the pick reads of a request.
type smartRequest struct {
	surface     canonical.Surface
	body        []byte // after input guardrails
	promptBytes int
	tags        map[string]string
}

// smartRoute returns the smart config this request is routed by, or nil. Only
// the data plane's own requests and the playground are: any other caller gets
// the default of a smart config.
func (c *call) smartRoute(snap *snapshot.Snapshot, key *snapshot.Key, model string, in router.Input) *router.SmartRoute {
	if c.job != nil {
		return nil
	}
	return c.h.router.Smart(snap, key, model, in)
}

// routeSmart picks the target of a smart plan that keeps every usable target,
// and resolves the plan again narrowed to the pick. A failure to pick ends in
// the default, or the conversation's stronger target.
func (c *call) routeSmart(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, model string,
	in router.Input, plan *router.Plan, route *router.SmartRoute, req smartRequest) (*router.Plan, error) {
	s := &smartCall{route: route, usable: plan.SmartTargets(), floor: -1}
	s.def = s.nearest(route.Default)
	s.target = s.def
	s.pick = Pick{Time: c.ev.Time, OrgID: key.OrgID, TraceID: c.ev.TraceID, ConfigID: route.ConfigID,
		KeyID: key.ID, TeamID: key.TeamID}
	c.choose(s, snap, key, eff, req)

	order := []int{s.target}
	// The default stands behind the pick, unless the conversation has used a
	// stronger target.
	if s.def != s.target && s.def >= s.floor && s.usable[s.def] != nil && !s.defRefuses {
		order = append(order, s.def)
	}
	in.Smart = &router.SmartPick{Targets: order}
	out, err := c.h.router.Resolve(snap, key, model, in)
	if err != nil {
		return nil, err
	}
	c.smart = s
	c.stateSmart(s.target)
	return out, nil
}

// nearest is the usable target at i, else the nearest stronger one, else the
// nearest weaker one.
func (s *smartCall) nearest(i int) int {
	for j := i; j < len(s.route.Targets); j++ {
		if s.usable[j] != nil {
			return j
		}
	}
	for j := i - 1; j >= 0; j-- {
		if s.usable[j] != nil {
			return j
		}
	}
	return i
}

// choose sets s.target and the reason. The rules on top of every reason: the
// target must take the request, and is never weaker than what the conversation
// has used. A panic may carry request text, so its value is never logged.
func (c *call) choose(s *smartCall, snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, req smartRequest) {
	defer func() {
		if recover() != nil {
			c.h.log.Error("smart route not picked: a panic was recovered", "trace_id", s.pick.TraceID)
			s.pick.Reason = SmartFailed
			s.target = s.def
			if s.floor > s.def {
				s.target = s.nearest(s.floor)
			}
		}
	}()
	shape, readable := shapeOf(req.surface, req.body)
	tokens := estimateTokens(req.promptBytes)
	s.defRefuses = refuses(s.route.Targets[s.def], shape.tools, shape.images, tokens)
	takes := func(i int) bool {
		if i == s.def {
			return !s.defRefuses
		}
		return c.h.takes(s.route.Targets[i], s.usable[i], shape.tools, shape.images, tokens)
	}
	// Neither of these follows the conversation or asks for a label.
	switch {
	case eff.ZeroRetention():
		s.pick.Reason = SmartZeroRetention
	case s.route.Share == 0:
		s.pick.Reason = SmartOffShare
	}
	if s.pick.Reason != "" {
		s.target = s.settle(s.def, takes)
		return
	}

	s.draw = c.h.rand(100)
	if readable && shape.firstUser != "" {
		s.conv = c.h.smart.convs.id(key.ID, s.route.ConfigID, shape.firstUser)
		if shape.hasAssistant {
			if draw, name, ok := c.h.smart.convs.get(s.conv); ok {
				s.draw, s.floor = draw, s.route.Index(name)
			}
		}
	}

	want := s.def
	switch {
	case s.draw >= s.route.Share:
		s.pick.Reason = SmartOffShare
	case readable && !shape.lastUser:
		s.pick.Reason = SmartHeld
		if s.floor >= 0 {
			want = s.floor
		}
	case !readable:
		s.pick.Reason = SmartPrivate
	default:
		want = c.labelTarget(s, snap, key, eff, req)
	}
	s.target = s.settle(max(want, s.floor), takes)
}

// settle moves want to the next stronger target that takes the request, else to
// the default, and never below the conversation's target. A default that says it
// does not take the request gives way to a stronger target that does.
func (s *smartCall) settle(want int, takes func(int) bool) int {
	first := func(from int) int {
		for i := from; i < len(s.route.Targets); i++ {
			if s.usable[i] != nil && takes(i) {
				return i
			}
		}
		return -1
	}
	if i := first(want); i >= 0 {
		return i
	}
	if s.def < s.floor {
		return s.nearest(s.floor)
	}
	if s.defRefuses {
		if i := first(s.def + 1); i >= 0 {
			return i
		}
	}
	return s.def
}

// refuses reports whether a target's own config says no to the request. What it
// does not say is no refusal: this is the rule for the default.
func refuses(t router.SmartTarget, tools, images bool, tokens int) bool {
	return tools && t.Tools != nil && !*t.Tools ||
		images && t.Images != nil && !*t.Images ||
		t.MaxInputTokens != nil && tokens > *t.MaxInputTokens
}

// takes reports whether every model of a target takes the request. What the
// config does not say the catalogue decides; what neither says is a no.
func (h *chatHandler) takes(t router.SmartTarget, leaves []*router.Leaf, tools, images bool, tokens int) bool {
	if tools && (t.Tools == nil || !*t.Tools) {
		return false
	}
	for _, l := range leaves {
		meta, _ := h.pricing.Meta(l.Provider.Type, l.Model.UpstreamID)
		if images {
			if t.Images != nil && !*t.Images || t.Images == nil && !slices.Contains(meta.Modalities, "image") {
				return false
			}
		}
		limit := meta.ContextWindow
		if t.MaxInputTokens != nil {
			limit = *t.MaxInputTokens
		}
		if limit <= 0 || tokens > limit {
			return false
		}
	}
	return true
}

// labelTarget asks what the request is and returns the table's target, or the
// default, setting the reason and what was learned.
func (c *call) labelTarget(s *smartCall, snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, req smartRequest) int {
	private := func() int {
		s.pick.Reason = SmartPrivate
		return s.def
	}
	if req.tags["private"] == "true" || len(req.body) > maxLabelBody {
		return private()
	}
	text, ok := ask.Text(req.surface, req.body)
	if !ok {
		return private()
	}
	got := c.h.label(snap, key, eff, s.route.Smart, text, req.tags)
	s.pick.Reason, s.pick.LabelModel, s.pick.LabelCostNanoUSD, s.pick.LabelMillis = got.reason, got.model, got.cost, got.millis
	if got.reason != SmartLabelled {
		return s.def
	}
	s.pick.Difficulty, s.pick.DifficultyConfidence = got.difficulty, got.difficultyConfidence
	s.pick.Kind, s.pick.KindConfidence = got.kind, got.kindConfidence
	if min(got.difficultyConfidence, got.kindConfidence) < s.route.MinConfidence {
		s.pick.Reason = SmartUnsure
		return s.def
	}
	i, ok := s.route.Table[got.kind][got.difficulty]
	if !ok {
		s.pick.Reason = SmartNoEntry
		return s.def
	}
	return i
}

// stateSmart tells the caller which target was picked, or served, and why.
func (c *call) stateSmart(target int) {
	s := c.smart
	s.pick.Target = s.route.Targets[target].Name
	c.w.Header().Set(headerSmartRoute, s.pick.Target+"; "+s.pick.Reason)
}

// smartServed records the target that answered, which the conversation will
// not go below. It is called before the reply goes out.
func (c *call) smartServed(res *router.Result) {
	s := c.smart
	if s == nil {
		return
	}
	served := s.target
	if res != nil && res.Smart {
		served = res.SmartTarget
	}
	c.stateSmart(served)
	if s.conv != (conversationID{}) {
		c.h.smart.convs.raise(s.conv, s.draw, s.route.Targets[served].Name, s.route.Index)
	}
}

// offerPick hands the finished pick on to be recorded.
func (c *call) offerPick() {
	if c.smart == nil || c.h.smart.picks == nil {
		return
	}
	p := c.smart.pick
	p.Provider, p.Model = c.ev.ProviderSlug, c.ev.Model
	c.h.smart.picks.OfferPick(p)
}

// requestShape is what the pick reads of a request's structure.
type requestShape struct {
	// lastUser is true when the last message is the user's own, not a tool
	// step. hasAssistant means the conversation has been answered before.
	lastUser, hasAssistant bool
	tools, images          bool
	firstUser              string // identifies the conversation
}

type shapeItem struct {
	Type    string          `json:"type"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Output  json.RawMessage `json:"output"`
}

type shapeBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// shapeOf reads the structure of a request body; ok is false when it cannot.
func shapeOf(surface canonical.Surface, body []byte) (out requestShape, ok bool) {
	var req struct {
		Messages  []json.RawMessage `json:"messages"`
		Input     json.RawMessage   `json:"input"`
		Tools     []json.RawMessage `json:"tools"`
		Functions []json.RawMessage `json:"functions"`
	}
	if json.Unmarshal(body, &req) != nil {
		return out, false
	}
	out.tools = len(req.Tools) > 0 || len(req.Functions) > 0
	raws := req.Messages
	if surface == canonical.SurfaceResponses {
		var text string
		if json.Unmarshal(req.Input, &text) == nil {
			out.lastUser, out.firstUser = true, text
			return out, true
		}
		if json.Unmarshal(req.Input, &raws) != nil {
			return out, false
		}
	}
	first := true
	for i, raw := range raws {
		var m shapeItem
		if json.Unmarshal(raw, &m) != nil {
			return out, false
		}
		message := m.Type == "" || m.Type == "message"
		switch {
		case m.Role == "assistant", m.Type == "function_call", m.Type == "function_call_output", m.Type == "reasoning":
			out.hasAssistant = true
		}
		var blocks []shapeBlock
		_ = json.Unmarshal(m.Content, &blocks) // a string has none
		toolResult := slices.ContainsFunc(blocks, func(b shapeBlock) bool { return b.Type == "tool_result" })
		if message && m.Role == "user" && first {
			first = false
			var text string
			if json.Unmarshal(m.Content, &text) != nil {
				for _, b := range blocks {
					text += b.Text
				}
			}
			if text == "" {
				text = string(m.Content)
			}
			out.firstUser = text
		}
		if i == len(raws)-1 {
			out.lastUser = message && m.Role == "user" && !toolResult
		}
		out.images = out.images || hasImage(m.Content) || hasImage(m.Output)
	}
	return out, true
}

// hasImage reports whether a content value holds an image part, at any depth of
// its blocks.
func hasImage(raw json.RawMessage) bool {
	var blocks []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return false
	}
	return slices.ContainsFunc(blocks, func(b struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}) bool {
		return b.Type == "image" || b.Type == "image_url" || b.Type == "input_image" || hasImage(b.Content)
	})
}

// smartChatBody is the body the pick reads for a chat request: as it arrived,
// or the playground's request written out.
func (c *call) smartChatBody(req *canonical.ChatRequest) []byte {
	if c.rawBody != nil {
		return c.rawBody
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil // unreadable: the default
	}
	return raw
}
