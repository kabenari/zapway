package gemini

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/internal/rest"
	"github.com/zapway/zapway/providers/internal/systemone"
)

var _ provider.Decider = (*Adapter)(nil)

// Decide answers req's questions with POST {version}/decisions.
func (a *Adapter) Decide(ctx context.Context, req *canonical.DecisionRequest) (*canonical.DecisionResponse, error) {
	// The Decisions API is documented on v1beta only, whatever chat uses.
	const path = "/v1beta/decisions"
	body, err := buildDecision(req)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.send(ctx, http.MethodPost, path, body, "application/json")
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSuccessBody+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		terr := gwerr.FromTransport(err)
		a.report(credID, terr)
		return nil, terr
	}
	out, err := decodeDecision(req, raw)
	a.report(credID, err)
	return out, err
}

func buildDecision(req *canonical.DecisionRequest) ([]byte, error) {
	if err := systemone.Check(req); err != nil {
		return nil, err
	}
	parts, err := systemone.Input(req.Input)
	if err != nil {
		return nil, err
	}
	blocks := make([]map[string]string, 0, len(parts))
	for _, p := range parts {
		if p.Type == "input_text" {
			// Adjacent text blocks are joined with nothing between them.
			if n := len(blocks); n > 0 && blocks[n-1]["type"] == "text" {
				blocks[n-1]["text"] += "\n" + p.Text
				continue
			}
			blocks = append(blocks, map[string]string{"type": "text", "text": p.Text})
			continue
		}
		// Gemini needs the media type, which only an inline data URL states.
		encoded, ok := strings.CutPrefix(p.ImageURL, "data:")
		mime, data, found := strings.Cut(encoded, ";base64,")
		if !ok || !found || mime == "" {
			return nil, rest.Unsupported("This provider accepts images as base64 data URLs only.")
		}
		blocks = append(blocks, map[string]string{"type": "image", "mime_type": mime, "data": data})
	}
	questions, err := systemone.Questions(req)
	if err != nil {
		return nil, err
	}
	var input any = blocks
	if len(blocks) == 1 && blocks[0]["type"] == "text" {
		input = blocks[0]["text"]
	}
	body, err := json.Marshal(map[string]any{"model": req.Model, "input": input, "questions": questions})
	if err != nil {
		return nil, rest.Unsupported("The request could not be encoded.")
	}
	return body, nil
}

func decodeDecision(req *canonical.DecisionRequest, raw []byte) (*canonical.DecisionResponse, error) {
	var out struct {
		Answers  map[string]systemone.Answer `json:"answers"`
		Feedback *struct {
			BlockReason string `json:"block_reason"`
		} `json:"prompt_feedback"`
		Usage *struct {
			Input  int `json:"total_input_tokens"`
			Output int `json:"total_output_tokens"`
			Total  int `json:"total_tokens"`
			Cached int `json:"total_cached_tokens"`
		} `json:"usage"`
	}
	if len(raw) > maxSuccessBody || json.Unmarshal(raw, &out) != nil {
		return nil, rest.Unreadable()
	}
	res := &canonical.DecisionResponse{Model: req.Model}
	if out.Feedback != nil && out.Feedback.BlockReason != "" {
		for _, q := range req.Questions {
			res.Answers = append(res.Answers, canonical.DecisionAnswer{Type: canonical.DecisionRefusal, Name: systemone.Name(q)})
		}
	} else {
		var err error
		if res.Answers, err = systemone.Answers(req, out.Answers); err != nil {
			return nil, err
		}
	}
	if u := out.Usage; u != nil {
		res.Usage = &canonical.Usage{PromptTokens: u.Input, CompletionTokens: u.Output, TotalTokens: u.Total, CachedTokens: u.Cached}
	}
	return res, nil
}
