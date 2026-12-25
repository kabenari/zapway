package anthropic

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

// sseFrame renders one SSE frame the way Anthropic does: event line, data line.
func sseFrame(event, data string) string { return "event: " + event + "\ndata: " + data + "\n\n" }

// frames renders type-tagged JSON payloads as SSE frames.
func frames(payloads ...string) string {
	var b strings.Builder
	for _, p := range payloads {
		typ := p[len(`{"type":"`):]
		typ = typ[:strings.IndexByte(typ, '"')]
		b.WriteString(sseFrame(typ, p))
	}
	return b.String()
}

const (
	evStart = `{"type":"message_start","message":{"id":"msg_1","model":"claude-test","usage":{"input_tokens":10,"output_tokens":1}}}`
	evPing  = `{"type":"ping"}`
	evStop  = `{"type":"message_stop"}`
	evEnd   = `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`
)

func textStart(i int) string {
	return `{"type":"content_block_start","index":` + strconv.Itoa(i) + `,"content_block":{"type":"text","text":""}}`
}

func blockStop(i int) string {
	return `{"type":"content_block_stop","index":` + strconv.Itoa(i) + `}`
}

func textDelta(i int, s string) string {
	return `{"type":"content_block_delta","index":` + strconv.Itoa(i) + `,"delta":{"type":"text_delta","text":"` + s + `"}}`
}

// streamOK is a complete, minimal stream.
var streamOK = frames(evStart, textStart(0), textDelta(0, "hi"), blockStop(0), evEnd, evStop)

// streamAdapter serves body as SSE and returns an adapter pointed at it.
func streamAdapter(t *testing.T, body string) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return newTestAdapter(t, srv.URL, "", pool())
}

// drain reads events until an error; it returns them and the terminating error.
func drain(t *testing.T, s canonical.Stream) ([]canonical.Event, error) {
	t.Helper()
	var evs []canonical.Event
	for {
		ev, err := s.Next(t.Context())
		if err != nil {
			return evs, err
		}
		evs = append(evs, ev)
	}
}

func start() canonical.Event {
	return canonical.Event{Type: canonical.EventStart, ID: "msg_1", Model: "claude-test"}
}

func usage(p, c, total, cached, created int) canonical.Event {
	return canonical.Event{Type: canonical.EventUsage, Usage: &canonical.Usage{
		PromptTokens: p, CompletionTokens: c, TotalTokens: total, CachedTokens: cached, CacheCreationTokens: created,
	}}
}

func text(s string) canonical.Event {
	return canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{Text: s}}
}

func finish(r canonical.FinishReason) canonical.Event {
	return canonical.Event{Type: canonical.EventFinish, FinishReason: r}
}

func call(idx int, id, name, args string) canonical.Event {
	return canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{
		ToolCall: &canonical.ToolCallDelta{Index: idx, ID: id, Name: name, Arguments: args},
	}}
}

func TestStreamEvents(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []canonical.Event
	}{
		{
			name: "text",
			body: frames(evStart, textStart(0), textDelta(0, "Hel"), textDelta(0, "lo"), blockStop(0), evEnd, evStop),
			want: []canonical.Event{
				start(), usage(10, 1, 11, 0, 0), text("Hel"), text("lo"),
				finish(canonical.FinishStop), usage(10, 5, 15, 0, 0),
			},
		},
		{
			name: "initial text in content_block_start becomes a delta",
			body: frames(evStart, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"Pre"}}`, textDelta(0, "fix"), evEnd, evStop),
			want: []canonical.Event{
				start(), usage(10, 1, 11, 0, 0), text("Pre"), text("fix"),
				finish(canonical.FinishStop), usage(10, 5, 15, 0, 0),
			},
		},
		{
			name: "thinking with signature",
			body: frames(evStart,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":" think"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig=="}}`,
				blockStop(0), textStart(1), textDelta(1, "Done"), blockStop(1), evEnd, evStop),
			want: []canonical.Event{
				start(), usage(10, 1, 11, 0, 0),
				{Type: canonical.EventDelta, Delta: canonical.Delta{Reasoning: "Let me"}},
				{Type: canonical.EventDelta, Delta: canonical.Delta{Reasoning: " think"}},
				{Type: canonical.EventDelta, Delta: canonical.Delta{ReasoningSignature: "sig=="}},
				text("Done"), finish(canonical.FinishStop), usage(10, 5, 15, 0, 0),
			},
		},
		{
			name: "tool_use with split partial_json and block-index to call-index mapping",
			body: frames(evStart, textStart(0), textDelta(0, "ok"), blockStop(0),
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_a","name":"get_weather","input":{}}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":""}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"ci"}}`,
				blockStop(1),
				`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_b","name":"get_time","input":{}}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"tz\":\"UTC\"}"}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"ty\":\"Paris\"}"}}`,
				blockStop(2),
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`, evStop),
			want: []canonical.Event{
				start(), usage(10, 1, 11, 0, 0), text("ok"),
				call(0, "toolu_a", "get_weather", ""),
				call(0, "", "", `{"ci`),
				call(1, "toolu_b", "get_time", ""),
				call(1, "", "", `{"tz":"UTC"}`),
				call(0, "", "", `ty":"Paris"}`),
				finish(canonical.FinishToolCalls), usage(10, 9, 19, 0, 0),
			},
		},
		{
			name: "provisional usage then final usage",
			body: frames(
				`{"type":"message_start","message":{"id":"msg_1","model":"claude-test","usage":{"input_tokens":10,"cache_read_input_tokens":4,"cache_creation_input_tokens":2,"output_tokens":1}}}`,
				textStart(0), textDelta(0, "x"),
				`{"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":20}}`, evStop),
			want: []canonical.Event{
				start(), usage(16, 1, 17, 4, 2), text("x"),
				finish(canonical.FinishLength), usage(16, 20, 36, 4, 2),
			},
		},
		{
			name: "ping ignored",
			body: frames(evPing, evStart, evPing, textStart(0), evPing, textDelta(0, "a"), evPing, evEnd, evPing, evStop),
			want: []canonical.Event{
				start(), usage(10, 1, 11, 0, 0), text("a"), finish(canonical.FinishStop), usage(10, 5, 15, 0, 0),
			},
		},
		{
			name: "unknown events and citations_delta are ignored",
			body: frames(evStart, textStart(0),
				`{"type":"content_block_delta","index":0,"delta":{"type":"citations_delta","citation":{"type":"char_location"}}}`,
				`{"type":"future_event","x":1}`, textDelta(0, "a"), evEnd, evStop),
			want: []canonical.Event{
				start(), usage(10, 1, 11, 0, 0), text("a"), finish(canonical.FinishStop), usage(10, 5, 15, 0, 0),
			},
		},
		{
			name: "message_delta usage merge keeps the larger counter",
			body: frames(
				`{"type":"message_start","message":{"id":"msg_1","model":"claude-test","usage":{"input_tokens":10,"cache_read_input_tokens":6,"output_tokens":3}}}`,
				// input repeats with a larger value, cache_read is absent (0), output is cumulative.
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":12,"output_tokens":2}}`, evStop),
			want: []canonical.Event{
				start(), usage(16, 3, 19, 6, 0),
				finish(canonical.FinishStop), usage(18, 3, 21, 6, 0),
			},
		},
		{
			name: "start is synthesised when message_start is missing",
			body: frames(textStart(0), textDelta(0, "a"), evEnd, evStop),
			want: []canonical.Event{
				{Type: canonical.EventStart}, text("a"), finish(canonical.FinishStop), usage(0, 5, 5, 0, 0),
			},
		},
		{
			name: "SSE comments, CRLF and an event line without type in data",
			body: ": keep-alive\n\n" + strings.ReplaceAll(
				"event: message_start\ndata: "+evStart+"\n\n"+
					"event: content_block_delta\ndata: {\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"z\"}}\n\n"+
					"event: message_stop\ndata: {}\n\n", "\n", "\r\n"),
			want: []canonical.Event{start(), usage(10, 1, 11, 0, 0), text("z")},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, err := streamAdapter(t, tc.body).ChatStream(t.Context(), userReq("hi"))
			if err != nil {
				t.Fatalf("ChatStream: %v", err)
			}
			defer func() { _ = st.Close() }()
			evs, err := drain(t, st)
			if !errors.Is(err, io.EOF) {
				t.Fatalf("terminating error = %v, want io.EOF", err)
			}
			if !reflect.DeepEqual(evs, tc.want) {
				t.Errorf("events:\n got  %+v\n want %+v", evs, tc.want)
			}
			if len(evs) == 0 || evs[0].Type != canonical.EventStart {
				t.Errorf("first event must be EventStart, got %+v", evs)
			}
		})
	}

	t.Run("Collect assembles text, tool calls and the final usage", func(t *testing.T) {
		body := frames(
			`{"type":"message_start","message":{"id":"msg_9","model":"claude-test","usage":{"input_tokens":10,"cache_read_input_tokens":4,"output_tokens":1}}}`,
			textStart(0), textDelta(0, "Hello"), blockStop(0),
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_a","name":"f","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"a\":"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"1}"}}`,
			blockStop(1),
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`, evStop)
		st, err := streamAdapter(t, body).ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		resp, err := canonical.Collect(t.Context(), st)
		if err != nil {
			t.Fatal(err)
		}
		c := resp.Choices[0]
		if resp.ID != "msg_9" || c.Message.Content.Text() != "Hello" || c.FinishReason != canonical.FinishToolCalls {
			t.Errorf("resp = %+v", resp)
		}
		if len(c.Message.ToolCalls) != 1 || c.Message.ToolCalls[0].ID != "toolu_a" || c.Message.ToolCalls[0].Function.Arguments != `{"a":1}` {
			t.Errorf("tool calls = %+v", c.Message.ToolCalls)
		}
		want := canonical.Usage{PromptTokens: 14, CompletionTokens: 7, TotalTokens: 21, CachedTokens: 4}
		if *resp.Usage != want {
			t.Errorf("usage = %+v, want %+v (the last usage event wins)", *resp.Usage, want)
		}
	})
}

func TestStreamErrors(t *testing.T) {
	errFrame := func(typ, msg string) string {
		return sseFrame("error", `{"type":"error","error":{"type":"`+typ+`","message":"`+msg+`"},"request_id":"req_1"}`)
	}

	t.Run("error frame first is returned by ChatStream", func(t *testing.T) {
		tests := []struct {
			name string
			body string
			kind gwerr.Kind
			code string
		}{
			{"overloaded", errFrame("overloaded_error", "Overloaded"), gwerr.KindRetryable, "overloaded_error"},
			{"after a ping", frames(evPing) + errFrame("rate_limit_error", "slow"), gwerr.KindQuota, "rate_limit_error"},
			{"invalid request", errFrame("invalid_request_error", "bad"), gwerr.KindBadRequest, "invalid_request_error"},
			{"unknown type", errFrame("brand_new_error", "?"), gwerr.KindUpstream, "brand_new_error"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				st, err := streamAdapter(t, tc.body).ChatStream(t.Context(), userReq("hi"))
				if st != nil {
					_ = st.Close()
					t.Fatal("ChatStream returned a stream for an error frame")
				}
				var ge *gwerr.Error
				if !errors.As(err, &ge) || ge.Kind != tc.kind || ge.Code != tc.code {
					t.Fatalf("err = %#v, want kind %q code %q", err, tc.kind, tc.code)
				}
				if strings.Contains(ge.Message, "req_1") {
					t.Errorf("request_id leaked into the message: %q", ge.Message)
				}
			})
		}
	})

	t.Run("error frame after start is mid-stream with the mapped kind", func(t *testing.T) {
		body := frames(evStart, textStart(0), textDelta(0, "partial")) + errFrame("overloaded_error", "Overloaded")
		st, err := streamAdapter(t, body).ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatalf("ChatStream: %v", err)
		}
		defer func() { _ = st.Close() }()
		evs, err := drain(t, st)
		if gwerr.KindOf(err) != gwerr.KindRetryable || errors.Is(err, io.EOF) {
			t.Fatalf("mid-stream err = %v, want retryable", err)
		}
		if len(evs) != 3 || evs[2].Delta.Text != "partial" {
			t.Errorf("events before the error = %+v", evs)
		}
		if _, again := st.Next(t.Context()); again == nil || gwerr.KindOf(again) != gwerr.KindRetryable {
			t.Errorf("error must be sticky, got %v", again)
		}
	})

	t.Run("EOF before message_stop is retryable", func(t *testing.T) {
		body := frames(evStart, textStart(0), textDelta(0, "cut"))
		st, err := streamAdapter(t, body).ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatalf("ChatStream: %v", err)
		}
		defer func() { _ = st.Close() }()
		evs, err := drain(t, st)
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindRetryable || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("err = %#v, want retryable wrapping ErrUnexpectedEOF", err)
		}
		if len(evs) != 3 {
			t.Errorf("events before the cut = %d, want 3", len(evs))
		}
	})

	t.Run("empty body is a retryable open error", func(t *testing.T) {
		_, err := streamAdapter(t, "").ChatStream(t.Context(), userReq("hi"))
		if gwerr.KindOf(err) != gwerr.KindRetryable {
			t.Fatalf("err = %v, want retryable", err)
		}
	})

	t.Run("status error is returned by ChatStream", func(t *testing.T) {
		srv := jsonServer(t, 529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, nil)
		_, err := newTestAdapter(t, srv.URL, "", pool()).ChatStream(t.Context(), userReq("hi"))
		var ge *gwerr.Error
		if !errors.As(err, &ge) || ge.Kind != gwerr.KindRetryable || ge.Status != 529 {
			t.Fatalf("err = %#v", err)
		}
	})

	t.Run("oversized frame is upstream", func(t *testing.T) {
		huge := "event: content_block_delta\ndata: " + strings.Repeat("a", maxFrame+10) + "\n\n"
		t.Run("mid-stream", func(t *testing.T) {
			st, err := streamAdapter(t, frames(evStart)+huge).ChatStream(t.Context(), userReq("hi"))
			if err != nil {
				t.Fatalf("ChatStream: %v", err)
			}
			defer func() { _ = st.Close() }()
			if _, err := drain(t, st); gwerr.KindOf(err) != gwerr.KindUpstream || errors.Is(err, io.EOF) {
				t.Fatalf("err = %v, want upstream", err)
			}
		})
		t.Run("first frame", func(t *testing.T) {
			if _, err := streamAdapter(t, huge).ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindUpstream {
				t.Fatalf("err = %v, want upstream", err)
			}
		})
	})

	t.Run("undecodable frame is upstream", func(t *testing.T) {
		st, err := streamAdapter(t, frames(evStart)+"event: x\ndata: {not json\n\n").ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		if _, err := drain(t, st); gwerr.KindOf(err) != gwerr.KindUpstream {
			t.Fatalf("err = %v, want upstream", err)
		}
	})

	t.Run("context cancel", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, frames(evStart))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer srv.Close()
		defer close(release)
		a := newTestAdapter(t, srv.URL, "", pool())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st, err := a.ChatStream(ctx, userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		for range 2 { // start and the provisional usage
			if _, err := st.Next(ctx); err != nil {
				t.Fatalf("Next: %v", err)
			}
		}
		done := make(chan error, 1)
		go func() { _, err := st.Next(ctx); done <- err }()
		cancel()
		err = <-done
		var ge *gwerr.Error
		if !errors.Is(err, context.Canceled) || errors.As(err, &ge) {
			t.Fatalf("err = %#v, want a bare context.Canceled", err)
		}
	})

	t.Run("Close is idempotent and EOF is sticky", func(t *testing.T) {
		st, err := streamAdapter(t, streamOK).ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := drain(t, st); !errors.Is(err, io.EOF) {
			t.Fatalf("err = %v", err)
		}
		for range 3 {
			if _, err := st.Next(t.Context()); !errors.Is(err, io.EOF) {
				t.Errorf("Next after EOF = %v, want io.EOF", err)
			}
		}
		for range 3 {
			if err := st.Close(); err != nil {
				t.Errorf("Close = %v", err)
			}
		}
		if _, err := st.Next(t.Context()); !errors.Is(err, io.EOF) {
			t.Errorf("Next after Close = %v, want io.EOF", err)
		}
	})
}
