package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
	"github.com/zapway/zapway/providers/internal/nativesse"
)

// The Responses passthrough (D1) lives here so OpenAI and Azure OpenAI share
// it. The method names differ from provider.ResponsesNative on purpose: a
// generic OpenAI-compatible server is not assumed to speak /v1/responses.

func (a *Adapter) sendResponses(ctx context.Context, path string, req *provider.NativeRequest, stream bool, accept string) (*http.Response, string, error) {
	body, err := nativesse.Rewrite(req.Body, func(f map[string]json.RawMessage) {
		f["model"] = nativesse.String(req.Model)
		f["stream"] = json.RawMessage(strconv.FormatBool(stream))
	})
	if err != nil {
		return nil, "", err
	}
	return a.send(ctx, http.MethodPost, path, body, accept)
}

// ForwardResponses posts a Responses body to path and returns the reply as is.
func (a *Adapter) ForwardResponses(ctx context.Context, path string, req *provider.NativeRequest) (*provider.NativeResponse, error) {
	resp, credID, err := a.sendResponses(ctx, path, req, false, "application/json")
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
		Usage:  responsesUsage(raw),
	}, nil
}

// ForwardResponsesStream is ForwardResponses with stream:true, passing the SSE
// reply through.
func (a *Adapter) ForwardResponsesStream(ctx context.Context, path string, req *provider.NativeRequest) (provider.NativeStream, error) {
	resp, credID, err := a.sendResponses(ctx, path, req, true, "text/event-stream") //nolint:bodyclose // closed by the stream
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st, err := nativesse.Open(resp.Body, nativesse.Tap{
		Error: responsesError,
		Usage: responsesUsage,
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

// responsesError classifies an "error" or "response.failed" event, or returns
// nil for any other data.
func responsesError(data []byte) *gwerr.Error {
	type detail struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	var e struct {
		Type string `json:"type"`
		detail
		Response struct {
			Error detail `json:"error"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &e) != nil {
		return nil
	}
	d := e.detail
	switch e.Type {
	case "error":
	case "response.failed":
		d = e.Response.Error
	default:
		return nil
	}
	return gwerr.New(kindForStreamCode(d.Code), 0, d.Code, d.Message)
}

// responsesUsage reads usage from a Responses body, or from a stream event
// that carries the response object.
func responsesUsage(raw []byte) *canonical.Usage {
	type usage struct {
		Input        int `json:"input_tokens"`
		Output       int `json:"output_tokens"`
		Total        int `json:"total_tokens"`
		InputDetails struct {
			Cached int `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		OutputDetails struct {
			Reasoning int `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
	var p struct {
		Usage    *usage `json:"usage"`
		Response *struct {
			Usage *usage `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	u := p.Usage
	if u == nil && p.Response != nil {
		u = p.Response.Usage
	}
	if u == nil {
		return nil
	}
	return &canonical.Usage{
		PromptTokens:     u.Input,
		CompletionTokens: u.Output,
		TotalTokens:      max(u.Total, u.Input+u.Output),
		CachedTokens:     u.InputDetails.Cached,
		ReasoningTokens:  u.OutputDetails.Reasoning,
	}
}
