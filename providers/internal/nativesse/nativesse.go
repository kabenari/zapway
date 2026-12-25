// Package nativesse is the pass-through stream behind the native (D1) paths
// that reach their upstream over plain SSE. Bytes are never changed.
package nativesse

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

// maxFrame caps the first frame and any one line held for the usage tap. A
// Responses event can carry the whole response, so it is generous.
const maxFrame = 16 << 20

// Tap reads the protocol out of the frames as they pass.
type Tap struct {
	// Error returns the error a frame's data carries, or nil. It is applied to
	// the first frame only, so that failure can still fall back.
	Error func(data []byte) *gwerr.Error
	// Usage returns the usage one data line carries, or nil.
	Usage func(data []byte) *canonical.Usage
}

// Stream implements provider.NativeStream. It is single-consumer. A transport
// failure or early end surfaces to the reader; the gateway owns the client's
// error frame.
type Stream struct {
	body io.ReadCloser
	tap  Tap

	pre  bytes.Buffer // bytes read while priming
	perr error        // the read error that followed pre
	line []byte       // partial line carried between reads
	skip bool         // the current line exceeded maxFrame

	usage *canonical.Usage

	closeOnce sync.Once
	closeErr  error
}

var _ provider.NativeStream = (*Stream)(nil)

// Open reads the first complete frame. An error frame, or a body that ends
// before a frame, is returned here and the body is closed.
func Open(body io.ReadCloser, tap Tap) (*Stream, error) {
	s := &Stream{body: body, tap: tap}
	if err := s.prime(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Stream) prime() error {
	buf := make([]byte, 4096)
	for {
		if data, ok := firstData(s.pre.Bytes()); ok {
			if s.tap.Error != nil {
				if err := s.tap.Error(data); err != nil {
					return err
				}
			}
			s.observe(s.pre.Bytes())
			return nil
		}
		if s.perr != nil {
			err := s.perr
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return gwerr.FromTransport(err)
		}
		if s.pre.Len() > maxFrame {
			return gwerr.Wrap(gwerr.KindUpstream, errors.New("first stream frame exceeds the size limit"))
		}
		n, err := s.body.Read(buf)
		s.pre.Write(buf[:n])
		s.perr = err
	}
}

// firstData returns the data of the first complete frame that has any.
func firstData(b []byte) ([]byte, bool) {
	var data []byte
	have := false
	for {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return nil, false
		}
		line := bytes.TrimRight(b[:i], "\r")
		b = b[i+1:]
		if len(line) == 0 {
			if have {
				return data, true
			}
			continue
		}
		if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, bytes.TrimPrefix(rest, []byte(" "))...)
			have = true
		}
	}
}

// Read yields the upstream bytes unmodified.
func (s *Stream) Read(p []byte) (int, error) {
	if s.pre.Len() > 0 {
		return s.pre.Read(p)
	}
	if s.perr != nil {
		return 0, s.perr
	}
	n, err := s.body.Read(p)
	s.observe(p[:n])
	return n, err
}

// observe splits b into lines and takes usage from the data lines.
func (s *Stream) observe(b []byte) {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if !s.skip {
				s.line = append(s.line, b...)
				if len(s.line) > maxFrame {
					s.line, s.skip = nil, true
				}
			}
			return
		}
		if !s.skip {
			s.line = append(s.line, b[:i]...)
			if rest, ok := bytes.CutPrefix(s.line, []byte("data:")); ok {
				s.merge(s.tap.Usage(bytes.TrimSpace(rest)))
			}
		}
		s.line, s.skip = s.line[:0], false
		b = b[i+1:]
	}
}

// merge keeps the larger of each counter: stream usage is cumulative.
func (s *Stream) merge(u *canonical.Usage) {
	if u == nil {
		return
	}
	if s.usage == nil {
		s.usage = u
		return
	}
	m := s.usage
	m.PromptTokens = max(m.PromptTokens, u.PromptTokens)
	m.CompletionTokens = max(m.CompletionTokens, u.CompletionTokens)
	m.CachedTokens = max(m.CachedTokens, u.CachedTokens)
	m.CacheCreationTokens = max(m.CacheCreationTokens, u.CacheCreationTokens)
	m.ReasoningTokens = max(m.ReasoningTokens, u.ReasoningTokens)
	m.TotalTokens = max(u.TotalTokens, m.PromptTokens+m.CompletionTokens)
}

// Usage returns a copy of the usage seen so far.
func (s *Stream) Usage() *canonical.Usage {
	if s.usage == nil {
		return nil
	}
	u := *s.usage
	return &u
}

// Close releases the connection. It is safe to call more than once.
func (s *Stream) Close() error {
	s.closeOnce.Do(func() { s.closeErr = s.body.Close() })
	return s.closeErr
}

// Rewrite decodes body as a JSON object, lets edit change its top-level keys
// and encodes it again. Untouched values keep their content; only
// insignificant whitespace and key order change, and duplicate top-level keys
// collapse, so the upstream sees the values the gateway checked.
func Rewrite(body []byte, edit func(map[string]json.RawMessage)) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, &gwerr.Error{Kind: gwerr.KindBadRequest, Message: "request body must be a JSON object"}
	}
	edit(fields)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(fields); err != nil {
		return nil, &gwerr.Error{Kind: gwerr.KindBadRequest, Message: "request body cannot be encoded"}
	}
	return bytes.TrimRight(out.Bytes(), "\n"), nil
}

// String encodes s as a JSON string value for Rewrite.
func String(s string) json.RawMessage {
	b, _ := json.Marshal(s) // a string always marshals
	return b
}
