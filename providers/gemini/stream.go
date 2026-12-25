package gemini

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

// eventStream decodes Gemini SSE frames into canonical events. Frames are
// partial GenerateContentResponse objects with no event name and no
// terminator: the stream ends when the body does, and a clean end needs a
// finish reason. It is single-consumer.
type eventStream struct {
	body      io.ReadCloser
	r         *sse.Reader
	pending   []canonical.Event
	started   bool
	sawFinish bool
	usage     wireUsage
	calls     map[int]int // choice -> function calls seen so far
	err       error       // sticky: io.EOF or a *gwerr.Error
	closeOnce sync.Once
}

var _ canonical.Stream = (*eventStream)(nil)

func newEventStream(body io.ReadCloser) *eventStream {
	return &eventStream{body: body, r: sse.NewReader(body, maxFrame), calls: map[int]int{}}
}

func (s *eventStream) emit(e canonical.Event) { s.pending = append(s.pending, e) }

// prime fills until at least one event is queued, so an error frame (or an
// empty body) before any event is an open-phase error.
func (s *eventStream) prime() error {
	for len(s.pending) == 0 {
		if err := s.fill(); err != nil {
			return err
		}
	}
	return nil
}

// fill reads one frame and queues its events. It returns io.EOF after a clean
// end and a *gwerr.Error for any failure.
func (s *eventStream) fill() error {
	frame, err := s.r.Next()
	if err != nil {
		switch {
		case errors.Is(err, io.EOF):
			if s.sawFinish {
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
	var w wireResponse
	if err := json.Unmarshal(frame.Data, &w); err != nil {
		return gwerr.Wrap(gwerr.KindUpstream, errors.New("decode stream frame failed"))
	}
	if w.Error != nil {
		return streamError(frame.Data)
	}
	if !s.started {
		s.started = true
		s.emit(canonical.Event{Type: canonical.EventStart, ID: w.ResponseID, Model: w.ModelVersion})
	}
	for i, c := range w.Candidates {
		idx := i
		if c.Index != nil {
			idx = *c.Index
		}
		if err := s.candidate(idx, c); err != nil {
			return err
		}
	}
	if len(w.Candidates) == 0 && w.PromptFeedback != nil && w.PromptFeedback.BlockReason != "" {
		s.sawFinish = true
		s.emit(canonical.Event{Type: canonical.EventFinish, FinishReason: canonical.FinishContentFilter})
	}
	if w.UsageMetadata != nil && *w.UsageMetadata != s.usage {
		s.usage = *w.UsageMetadata
		s.emit(canonical.Event{Type: canonical.EventUsage, Usage: s.usage.canonical()})
	}
	return nil
}

func (s *eventStream) candidate(idx int, c wireCandidate) error {
	if c.Content != nil {
		for _, p := range c.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				args, err := compactArgs(p.FunctionCall.Args)
				if err != nil {
					return gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable functionCall args"))
				}
				if p.ThoughtSignature != "" {
					s.emit(canonical.Event{Type: canonical.EventDelta, Choice: idx, Delta: canonical.Delta{ReasoningSignature: p.ThoughtSignature}})
				}
				n := s.calls[idx]
				s.calls[idx] = n + 1
				s.emit(canonical.Event{Type: canonical.EventDelta, Choice: idx, Delta: canonical.Delta{
					ToolCall: &canonical.ToolCallDelta{Index: n, ID: toolCallID(n), Name: p.FunctionCall.Name, Arguments: args},
				}})
			case p.Thought:
				if p.Text != nil && *p.Text != "" {
					s.emit(canonical.Event{Type: canonical.EventDelta, Choice: idx, Delta: canonical.Delta{Reasoning: *p.Text}})
				}
				if p.ThoughtSignature != "" {
					s.emit(canonical.Event{Type: canonical.EventDelta, Choice: idx, Delta: canonical.Delta{ReasoningSignature: p.ThoughtSignature}})
				}
			default:
				if p.Text != nil && *p.Text != "" {
					s.emit(canonical.Event{Type: canonical.EventDelta, Choice: idx, Delta: canonical.Delta{Text: *p.Text}})
				}
				if p.ThoughtSignature != "" {
					s.emit(canonical.Event{Type: canonical.EventDelta, Choice: idx, Delta: canonical.Delta{ReasoningSignature: p.ThoughtSignature}})
				}
			}
		}
	}
	if c.FinishReason != "" {
		s.sawFinish = true
		s.emit(canonical.Event{Type: canonical.EventFinish, Choice: idx, FinishReason: finishReason(c.FinishReason, s.calls[idx] > 0)})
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
