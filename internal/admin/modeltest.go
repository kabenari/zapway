package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/pricing"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	// modelTestTimeout stays under the admin server's 30 s write timeout, so a
	// slow provider still gets an answer.
	modelTestTimeout   = 25 * time.Second
	modelTestMaxTokens = 32
	modelTestPrompt    = "Reply with a short greeting."
	maxReplyBytes      = 500
	// secretWindow is how much of a stored secret an upstream message may not
	// repeat before it is withheld.
	secretWindow = 8

	kindChat       = "chat"
	kindEmbeddings = "embeddings"
)

type modelTestDTO struct {
	Status  string `json:"status"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
	// ProviderError is the provider's own text, only for a rejected request.
	ProviderError string `json:"provider_error"`
	Reply         string `json:"reply"`
	LatencyMS     int64  `json:"latency_ms"`
	InputTokens   int    `json:"input_tokens"`
	OutputTokens  int    `json:"output_tokens"`
	Priced        bool   `json:"priced"`
	CostUSD       string `json:"cost_usd"`
}

// modelKind says how a model is called. The UI applies the same rule
// (ui/src/lib/samples.ts).
func modelKind(m store.Model) string {
	var caps []string
	_ = json.Unmarshal(m.Capabilities, &caps)
	embeds, chats := false, false
	for _, c := range caps {
		switch provider.Capability(c) {
		case provider.CapEmbeddings:
			embeds = true
		case provider.CapChat:
			chats = true
		}
	}
	if embeds && !chats || len(caps) == 0 && strings.Contains(strings.ToLower(m.UpstreamID), "embed") {
		return kindEmbeddings
	}
	return kindChat
}

// testModel makes one small real call to a model. An upstream failure is a
// successful API call with status "failed".
func (a *api) testModel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	user := principalFrom(ctx).User
	m, row, err := a.orgModel(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	p, creds, err := a.liveProviderCreds(ctx, row)
	if err != nil {
		return err
	}

	out := modelTestDTO{Status: testOK, Kind: modelKind(m), Message: "The model answered."}
	pctx, cancel := context.WithTimeout(ctx, modelTestTimeout)
	defer cancel()
	start := a.now()
	var usage *canonical.Usage
	if out.Kind == kindEmbeddings {
		usage, err = testEmbedding(pctx, p, m.UpstreamID, &out)
	} else {
		usage, err = testChat(pctx, p, m.UpstreamID, &out)
	}
	out.LatencyMS = a.now().Sub(start).Milliseconds()

	switch {
	case errors.Is(err, provider.ErrNotSupported):
		out.Status, out.Message = testUnsupported, "This provider type cannot make this kind of call."
	case err != nil:
		out.Status, out.Message = testFailed, probeMessage(err)
		out.ProviderError = providerError(err, creds)
	case usage != nil:
		out.InputTokens, out.OutputTokens = usage.PromptTokens, usage.CompletionTokens
		override, perr := pricing.ParseModelOverride(m.PricingOverride)
		if len(m.PricingOverride) == 0 || perr != nil {
			override = pricing.Rates{}
		}
		if rates, ok := a.pricing.Resolve(row.Type, m.UpstreamID, override); ok {
			out.Priced, out.CostUSD = true, pricing.FormatUSD(rates.Cost(*usage))
		}
	}
	// Ids and the outcome only: replies and upstream messages are never logged.
	a.log.Info("model test", "user_id", user.ID, "model_id", m.ID, "status", out.Status)
	writeJSON(w, http.StatusOK, out)
	return nil
}

func testChat(ctx context.Context, p provider.Provider, model string, out *modelTestDTO) (*canonical.Usage, error) {
	limit := modelTestMaxTokens
	resp, err := p.Chat(ctx, &canonical.ChatRequest{Model: model, MaxTokens: &limit,
		Messages: []canonical.Message{{Role: canonical.RoleUser, Content: canonical.TextContent(modelTestPrompt)}}})
	if err != nil || resp == nil {
		return nil, orUnreadable(err)
	}
	if len(resp.Choices) > 0 {
		out.Reply = clipText(resp.Choices[0].Message.Content.Text())
	}
	if out.Reply == "" {
		out.Message = "The model answered with no text."
	}
	return resp.Usage, nil
}

func testEmbedding(ctx context.Context, p provider.Provider, model string, out *modelTestDTO) (*canonical.Usage, error) {
	e, ok := p.(provider.Embedder)
	if !ok {
		return nil, provider.ErrNotSupported
	}
	var req canonical.EmbeddingRequest
	body, err := json.Marshal(map[string]string{"model": model, "input": "ping"})
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, err
	}
	resp, err := e.Embed(ctx, &req)
	if err != nil || resp == nil || len(resp.Data) == 0 {
		return nil, orUnreadable(err)
	}
	var vector []float64
	if json.Unmarshal(resp.Data[0].Embedding, &vector) == nil && len(vector) > 0 {
		out.Reply = "A vector of " + strconv.Itoa(len(vector)) + " dimensions."
	}
	return resp.Usage, nil
}

func orUnreadable(err error) error {
	if err != nil {
		return err
	}
	return gwerr.New(gwerr.KindUpstream, 0, "", "")
}

func clipText(s string) string {
	if len(s) <= maxReplyBytes {
		return s
	}
	return strings.ToValidUTF8(s[:maxReplyBytes], "") + "..."
}

// providerError is the provider's own message for a rejected request, such as
// an unknown model. Other kinds can echo key fragments and give "", and so does
// a message that repeats part of a stored secret.
func providerError(err error, creds []provider.Credential) string {
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge == nil || ge.Kind != gwerr.KindBadRequest {
		return ""
	}
	msg := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, ge.Message)
	for _, c := range creds {
		if echoes(msg, c.Secret.Reveal()) {
			return ""
		}
	}
	return msg
}

// echoes reports whether msg repeats part of secret, or of one of its values
// when the secret is a JSON object.
func echoes(msg, secret string) bool {
	values := []string{secret}
	var fields map[string]any
	if json.Unmarshal([]byte(secret), &fields) == nil {
		values = values[:0]
		for _, v := range fields {
			if s, ok := v.(string); ok {
				values = append(values, s)
			}
		}
	}
	for _, v := range values {
		n := min(len(v), secretWindow)
		if n < 4 {
			continue
		}
		for i := 0; i+n <= len(v); i++ {
			if strings.Contains(msg, v[i:i+n]) {
				return true
			}
		}
	}
	return false
}
