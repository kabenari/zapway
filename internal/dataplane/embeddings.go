package dataplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/router"
	"github.com/zapway/zapway/internal/snapshot"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/provider"
)

// serveEmbeddings handles POST /v1/embeddings: authenticate, decode, route to a
// provider that implements provider.Embedder, call it and relay the reply. It
// follows the chat lifecycle: it reads only the in-memory snapshot and emits
// exactly one usage event on every exit path. The input and the vectors are
// never logged or stored.
func (h *chatHandler) serveEmbeddings(w http.ResponseWriter, r *http.Request) {
	c := &call{h: h, w: asStatusWriter(w), r: r, ri: reqInfoFrom(r.Context()), start: h.now()}
	c.ev = telemetry.Event{
		TraceID:     traceIDFrom(r.Context()),
		Time:        c.start.UTC(),
		Surface:     canonical.SurfaceEmbeddings,
		Outcome:     telemetry.OutcomeError,
		UsageSource: telemetry.UsageNone,
	}
	defer c.finish()
	c.runEmbeddings()
}

func (c *call) runEmbeddings() {
	snap, key, eff, ok := c.authPolicy()
	if !ok {
		return
	}
	c.embed(snap, key, eff)
}

// embed is the pipeline after the caller is known: it reads the body from c.r,
// checks, routes, admits, calls and replies. The playground shares it.
func (c *call) embed(snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective) {
	raw, apiErr := readBody(c.r.Body)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	raw, ok := c.guardInput(eff, raw)
	if !ok {
		return
	}
	req, apiErr := decodeEmbeddings(raw)
	if apiErr != nil {
		c.reject(*apiErr)
		return
	}
	tags, ok := c.metadataAndModel(eff, req.Model)
	if !ok {
		return
	}

	req = c.filterEmbeddings(eff, req)

	in := router.Input{Tags: tags, Deny: eff, Check: c.h.checkLeaf(snap, provider.CapEmbeddings, false)}
	plan, err := c.h.router.Resolve(snap, key, req.Model, in)
	if err != nil {
		c.routeFailed(err, key.OrgID, req.Model)
		return
	}

	// Admission (D3), once per request after the in-memory resolve. Embeddings
	// produce no output, so only the input is reserved.
	rates, providers, _ := c.h.planPricing(plan)
	estimated := estimateTokens(req.Input.TextBytes()) + req.Input.Tokens()
	tk, err := c.h.adm.Admit(policy.AdmitRequest{
		Snap: snap, Key: key, Eff: eff,
		Rates: rates, Providers: providers, InputTokens: estimated, NoOutput: true, BudgetOnly: c.budgetOnly(),
	})
	if err != nil {
		c.reject(quotaError(c.ev.Surface, err))
		return
	}
	if c.hold(tk) {
		return
	}
	c.ticket = tk
	if spent := tk.SpentProviders(); len(spent) > 0 {
		in.Check = withoutProviders(in.Check, spent)
		if plan, err = c.h.router.Resolve(snap, key, req.Model, in); err != nil {
			c.routeFailed(err, key.OrgID, req.Model)
			return
		}
	}

	var resp *canonical.EmbeddingResponse
	attempt := func(ctx context.Context, l *router.Leaf) error {
		c.bindLeaf(l)
		tg := c.h.targets.get(snap, l.Provider)
		up := *req // the request is shared across attempts: copy, then rewrite the model
		up.Model = l.Model.UpstreamID
		var err error
		resp, err = tg.embedder.Embed(ctx, &up)
		return err
	}
	c.jobTimeout(plan)
	res, err := c.h.router.Run(c.r.Context(), plan, c.limited(snap, nil, attempt))
	c.ev.Attempts, c.ev.Fallbacks = res.Attempts, res.Fallbacks
	c.ri.attempts, c.ri.fallbacks = res.Attempts, res.Fallbacks
	if err != nil {
		if _, ok := routeError(err, req.Model); ok {
			c.routeFailed(err, key.OrgID, req.Model)
			return
		}
		c.fail(err)
		return
	}
	res.Cancel() // an embeddings reply is complete; release the attempt now
	c.embeddingsReply(res.Leaf, resp, req, estimated)
}

// embeddingsReply validates and relays a provider reply.
func (c *call) embeddingsReply(l *router.Leaf, resp *canonical.EmbeddingResponse, req *canonical.EmbeddingRequest, estimated int) {
	unreadable := apiError{Status: http.StatusBadGateway, Type: typeAPI, Code: "upstream_error", Message: "The upstream provider returned an unreadable response."}
	items := req.Input.Items()
	if resp == nil || len(resp.Data) != items {
		c.reject(unreadable)
		return
	}
	for _, d := range resp.Data {
		if d.Index < 0 || d.Index >= items {
			c.reject(unreadable)
			return
		}
	}

	u, src := embeddingUsage(resp.Usage, estimated)
	// Usage is settled before the headers go out so x-gw-cost can carry the cost.
	c.setUsage(u, src)

	body := encodeEmbeddingsResponse(resp, req.Model, u)
	h := c.w.Header()
	h.Set("Content-Type", "application/json")
	h.Set(headerProvider, l.Provider.Slug)
	if c.ev.Priced {
		h.Set(headerCost, pricing.FormatUSD(c.ev.CostNanoUSD))
	}
	c.w.WriteHeader(http.StatusOK)
	if _, err := c.w.Write(body); err != nil {
		c.ev.Outcome = telemetry.OutcomeClientClosed
	} else {
		c.ev.Outcome = telemetry.OutcomeOK
	}
}

// embeddingUsage resolves final usage: the provider's counts when it reported
// any, otherwise the estimate made for admission.
func embeddingUsage(reported *canonical.Usage, estimated int) (canonical.Usage, telemetry.UsageSource) {
	if reported != nil {
		n := max(reported.PromptTokens, reported.TotalTokens)
		if n > 0 {
			return canonical.Usage{PromptTokens: n, TotalTokens: n}, telemetry.UsageProvider
		}
	}
	return canonical.Usage{PromptTokens: estimated, TotalTokens: estimated}, telemetry.UsageEstimated
}

// encodeEmbeddingsResponse writes the OpenAI embeddings reply. Each vector is
// copied from its raw upstream JSON, never decoded and re-encoded.
func encodeEmbeddingsResponse(resp *canonical.EmbeddingResponse, model string, u canonical.Usage) []byte {
	size := 128 + len(model)
	for _, d := range resp.Data {
		size += len(d.Embedding) + 56
	}
	b := bytes.NewBuffer(make([]byte, 0, size))
	b.WriteString(`{"object":"list","data":[`)
	for i, d := range resp.Data {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"object":"embedding","index":`)
		b.WriteString(strconv.Itoa(d.Index))
		b.WriteString(`,"embedding":`)
		b.Write(d.Embedding)
		b.WriteByte('}')
	}
	mb, _ := json.Marshal(model)
	b.WriteString(`],"model":`)
	b.Write(mb)
	b.WriteString(`,"usage":{"prompt_tokens":`)
	b.WriteString(strconv.Itoa(u.PromptTokens))
	b.WriteString(`,"total_tokens":`)
	b.WriteString(strconv.Itoa(u.TotalTokens))
	b.WriteString(`}}`)
	return b.Bytes()
}

// decodeEmbeddings validates the request body. Error messages never
// echo body content.
func decodeEmbeddings(raw []byte) (*canonical.EmbeddingRequest, *apiError) {
	var req canonical.EmbeddingRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		msg := "The request body is not valid JSON."
		var ie canonical.EmbeddingInputError
		var ute *json.UnmarshalTypeError
		switch {
		case errors.As(err, &ie):
			msg = ie.Error() // a fixed string, never input content
		case errors.As(err, &ute) && ute.Field != "":
			msg = fmt.Sprintf("Invalid value for field '%s'.", clip(ute.Field, 64))
		}
		e := errInvalidRequest(msg)
		return nil, &e
	}
	var bad string
	switch {
	case req.Model == "":
		bad = "'model' is required."
	case req.EncodingFormat != "" && req.EncodingFormat != "float" && req.EncodingFormat != "base64":
		bad = "'encoding_format' must be 'float' or 'base64'."
	case req.Dimensions != nil && *req.Dimensions < 1:
		bad = "'dimensions' must be at least 1."
	}
	if bad != "" {
		e := errInvalidRequest(bad)
		return nil, &e
	}
	return &req, nil
}
