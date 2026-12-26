package dataplane

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// countFields are the fields a token count takes, of those a key may send.
var countFields = []string{"model", "messages", "system", "tools", "tool_choice", "thinking",
	"output_config", "cache_control", "context_management", "anthropic_beta"}

// serveCountTokens handles POST /v1/messages/count_tokens. It passes the same
// key, model, parallel, rate and budget gates as a message and is charged no
// money. The first target that can count does; otherwise the gateway estimates.
func (h *chatHandler) serveCountTokens(w http.ResponseWriter, r *http.Request) {
	c := &call{h: h, w: asStatusWriter(w), r: r, ri: reqInfoFrom(r.Context()), start: h.now()}
	c.ev = telemetry.Event{
		TraceID:     traceIDFrom(r.Context()),
		Time:        c.start.UTC(),
		Surface:     canonical.SurfaceMessages,
		Outcome:     telemetry.OutcomeError,
		UsageSource: telemetry.UsageNone,
	}
	defer c.finish()
	c.countTokens()
}

func (c *call) countTokens() {
	snap, key, eff, ok := c.authPolicy()
	if !ok {
		return
	}
	raw, apiErr := readBody(c.r.Body)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	raw, ok = c.guardInput(eff, raw)
	if !ok {
		return
	}
	req, apiErr := parseSurfaceRequest(canonical.SurfaceMessages, raw)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	tags, ok := c.metadataAndModel(eff, req.model)
	if !ok {
		return
	}
	badShape := func() { c.reject(errInvalidRequest("The request body has an unsupported shape.")) }
	view, err := canonical.ViewFromBody(canonical.SurfaceMessages, raw)
	if err != nil {
		badShape()
		return
	}
	if typ, err := deniedTool(eff, raw); err != nil {
		badShape()
		return
	} else if typ != "" {
		c.reject(toolError(typ))
		return
	}

	input := router.Input{Tags: tags, Deny: eff, Check: c.h.checkLeaf(snap, provider.CapChat, false)}
	plan, err := c.h.router.Resolve(snap, key, req.model, input)
	if err != nil {
		c.routeFailed(err, key.OrgID, req.model)
		return
	}
	rates, providers, maxOutput := c.h.planPricing(plan)
	tk, err := c.h.adm.Admit(policy.AdmitRequest{
		Snap: snap, Key: key, Eff: eff, Rates: rates, Providers: providers,
		ModelMaxOutput: maxOutput, RequestedOutput: 1,
	})
	if err != nil {
		c.reject(quotaError(c.ev.Surface, err))
		return
	}
	c.ticket = tk
	c.contacted = true // the request counts against the rate limits; the money is refunded

	body, header, err := c.countBody(eff, raw)
	if err != nil {
		badShape()
		return
	}
	n := estimateTokens(len(view.Text()) + toolBytes(raw))
	ctx, cancel := context.WithTimeout(c.r.Context(), c.h.opts.RequestTimeout)
	defer cancel()
	for _, l := range plan.Servable() {
		if slices.Contains(tk.SpentProviders(), l.Provider.ID) {
			continue
		}
		tg := c.h.targets.get(snap, l.Provider)
		counter, ok := tg.p.(provider.MessagesTokenCounter)
		if _, native := tg.native(canonical.SurfaceMessages, l.Model.UpstreamID); !ok || !native {
			continue
		}
		c.bindLeaf(l)
		got, err := counter.CountMessagesTokens(ctx, &provider.NativeRequest{Body: body, Model: l.Model.UpstreamID, Header: header})
		if err != nil {
			c.h.log.Debug("token count failed, estimating", "trace_id", c.ev.TraceID, "slug", l.Slug, "error_kind", errorKind(err))
		} else {
			n = got
		}
		break
	}

	out, err := json.Marshal(map[string]int{"input_tokens": n})
	if err != nil {
		badShape()
		return
	}
	c.w.Header().Set("Content-Type", "application/json")
	c.w.WriteHeader(http.StatusOK)
	_, _ = c.w.Write(out)
	c.ev.Outcome = telemetry.OutcomeOK
}

// countBody is the body and headers a counting adapter gets: filtered like a
// message and cut to the fields a count takes.
func (c *call) countBody(eff *policy.Effective, raw []byte) ([]byte, http.Header, error) {
	body, err := c.filterBody(eff, canonical.SurfaceMessages, raw)
	if err != nil {
		return nil, nil, err
	}
	header := forwardedHeader(c.r.Header)
	if body, err = c.restrictBetas(eff, header, body); err != nil {
		return nil, nil, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, nil, err
	}
	for k := range all {
		if !slices.Contains(countFields, k) {
			delete(all, k)
		}
	}
	body, err = json.Marshal(all)
	return body, header, err
}

// toolBytes is the size of a Messages body's tool definitions, which are billed
// as input but are not part of the content view.
func toolBytes(body []byte) int {
	var all map[string]json.RawMessage
	if json.Unmarshal(body, &all) != nil {
		return 0
	}
	return len(all["tools"])
}
