package canonical

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

// Stream is a provider's streaming reply as typed events. It is what
// Provider.ChatStream returns. A Stream is single-consumer.
type Stream interface {
	// Next returns the next event. It returns io.EOF after the last event.
	// Any other error is a mid-stream failure; the stream is then finished.
	Next(ctx context.Context) (Event, error)
	// Close releases the underlying connection. It is safe to call more than once.
	Close() error
}

// EventType discriminates stream events.
type EventType string

// Event types.
const (
	// EventStart carries ID and Model; it is the first event.
	EventStart EventType = "start"
	// EventDelta carries incremental content.
	EventDelta EventType = "delta"
	// EventFinish says a choice ended (FinishReason).
	EventFinish EventType = "finish"
	// EventUsage carries counters; it may come after the last finish. A later
	// usage event replaces an earlier one.
	EventUsage EventType = "usage"
)

// Event is one typed stream event. It is a value type so passthrough code
// allocates nothing per event beyond what the provider decoder needs.
type Event struct {
	Type         EventType
	ID, Model    string       // EventStart
	Choice       int          // choice index for EventDelta and EventFinish
	Delta        Delta        // EventDelta
	FinishReason FinishReason // EventFinish
	Usage        *Usage       // EventUsage
}

// Delta is incremental content for one choice.
type Delta struct {
	Role               Role   // set on the first delta of a message
	Text               string // assistant text
	Reasoning          string // thinking text
	ReasoningSignature string // closes the current thinking block
	ToolCall           *ToolCallDelta
}

// ToolCallDelta is a fragment of a tool call.
type ToolCallDelta struct {
	Index    int
	ID, Name string // set on the first fragment of a call
	// Arguments is a JSON fragment; Collect concatenates fragments by Index.
	Arguments string
}

type sliceStream struct {
	events []Event
	pos    int
	closed bool
}

var _ Stream = (*sliceStream)(nil)

// NewSliceStream returns a Stream that replays events then returns io.EOF. It
// exists for fake providers and tests. It is single-consumer.
func NewSliceStream(events ...Event) Stream {
	return &sliceStream{events: events}
}

func (s *sliceStream) Next(ctx context.Context) (Event, error) {
	if err := ctx.Err(); err != nil {
		return Event{}, err
	}
	if s.closed || s.pos >= len(s.events) {
		return Event{}, io.EOF
	}
	e := s.events[s.pos]
	s.pos++
	return e, nil
}

func (s *sliceStream) Close() error {
	s.closed = true
	return nil
}

// choiceAcc accumulates one choice.
type choiceAcc struct {
	role       Role
	text       strings.Builder
	blocks     []ReasoningBlock
	blockOpen  bool
	calls      map[int]*callAcc
	finish     FinishReason
	sawContent bool
}

type callAcc struct {
	id, name string
	args     strings.Builder
}

func (c *choiceAcc) apply(d Delta) {
	c.sawContent = true
	if d.Role != "" {
		c.role = d.Role
	}
	c.text.WriteString(d.Text)
	if d.Reasoning != "" {
		if !c.blockOpen {
			c.blocks = append(c.blocks, ReasoningBlock{Type: "thinking"})
			c.blockOpen = true
		}
		c.blocks[len(c.blocks)-1].Text += d.Reasoning
	}
	if d.ReasoningSignature != "" {
		if !c.blockOpen {
			c.blocks = append(c.blocks, ReasoningBlock{Type: "thinking"})
		}
		c.blocks[len(c.blocks)-1].Signature = d.ReasoningSignature
		c.blockOpen = false
	}
	if tc := d.ToolCall; tc != nil {
		if c.calls == nil {
			c.calls = map[int]*callAcc{}
		}
		acc := c.calls[tc.Index]
		if acc == nil {
			acc = &callAcc{}
			c.calls[tc.Index] = acc
		}
		if tc.ID != "" {
			acc.id = tc.ID
		}
		if tc.Name != "" {
			acc.name = tc.Name
		}
		acc.args.WriteString(tc.Arguments)
	}
}

func (c *choiceAcc) message() Message {
	role := c.role
	if role == "" {
		role = RoleAssistant
	}
	m := Message{Role: role, Reasoning: c.blocks}
	if c.text.Len() > 0 {
		m.Content = TextContent(c.text.String())
	}
	idx := make([]int, 0, len(c.calls))
	for i := range c.calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		a := c.calls[i]
		m.ToolCalls = append(m.ToolCalls, ToolCall{
			ID:       a.id,
			Type:     "function",
			Function: ToolCallFunction{Name: a.name, Arguments: a.args.String()},
		})
	}
	return m
}

// Collect drains s into a ChatResponse. It does not close s. On a mid-stream
// error it returns the partial response accumulated so far (including any
// usage already reported) together with the error, so callers can settle usage
// for what was delivered (D3). A cancelled ctx is returned as ctx.Err().
func Collect(ctx context.Context, s Stream) (*ChatResponse, error) {
	resp := &ChatResponse{Object: "chat.completion"}
	accs := map[int]*choiceAcc{}

	build := func() *ChatResponse {
		idx := make([]int, 0, len(accs))
		for i := range accs {
			idx = append(idx, i)
		}
		sort.Ints(idx)
		resp.Choices = make([]Choice, 0, len(idx))
		for _, i := range idx {
			a := accs[i]
			resp.Choices = append(resp.Choices, Choice{Index: i, Message: a.message(), FinishReason: a.finish})
		}
		return resp
	}
	get := func(i int) *choiceAcc {
		a := accs[i]
		if a == nil {
			a = &choiceAcc{}
			accs[i] = a
		}
		return a
	}

	for {
		if err := ctx.Err(); err != nil {
			return build(), err
		}
		ev, err := s.Next(ctx)
		if errors.Is(err, io.EOF) {
			return build(), nil
		}
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return build(), cerr
			}
			return build(), fmt.Errorf("canonical: stream: %w", err)
		}
		switch ev.Type {
		case EventStart:
			resp.ID, resp.Model = ev.ID, ev.Model
		case EventDelta:
			get(ev.Choice).apply(ev.Delta)
		case EventFinish:
			get(ev.Choice).finish = ev.FinishReason
		case EventUsage:
			if ev.Usage != nil {
				u := *ev.Usage
				resp.Usage = &u
			}
		}
	}
}
