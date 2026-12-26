package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/internal/nativesse"
)

var (
	_ provider.MessagesNative       = (*Adapter)(nil)
	_ provider.MessagesTokenCounter = (*Adapter)(nil)
)

// CountMessagesTokens asks the token counting endpoint.
func (a *Adapter) CountMessagesTokens(ctx context.Context, req *provider.NativeRequest) (int, error) {
	body, err := nativesse.Rewrite(req.Body, func(f map[string]json.RawMessage) {
		f["model"] = nativesse.String(req.Model)
	})
	if err != nil {
		return 0, err
	}
	resp, _, err := a.sendWith(ctx, http.MethodPost, "/v1/messages/count_tokens", body, "application/json", a.nativeHeaders(req.Header))
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		InputTokens *int `json:"input_tokens"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSuccessBody)).Decode(&out); err != nil || out.InputTokens == nil {
		return 0, gwerr.Wrap(gwerr.KindUpstream, errors.New("unreadable token count"))
	}
	return *out.InputTokens, nil
}

// nativeHeaders are the only client headers forwarded: anthropic-version
// replaces the configured one, and anthropic-beta is added to the configured
// betas.
func (a *Adapter) nativeHeaders(h http.Header) http.Header {
	out := http.Header{}
	if v := h.Get("anthropic-version"); v != "" {
		out.Set("anthropic-version", v)
	}
	betas := h.Values("anthropic-beta")
	if len(betas) > 0 {
		if a.settings.Beta != "" {
			betas = append([]string{a.settings.Beta}, betas...)
		}
		out.Set("anthropic-beta", strings.Join(betas, ","))
	}
	return out
}

func (a *Adapter) sendMessages(ctx context.Context, req *provider.NativeRequest, stream bool, accept string) (*http.Response, string, error) {
	body, err := nativesse.Rewrite(req.Body, func(f map[string]json.RawMessage) {
		f["model"] = nativesse.String(req.Model)
		f["stream"] = json.RawMessage(strconv.FormatBool(stream))
	})
	if err != nil {
		return nil, "", err
	}
	return a.sendWith(ctx, http.MethodPost, "/v1/messages", body, accept, a.nativeHeaders(req.Header))
}

// Messages forwards an Anthropic Messages body and returns the reply as is.
func (a *Adapter) Messages(ctx context.Context, req *provider.NativeRequest) (*provider.NativeResponse, error) {
	resp, credID, err := a.sendMessages(ctx, req, false, "application/json")
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSuccessBody+1))
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			a.report(credID, cerr)
			return nil, cerr
		}
		err = gwerr.FromTransport(err)
	} else if len(raw) > maxSuccessBody {
		err = gwerr.Wrap(gwerr.KindUpstream, errors.New("response body exceeds the size limit"))
	}
	a.report(credID, err)
	if err != nil {
		return nil, err
	}
	return &provider.NativeResponse{
		Status: resp.StatusCode,
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   raw,
		Usage:  UsageFromMessage(raw),
	}, nil
}

// MessagesStream forwards the body with stream:true and passes the SSE reply
// through. An error frame first is returned here, before any byte reaches the
// client.
func (a *Adapter) MessagesStream(ctx context.Context, req *provider.NativeRequest) (provider.NativeStream, error) {
	resp, credID, err := a.sendMessages(ctx, req, true, "text/event-stream") //nolint:bodyclose // closed by the stream
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st, err := nativesse.Open(resp.Body, nativesse.Tap{
		Error: func(data []byte) *gwerr.Error {
			if !ParseAnthropicError(data) {
				return nil
			}
			return streamError(data)
		},
		Usage: UsageFromMessage,
	})
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			err = cerr
		}
		a.report(credID, err)
		return nil, err
	}
	a.report(credID, nil)
	return st, nil
}
