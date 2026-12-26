package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

var _ provider.MessagesTokenCounter = (*Adapter)(nil)

// geoPrefixes mark cross-region inference profile ids.
var geoPrefixes = []string{"us-gov.", "us.", "eu.", "apac.", "global.", "jp.", "au."}

// CountMessagesTokens calls CountTokens with the InvokeModel form of the body.
// CountTokens takes a foundation model id, so a profile's region prefix is
// removed. Failures are not reported to the credential pool: a role without
// bedrock:CountTokens can still infer.
func (a *Adapter) CountMessagesTokens(ctx context.Context, req *provider.NativeRequest) (int, error) {
	invoke, err := rewriteMessagesBody(req.Body, req.Header)
	if err != nil {
		return 0, err
	}
	var fields map[string]json.RawMessage
	var thinking struct {
		Budget int `json:"budget_tokens"`
	}
	if err := json.Unmarshal(invoke, &fields); err != nil {
		return 0, badRequest("", "request body must be a JSON object")
	}
	_ = json.Unmarshal(fields["thinking"], &thinking) // absent means no budget
	// InvokeModel requires max_tokens, above any thinking budget.
	if fields["max_tokens"], err = json.Marshal(thinking.Budget + 1); err != nil {
		return 0, badRequest("", "request body cannot be encoded")
	}
	if invoke, err = json.Marshal(fields); err != nil {
		return 0, badRequest("", "request body cannot be encoded")
	}
	// []byte encodes as base64, which is what the blob field takes.
	body, err := json.Marshal(map[string]any{"input": map[string]any{"invokeModel": map[string]any{"body": invoke}}})
	if err != nil {
		return 0, badRequest("", "request body cannot be encoded")
	}
	model := req.Model
	for _, p := range geoPrefixes {
		if rest, ok := strings.CutPrefix(model, p); ok {
			model = rest
			break
		}
	}
	resp, _, err := a.sendRaw(ctx, model, "count-tokens", body, "application/json", nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		InputTokens *int `json:"inputTokens"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSuccessBody)).Decode(&out); err != nil || out.InputTokens == nil {
		return 0, gwerr.Wrap(gwerr.KindUpstream, errors.New("unreadable token count"))
	}
	return *out.InputTokens, nil
}
