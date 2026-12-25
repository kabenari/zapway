package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// converseStream turns ConverseStream eventstream frames into canonical events.
type converseStream struct {
	fr      *frameReader
	id      string
	model   string
	pending []canonical.Event
	tools   map[int]int // contentBlockIndex -> tool call index, in first-seen order
	stopped bool        // messageStop seen
	err     error       // sticky; io.EOF after a clean end

	closeOnce sync.Once
	closeErr  error
}

var _ canonical.Stream = (*converseStream)(nil)

func newConverseStream(body io.ReadCloser, id, model string) *converseStream {
	return &converseStream{fr: newFrameReader(body), id: id, model: model, tools: map[int]int{}}
}

// prime reads frames until one event is queued, so an open-time failure (an
// exception as the first frame) is returned by ChatStream, not by Next.
func (s *converseStream) prime() error {
	for len(s.pending) == 0 {
		if err := s.fill(); err != nil {
			if errors.Is(err, io.EOF) {
				s.err = io.EOF
				return errTruncated() // nothing at all arrived
			}
			return err
		}
	}
	return nil
}

// Next returns the next event.
func (s *converseStream) Next(ctx context.Context) (canonical.Event, error) {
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
				err = cerr
			}
			s.err = err
		}
	}
}

// Close releases the connection. It is safe to call more than once.
func (s *converseStream) Close() error {
	s.closeOnce.Do(func() { s.closeErr = s.fr.close() })
	return s.closeErr
}

// fill reads one frame and queues its events. It returns io.EOF at a clean
// end after messageStop, and a retryable error for a stream cut short.
func (s *converseStream) fill() error {
	fr, err := s.fr.next()
	if err != nil {
		if errors.Is(err, io.EOF) && !s.stopped {
			return errTruncated()
		}
		return err
	}
	if fr.kind != frameEvent {
		return exceptionError(fr.typ, fr.payload)
	}
	return s.handle(fr)
}

func (s *converseStream) delta(d canonical.Delta) {
	s.pending = append(s.pending, canonical.Event{Type: canonical.EventDelta, Delta: d})
}

func (s *converseStream) handle(fr frame) error {
	switch fr.typ {
	case "messageStart":
		s.pending = append(s.pending, canonical.Event{Type: canonical.EventStart, ID: s.id, Model: s.model})
		s.delta(canonical.Delta{Role: canonical.RoleAssistant})
	case "contentBlockStart":
		var e struct {
			Index int `json:"contentBlockIndex"`
			Start struct {
				ToolUse *struct {
					ToolUseID string `json:"toolUseId"`
					Name      string `json:"name"`
				} `json:"toolUse"`
			} `json:"start"`
		}
		if err := decodeFrame(fr, &e); err != nil {
			return err
		}
		if tu := e.Start.ToolUse; tu != nil {
			s.delta(canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: s.toolIndex(e.Index), ID: tu.ToolUseID, Name: tu.Name}})
		}
	case "contentBlockDelta":
		var e struct {
			Index int `json:"contentBlockIndex"`
			Delta struct {
				Text    *string `json:"text"`
				ToolUse *struct {
					Input string `json:"input"`
				} `json:"toolUse"`
				ReasoningContent *struct {
					Text      string `json:"text"`
					Signature string `json:"signature"`
				} `json:"reasoningContent"`
			} `json:"delta"`
		}
		if err := decodeFrame(fr, &e); err != nil {
			return err
		}
		switch d := e.Delta; {
		case d.Text != nil:
			s.delta(canonical.Delta{Text: *d.Text})
		case d.ToolUse != nil:
			s.delta(canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: s.toolIndex(e.Index), Arguments: d.ToolUse.Input}})
		case d.ReasoningContent != nil:
			// Redacted reasoning has no canonical delta and is dropped on the streaming path.
			if d.ReasoningContent.Text != "" {
				s.delta(canonical.Delta{Reasoning: d.ReasoningContent.Text})
			}
			if d.ReasoningContent.Signature != "" {
				s.delta(canonical.Delta{ReasoningSignature: d.ReasoningContent.Signature})
			}
		}
	case "messageStop":
		var e struct {
			StopReason string `json:"stopReason"`
		}
		if err := decodeFrame(fr, &e); err != nil {
			return err
		}
		s.stopped = true
		s.pending = append(s.pending, canonical.Event{Type: canonical.EventFinish, FinishReason: finishReason(e.StopReason)})
	case "metadata":
		var e struct {
			Usage *converseUsage `json:"usage"`
		}
		if err := decodeFrame(fr, &e); err != nil {
			return err
		}
		if e.Usage != nil {
			s.pending = append(s.pending, canonical.Event{Type: canonical.EventUsage, Usage: e.Usage.canonical()})
		}
	}
	return nil // contentBlockStop and unknown event types carry nothing canonical
}

// toolIndex assigns tool call indices in first-seen order, independent of the
// contentBlockIndex, which also counts text and reasoning blocks.
func (s *converseStream) toolIndex(block int) int {
	if i, ok := s.tools[block]; ok {
		return i
	}
	i := len(s.tools)
	s.tools[block] = i
	return i
}

func decodeFrame(fr frame, v any) error {
	if err := json.Unmarshal(fr.payload, v); err != nil {
		return gwerr.Wrap(gwerr.KindUpstream, errors.New("undecodable stream event"))
	}
	return nil
}
