package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/providers/internal/sse"
)

// maxFrame caps one SSE frame so a server cannot grow memory without bound.
const maxFrame = 1 << 20

type wireStreamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		ID    string    `json:"id"`
		Model string    `json:"model"`
		Usage wireUsage `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Name string `json:"name"`
		Text string `json:"text"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *wireUsage `json:"usage"`
}

// eventStream decodes Anthropic SSE events into canonical events. It is
// single-consumer.
type eventStream struct {
	body      io.ReadCloser
	r         *sse.Reader
	pending   []canonical.Event
	started   bool
	sawStop   bool
	usage     wireUsage
	toolOrd   map[int]int // content block index -> tool call ordinal
	err       error       // sticky: io.EOF or a *gwerr.Error
	closeOnce sync.Once
}

var _ canonical.Stream = (*eventStream)(nil)

func newEventStream(body io.ReadCloser) *eventStream {
	return &eventStream{body: body, r: sse.NewReader(body, maxFrame), toolOrd: map[int]int{}}
}

func (s *eventStream) emit(e canonical.Event) { s.pending = append(s.pending, e) }

// start queues the EventStart once, so the first event is always a start even
// when a server omits message_start.
func (s *eventStream) start(id, model string) {
	if !s.started {
		s.started = true
		s.emit(canonical.Event{Type: canonical.EventStart, ID: id, Model: model})
	}
}

// prime fills until at least one event is queued or the stream ends, so a
// leading ping does not hide an error frame behind the open phase.
func (s *eventStream) prime() error {
	for len(s.pending) == 0 {
		if err := s.fill(); err != nil {
			return err
		}
	}
	return nil
}

// fill reads one frame and queues its events. It returns io.EOF after
// message_stop and a *gwerr.Error for any failure.
func (s *eventStream) fill() error {
	frame, err := s.r.Next()
	if err != nil {
		switch {
		case errors.Is(err, io.EOF):
			if s.sawStop {
				return io.EOF
			}
			return gwerr.FromTransport(io.ErrUnexpectedEOF)
		case errors.Is(err, sse.ErrFrameTooLarge):
			return gwerr.Wrap(gwerr.KindUpstream, err)
		}
		return gwerr.FromTransport(err)
	}
	if len(frame.Data) == 0 {
		return nil
	}
	var ev wireStreamEvent
	if err := json.Unmarshal(frame.Data, &ev); err != nil {
		return gwerr.Wrap(gwerr.KindUpstream, errors.New("decode stream frame failed"))
	}
	typ := ev.Type
	if typ == "" {
		typ = frame.Event
	}
	switch typ {
	case "message_start":
		s.start(ev.Message.ID, ev.Message.Model)
		s.usage = s.usage.merge(ev.Message.Usage)
		s.emit(canonical.Event{Type: canonical.EventUsage, Usage: s.usage.canonical()})
	case "content_block_start":
		s.start("", "")
		switch ev.ContentBlock.Type {
		case "text":
			if ev.ContentBlock.Text != "" {
				s.emit(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{Text: ev.ContentBlock.Text}})
			}
		case "tool_use":
			ord := len(s.toolOrd)
			s.toolOrd[ev.Index] = ord
			s.emit(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{
				ToolCall: &canonical.ToolCallDelta{Index: ord, ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name},
			}})
		}
	case "content_block_delta":
		s.start("", "")
		d := ev.Delta
		switch d.Type {
		case "text_delta":
			if d.Text != "" {
				s.emit(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{Text: d.Text}})
			}
		case "thinking_delta":
			if d.Thinking != "" {
				s.emit(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{Reasoning: d.Thinking}})
			}
		case "signature_delta":
			if d.Signature != "" {
				s.emit(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{ReasoningSignature: d.Signature}})
			}
		case "input_json_delta":
			if ord, ok := s.toolOrd[ev.Index]; ok && d.PartialJSON != "" {
				s.emit(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{
					ToolCall: &canonical.ToolCallDelta{Index: ord, Arguments: d.PartialJSON},
				}})
			}
		}
	case "message_delta":
		s.start("", "")
		if ev.Delta.StopReason != "" {
			s.emit(canonical.Event{Type: canonical.EventFinish, FinishReason: finishReason(ev.Delta.StopReason)})
		}
		if ev.Usage != nil {
			s.usage = s.usage.merge(*ev.Usage)
		}
		s.emit(canonical.Event{Type: canonical.EventUsage, Usage: s.usage.canonical()})
	case "message_stop":
		s.sawStop = true
		return io.EOF
	case "error":
		return streamError(frame.Data)
	case "ping", "content_block_stop":
	default:
		// Unknown event types are ignored so new API features do not break streams.
	}
	return nil
}

// Next returns the next event, io.EOF after the last, or a mid-stream error.
func (s *eventStream) Next(ctx context.Context) (canonical.Event, error) {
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
func (s *eventStream) Close() error {
	var err error
	s.closeOnce.Do(func() { err = s.body.Close() })
	return err
}
