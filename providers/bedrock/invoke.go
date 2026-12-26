package bedrock

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// bedrockAnthropicVersion is the anthropic_version Bedrock requires in the body.
const bedrockAnthropicVersion = "bedrock-2023-05-31"

// invokeBetas are the beta families InvokeModel accepts.
var invokeBetas = []string{"computer-use-", "token-efficient-tools-", "interleaved-thinking-", "output-128k-",
	"dev-full-thinking-", "context-1m-", "context-management-", "effort-", "tool-examples-",
	"tool-search-tool-", "fine-grained-tool-streaming-"}

func invokeAccepts(beta string) bool {
	return slices.ContainsFunc(invokeBetas, func(p string) bool { return strings.HasPrefix(beta, p) })
}

// rewriteMessagesBody turns an Anthropic Messages body into an InvokeModel
// body. It edits only top-level keys and keeps every other field byte for byte
// (apart from insignificant whitespace), so thinking signatures, cache_control
// and server tools survive:
//   - model and stream are removed (the URL and the endpoint carry them);
//   - anthropic_version is set to bedrock-2023-05-31 when absent;
//   - anthropic-beta header values are moved into the anthropic_beta array,
//     because Bedrock takes betas in the body. Values InvokeModel does not
//     accept are left out: it fails the whole call with "invalid beta flag".
func rewriteMessagesBody(body []byte, h http.Header) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, badRequest("", "request body must be a JSON object")
	}
	delete(fields, "model")
	delete(fields, "stream")
	if _, ok := fields["anthropic_version"]; !ok {
		fields["anthropic_version"] = json.RawMessage(`"` + bedrockAnthropicVersion + `"`)
	}
	var betas []string
	if raw, ok := fields["anthropic_beta"]; ok {
		if err := json.Unmarshal(raw, &betas); err != nil {
			return nil, badRequest("", "anthropic_beta must be an array of strings")
		}
	}
	for _, v := range h.Values("anthropic-beta") {
		for b := range strings.SplitSeq(v, ",") {
			if b = strings.TrimSpace(b); invokeAccepts(b) && !slices.Contains(betas, b) {
				betas = append(betas, b)
			}
		}
	}
	if len(betas) > 0 {
		b, _ := json.Marshal(betas)
		fields["anthropic_beta"] = b
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return nil, badRequest("", "request body cannot be encoded")
	}
	return out, nil
}

// Messages sends an Anthropic Messages body through InvokeModel and returns the
// Anthropic reply as is.
func (a *Adapter) Messages(ctx context.Context, req *provider.NativeRequest) (*provider.NativeResponse, error) {
	body, err := rewriteMessagesBody(req.Body, req.Header)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.sendRaw(ctx, req.Model, "invoke", body, "application/json", nil)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := readSuccessBody(ctx, resp.Body)
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	a.report(credID, nil)
	var parsed struct {
		Usage *anthropicUsage `json:"usage"`
	}
	out := &provider.NativeResponse{
		Status: resp.StatusCode,
		Header: http.Header{"Content-Type": []string{"application/json"}},
		Body:   raw,
	}
	if json.Unmarshal(raw, &parsed) == nil && parsed.Usage != nil {
		out.Usage = parsed.Usage.canonical()
	}
	return out, nil
}

// MessagesStream opens invoke-with-response-stream and re-frames the Anthropic
// events it carries as SSE text for the /v1/messages client. It reads the
// first frame before returning, so open-time failures are returned here.
func (a *Adapter) MessagesStream(ctx context.Context, req *provider.NativeRequest) (provider.NativeStream, error) {
	body, err := rewriteMessagesBody(req.Body, req.Header)
	if err != nil {
		return nil, err
	}
	resp, credID, err := a.sendRaw(ctx, req.Model, "invoke-with-response-stream", body, "application/vnd.amazon.eventstream", nil) //nolint:bodyclose // closed by sseStream.Close or below
	if err != nil {
		a.report(credID, err)
		return nil, err
	}
	st := &sseStream{fr: newFrameReader(resp.Body)}
	if perr := st.prime(); perr != nil {
		_ = st.Close()
		if cerr := ctx.Err(); cerr != nil {
			perr = cerr
		}
		a.report(credID, perr)
		return nil, perr
	}
	a.report(credID, nil)
	return st, nil
}

// sseStream implements provider.NativeStream over InvokeModelWithResponseStream.
type sseStream struct {
	fr      *frameReader
	buf     bytes.Buffer
	usage   anthropicUsage
	sawUse  bool
	stopped bool // message_stop seen
	done    bool

	closeOnce sync.Once
	closeErr  error
}

var _ provider.NativeStream = (*sseStream)(nil)

func (s *sseStream) prime() error {
	for s.buf.Len() == 0 {
		if err := s.fill(); err != nil {
			if errors.Is(err, io.EOF) {
				return errTruncated()
			}
			return err
		}
	}
	return nil
}

// Read yields SSE bytes. After a mid-stream failure it yields one Anthropic
// "error" event and then io.EOF; the failure is never retried.
func (s *sseStream) Read(p []byte) (int, error) {
	for s.buf.Len() == 0 {
		if s.done {
			return 0, io.EOF
		}
		if err := s.fill(); err != nil {
			s.done = true
			if !errors.Is(err, io.EOF) {
				s.writeError(err)
			} else if !s.stopped {
				s.writeError(errTruncated())
			}
		}
	}
	return s.buf.Read(p)
}

// Usage returns the usage seen so far; valid after Read returns EOF or an error.
func (s *sseStream) Usage() *canonical.Usage {
	if !s.sawUse {
		return nil
	}
	return s.usage.canonical()
}

// Close releases the connection. It is safe to call more than once.
func (s *sseStream) Close() error {
	s.closeOnce.Do(func() { s.closeErr = s.fr.close() })
	return s.closeErr
}

// fill reads one frame and appends its SSE text to buf.
func (s *sseStream) fill() error {
	fr, err := s.fr.next()
	if err != nil {
		return err
	}
	if fr.kind != frameEvent {
		return exceptionError(fr.typ, fr.payload)
	}
	if fr.typ != "chunk" {
		return nil
	}
	var c struct {
		Bytes []byte `json:"bytes"` // base64 in JSON
	}
	if err := json.Unmarshal(fr.payload, &c); err != nil {
		return gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable stream chunk"))
	}
	var ev struct {
		Type    string `json:"type"`
		Message *struct {
			Usage *anthropicUsage `json:"usage"`
		} `json:"message"`
		Usage *anthropicUsage `json:"usage"`
	}
	if err := json.Unmarshal(c.Bytes, &ev); err != nil || ev.Type == "" {
		return gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable stream event"))
	}
	switch ev.Type {
	case "message_start":
		if ev.Message != nil && ev.Message.Usage != nil {
			s.addUsage(*ev.Message.Usage)
		}
	case "message_delta":
		if ev.Usage != nil {
			s.addUsage(*ev.Usage)
		}
	case "message_stop":
		s.stopped = true
	}
	fmt.Fprintf(&s.buf, "event: %s\ndata: %s\n\n", ev.Type, c.Bytes)
	return nil
}

func (s *sseStream) addUsage(u anthropicUsage) {
	s.usage = s.usage.merge(u)
	s.sawUse = true
}

// writeError appends an Anthropic-format error event.
func (s *sseStream) writeError(err error) {
	typ, msg := "api_error", "upstream stream failed"
	var ge *gwerr.Error
	if errors.As(err, &ge) {
		switch ge.Kind {
		case gwerr.KindQuota:
			typ = "rate_limit_error"
		case gwerr.KindBadRequest:
			typ = "invalid_request_error"
		case gwerr.KindAuth:
			typ = "authentication_error"
		case gwerr.KindRetryable:
			typ = "overloaded_error"
		}
		msg = ge.Message
	}
	type errBody struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	b, _ := json.Marshal(struct {
		Type  string  `json:"type"`
		Error errBody `json:"error"`
	}{"error", errBody{typ, msg}})
	fmt.Fprintf(&s.buf, "event: error\ndata: %s\n\n", b)
}
