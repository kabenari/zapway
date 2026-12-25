package canonical

import (
	"context"
	"errors"
	"io"
	"testing"
)

// errStream replays events, then fails with err instead of io.EOF.
type errStream struct {
	events []Event
	err    error
	pos    int
}

func (s *errStream) Next(context.Context) (Event, error) {
	if s.pos < len(s.events) {
		e := s.events[s.pos]
		s.pos++
		return e, nil
	}
	return Event{}, s.err
}

func (s *errStream) Close() error { return nil }

func delta(choice int, d Delta) Event { return Event{Type: EventDelta, Choice: choice, Delta: d} }

func TestSliceStream(t *testing.T) {
	ctx := context.Background()
	t.Run("returns events then EOF", func(t *testing.T) {
		s := NewSliceStream(Event{Type: EventStart, ID: "a"}, Event{Type: EventFinish})
		for _, want := range []EventType{EventStart, EventFinish} {
			e, err := s.Next(ctx)
			if err != nil || e.Type != want {
				t.Fatalf("got %v, %v; want %v", e.Type, err, want)
			}
		}
		if _, err := s.Next(ctx); !errors.Is(err, io.EOF) {
			t.Fatalf("err = %v, want EOF", err)
		}
	})
	t.Run("EOF is sticky", func(t *testing.T) {
		s := NewSliceStream()
		for range 3 {
			if _, err := s.Next(ctx); !errors.Is(err, io.EOF) {
				t.Fatalf("err = %v, want EOF", err)
			}
		}
	})
	t.Run("Close is idempotent", func(t *testing.T) {
		s := NewSliceStream(Event{Type: EventStart})
		for range 2 {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.Next(ctx); !errors.Is(err, io.EOF) {
			t.Fatalf("Next after Close: %v", err)
		}
	})
}

func TestCollect(t *testing.T) {
	ctx := context.Background()

	t.Run("assembles text deltas", func(t *testing.T) {
		resp, err := Collect(ctx, NewSliceStream(
			Event{Type: EventStart, ID: "id1", Model: "m"},
			delta(0, Delta{Role: RoleAssistant, Text: "Hel"}),
			delta(0, Delta{Text: "lo"}),
			Event{Type: EventFinish, Choice: 0, FinishReason: FinishStop},
		))
		if err != nil {
			t.Fatal(err)
		}
		if resp.ID != "id1" || resp.Model != "m" || resp.Object != "chat.completion" {
			t.Fatalf("header = %+v", resp)
		}
		if got := resp.Choices[0].Message.Content.Text(); got != "Hello" {
			t.Fatalf("text = %q", got)
		}
		if resp.Choices[0].Message.Role != RoleAssistant {
			t.Fatalf("role = %q", resp.Choices[0].Message.Role)
		}
	})

	t.Run("assembles tool call arguments across fragments by index", func(t *testing.T) {
		resp, err := Collect(ctx, NewSliceStream(
			delta(0, Delta{ToolCall: &ToolCallDelta{Index: 0, ID: "c0", Name: "f", Arguments: `{"a":`}}),
			delta(0, Delta{ToolCall: &ToolCallDelta{Index: 1, ID: "c1", Name: "g", Arguments: `{"b"`}}),
			delta(0, Delta{ToolCall: &ToolCallDelta{Index: 0, Arguments: `1}`}}),
			delta(0, Delta{ToolCall: &ToolCallDelta{Index: 1, Arguments: `:2}`}}),
			Event{Type: EventFinish, FinishReason: FinishToolCalls},
		))
		if err != nil {
			t.Fatal(err)
		}
		calls := resp.Choices[0].Message.ToolCalls
		if len(calls) != 2 || calls[0].ID != "c0" || calls[0].Function.Name != "f" || calls[0].Function.Arguments != `{"a":1}` ||
			calls[1].ID != "c1" || calls[1].Function.Arguments != `{"b":2}` || calls[0].Type != "function" {
			t.Fatalf("calls = %+v", calls)
		}
		if resp.Choices[0].FinishReason != FinishToolCalls {
			t.Fatalf("finish = %q", resp.Choices[0].FinishReason)
		}
	})

	t.Run("assembles reasoning text and signature", func(t *testing.T) {
		resp, err := Collect(ctx, NewSliceStream(
			delta(0, Delta{Reasoning: "think "}),
			delta(0, Delta{Reasoning: "hard"}),
			delta(0, Delta{ReasoningSignature: "sig1"}),
			delta(0, Delta{Reasoning: "again"}),
			delta(0, Delta{ReasoningSignature: "sig2"}),
			delta(0, Delta{Text: "done"}),
		))
		if err != nil {
			t.Fatal(err)
		}
		rb := resp.Choices[0].Message.Reasoning
		if len(rb) != 2 || rb[0].Text != "think hard" || rb[0].Signature != "sig1" || rb[1].Text != "again" || rb[1].Signature != "sig2" {
			t.Fatalf("reasoning = %+v", rb)
		}
	})

	t.Run("records finish reason per choice", func(t *testing.T) {
		resp, err := Collect(ctx, NewSliceStream(
			delta(1, Delta{Text: "b"}),
			delta(0, Delta{Text: "a"}),
			Event{Type: EventFinish, Choice: 1, FinishReason: FinishLength},
			Event{Type: EventFinish, Choice: 0, FinishReason: FinishStop},
		))
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Choices) != 2 || resp.Choices[0].Index != 0 || resp.Choices[0].FinishReason != FinishStop ||
			resp.Choices[1].Index != 1 || resp.Choices[1].FinishReason != FinishLength {
			t.Fatalf("choices = %+v", resp.Choices)
		}
	})

	t.Run("records usage event", func(t *testing.T) {
		resp, err := Collect(ctx, NewSliceStream(
			Event{Type: EventFinish, FinishReason: FinishStop},
			Event{Type: EventUsage, Usage: &Usage{PromptTokens: 3, CompletionTokens: 4, TotalTokens: 7, CachedTokens: 1}},
		))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Usage == nil || resp.Usage.TotalTokens != 7 || resp.Usage.CachedTokens != 1 {
			t.Fatalf("usage = %+v", resp.Usage)
		}
	})

	t.Run("returns partial response and error on mid-stream failure", func(t *testing.T) {
		boom := errors.New("upstream reset")
		resp, err := Collect(ctx, &errStream{
			events: []Event{
				{Type: EventStart, ID: "id1"},
				delta(0, Delta{Text: "partial"}),
				{Type: EventUsage, Usage: &Usage{CompletionTokens: 1, TotalTokens: 1}},
			},
			err: boom,
		})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		if resp == nil || resp.Choices[0].Message.Content.Text() != "partial" || resp.Usage == nil || resp.Usage.TotalTokens != 1 {
			t.Fatalf("partial response = %+v", resp)
		}
	})

	t.Run("returns ctx error when cancelled", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		s := &cancelAfterStream{cancel: cancel, events: []Event{delta(0, Delta{Text: "x"}), delta(0, Delta{Text: "y"})}}
		resp, err := Collect(cctx, s)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if resp == nil || resp.Choices[0].Message.Content.Text() != "x" {
			t.Fatalf("partial response = %+v", resp)
		}
	})

	t.Run("terminate finish reason content_filter is preserved", func(t *testing.T) {
		resp, err := Collect(ctx, NewSliceStream(
			delta(0, Delta{Text: "cut"}),
			Event{Type: EventFinish, FinishReason: FinishContentFilter},
		))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Choices[0].FinishReason != FinishContentFilter {
			t.Fatalf("finish = %q", resp.Choices[0].FinishReason)
		}
	})
}

// cancelAfterStream cancels the context after delivering its first event.
type cancelAfterStream struct {
	cancel func()
	events []Event
	pos    int
}

func (s *cancelAfterStream) Next(ctx context.Context) (Event, error) {
	if err := ctx.Err(); err != nil {
		return Event{}, err
	}
	e := s.events[s.pos]
	s.pos++
	if s.pos == 1 {
		s.cancel()
	}
	return e, nil
}

func (s *cancelAfterStream) Close() error { return nil }
