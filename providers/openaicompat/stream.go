package openaicompat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// maxFrame caps one SSE frame. Tool-call chunks can be large, so the cap is
// generous, but a server cannot grow memory without bound.
const maxFrame = 1 << 20

var errFrameTooLarge = errors.New("sse frame exceeds the size limit")

// wireChunk is one streamed chat.completion.chunk.
type wireChunk struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Error   json.RawMessage `json:"error"`
	Usage   *wireUsage      `json:"usage"`
	Choices []struct {
		Index        *int    `json:"index"`
		FinishReason *string `json:"finish_reason"`
		Delta        struct {
			Role             canonical.Role `json:"role"`
			Content          string         `json:"content"`
			ReasoningContent string         `json:"reasoning_content"`
			Reasoning        string         `json:"reasoning"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
}

// sseStream decodes OpenAI SSE chunks into canonical events. It is
// single-consumer.
type sseStream struct {
	body      io.ReadCloser
	r         *bufio.Reader
	pending   []canonical.Event
	started   bool
	sawFinish bool
	err       error // sticky: io.EOF or a *gwerr.Error
	closeOnce sync.Once
}

var _ canonical.Stream = (*sseStream)(nil)

func newSSEStream(body io.ReadCloser) *sseStream {
	return &sseStream{body: body, r: bufio.NewReaderSize(body, 64<<10)}
}

// readLine returns one line without its terminator, failing once it exceeds max.
func (s *sseStream) readLine(max int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := s.r.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > max {
			return nil, errFrameTooLarge
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if len(line) > 0 && errors.Is(err, io.EOF) {
				return bytes.TrimRight(line, "\r\n"), nil
			}
			return nil, err
		}
		return bytes.TrimRight(line, "\r\n"), nil
	}
}

// readFrame returns the joined data of the next frame. Comment lines and the
// event, id and retry fields are ignored. At end of input a partly read frame
// is returned first, then io.EOF.
func (s *sseStream) readFrame() ([]byte, error) {
	var data []byte
	have := false
	for {
		line, err := s.readLine(maxFrame)
		if err != nil {
			if errors.Is(err, io.EOF) && have {
				return data, nil
			}
			return nil, err
		}
		if len(line) == 0 {
			if have {
				return data, nil
			}
			continue
		}
		rest, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue // ":" keep-alives, event:, id:, retry:
		}
		rest = bytes.TrimPrefix(rest, []byte(" "))
		if have {
			data = append(data, '\n')
		}
		data = append(data, rest...)
		have = true
		if len(data) > maxFrame {
			return nil, errFrameTooLarge
		}
	}
}

// fill reads one frame and queues its events. It returns io.EOF after
// [DONE] or a clean end, and a *gwerr.Error for any failure. The caller owns
// stickiness.
func (s *sseStream) fill() error {
	frame, err := s.readFrame()
	if err != nil {
		if errors.Is(err, io.EOF) {
			if s.sawFinish {
				return io.EOF
			}
			return gwerr.FromTransport(io.ErrUnexpectedEOF)
		}
		if errors.Is(err, errFrameTooLarge) {
			return gwerr.Wrap(gwerr.KindUpstream, err)
		}
		return gwerr.FromTransport(err)
	}
	if bytes.Equal(bytes.TrimSpace(frame), []byte("[DONE]")) {
		return io.EOF
	}
	var ch wireChunk
	if err := json.Unmarshal(frame, &ch); err != nil {
		return gwerr.Wrap(gwerr.KindUpstream, fmt.Errorf("decode stream frame: %w", err))
	}
	if e := bytes.TrimSpace(ch.Error); len(e) > 0 && !bytes.Equal(e, []byte("null")) {
		return streamError(frame)
	}
	// Azure opens a stream with a header chunk that has an empty id and model,
	// no choices and no usage (only prompt_filter_results). Starting there would
	// put an empty id and model on the stream, so wait for a chunk with content.
	headerOnly := ch.ID == "" && ch.Model == "" && len(ch.Choices) == 0 && ch.Usage == nil
	if !s.started && !headerOnly {
		s.started = true
		s.pending = append(s.pending, canonical.Event{Type: canonical.EventStart, ID: ch.ID, Model: ch.Model})
	}
	for i, c := range ch.Choices {
		idx := i
		if c.Index != nil {
			idx = *c.Index
		}
		d := c.Delta
		reasoning := d.ReasoningContent
		if reasoning == "" {
			reasoning = d.Reasoning
		}
		if d.Role != "" || d.Content != "" || reasoning != "" {
			s.pending = append(s.pending, canonical.Event{
				Type: canonical.EventDelta, Choice: idx,
				Delta: canonical.Delta{Role: d.Role, Text: d.Content, Reasoning: reasoning},
			})
		}
		for j, tc := range d.ToolCalls {
			ti := j
			if tc.Index != nil {
				ti = *tc.Index
			}
			s.pending = append(s.pending, canonical.Event{
				Type: canonical.EventDelta, Choice: idx,
				Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{
					Index: ti, ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments,
				}},
			})
		}
		if c.FinishReason != nil && *c.FinishReason != "" {
			s.sawFinish = true
			s.pending = append(s.pending, canonical.Event{
				Type: canonical.EventFinish, Choice: idx,
				FinishReason: normaliseFinish(canonical.FinishReason(*c.FinishReason)),
			})
		}
	}
	if ch.Usage != nil {
		s.pending = append(s.pending, canonical.Event{Type: canonical.EventUsage, Usage: ch.Usage.canonical()})
	}
	return nil
}

// Next returns the next event, io.EOF after the last, or a mid-stream error.
func (s *sseStream) Next(ctx context.Context) (canonical.Event, error) {
	for {
		if err := ctx.Err(); err != nil {
			return canonical.Event{}, err
		}
		if len(s.pending) > 0 {
			ev := s.pending[0]
			s.pending = s.pending[1:]
			return ev, nil
		}
		if s.err != nil {
			return canonical.Event{}, s.err
		}
		if err := s.fill(); err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return canonical.Event{}, cerr
			}
			s.err = err
		}
	}
}

// Close releases the connection. It is idempotent.
func (s *sseStream) Close() error {
	var err error
	s.closeOnce.Do(func() { err = s.body.Close() })
	return err
}
