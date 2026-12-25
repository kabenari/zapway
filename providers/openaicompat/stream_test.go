package openaicompat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/pkg/gwerr"
)

func sseServer(t *testing.T, body string) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return newTestAdapter(t, srv.URL, "none", "", nil)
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

func frame(data string) string { return "data: " + data + "\n\n" }

func types(evs []canonical.Event) []canonical.EventType {
	out := make([]canonical.EventType, len(evs))
	for i, e := range evs {
		out[i] = e.Type
	}
	return out
}

func TestStreamParsing(t *testing.T) {
	const first = `{"id":"i","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`
	finish := `{"id":"i","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`

	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, evs []canonical.Event, err error)
	}{
		{"role-only first chunk", frame(first) + frame(finish) + "data: [DONE]\n\n",
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("err = %v", err)
				}
				want := []canonical.EventType{canonical.EventStart, canonical.EventDelta, canonical.EventFinish}
				if !reflect.DeepEqual(types(evs), want) || evs[0].ID != "i" || evs[1].Delta.Role != canonical.RoleAssistant {
					t.Errorf("events = %+v", evs)
				}
			}},
		{"keep-alive comments and event lines ignored",
			": ping\n\nevent: message\nid: 7\nretry: 5\n" + frame(first) + ": ping\n\n" + frame(finish) + "data: [DONE]\n\n",
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) || len(evs) != 3 {
					t.Errorf("evs=%d err=%v", len(evs), err)
				}
			}},
		{"multi-line data frame", "data: {\"id\":\"i\",\n" + "data: \"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n" + frame(finish),
			func(t *testing.T, evs []canonical.Event, err error) {
				if len(evs) < 2 || evs[1].Delta.Text != "x" {
					t.Errorf("events = %+v err=%v", evs, err)
				}
			}},
		{"tool call fragments by index",
			frame(`{"id":"i","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"f","arguments":"{\"a\""}}]}}]}`) +
				frame(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}}]}`) +
				frame(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if evs[1].Delta.ToolCall == nil || evs[1].Delta.ToolCall.ID != "c1" || evs[1].Delta.ToolCall.Name != "f" {
					t.Fatalf("events = %+v", evs)
				}
				resp, _ := canonical.Collect(t.Context(), canonical.NewSliceStream(evs...))
				if got := resp.Choices[0].Message.ToolCalls[0].Function.Arguments; got != `{"a":1}` {
					t.Errorf("args = %q", got)
				}
			}},
		{"tool call without index uses position",
			frame(`{"id":"i","choices":[{"index":0,"delta":{"tool_calls":[{"id":"a","function":{"name":"f","arguments":"{}"}},{"id":"b","function":{"name":"g","arguments":"{}"}}]}}]}`) +
				frame(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				resp, _ := canonical.Collect(t.Context(), canonical.NewSliceStream(evs...))
				calls := resp.Choices[0].Message.ToolCalls
				if len(calls) != 2 || calls[0].ID != "a" || calls[1].ID != "b" {
					t.Errorf("calls = %+v", calls)
				}
			}},
		{"reasoning_content and reasoning deltas",
			frame(`{"id":"i","choices":[{"index":0,"delta":{"reasoning_content":"r1"}}]}`) +
				frame(`{"choices":[{"index":0,"delta":{"reasoning":"r2"}}]}`) + frame(finish),
			func(t *testing.T, evs []canonical.Event, err error) {
				if evs[1].Delta.Reasoning != "r1" || evs[2].Delta.Reasoning != "r2" {
					t.Errorf("events = %+v", evs)
				}
			}},
		{"usage frame with empty choices",
			frame(first) + frame(finish) + frame(`{"id":"i","choices":[],"usage":{"prompt_tokens":4,"completion_tokens":6}}`) + "data: [DONE]\n\n",
			func(t *testing.T, evs []canonical.Event, err error) {
				last := evs[len(evs)-1]
				if last.Type != canonical.EventUsage || last.Usage.TotalTokens != 10 {
					t.Errorf("last = %+v", last)
				}
			}},
		{"usage on the final frame with choices",
			frame(first) + frame(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if got := types(evs); !reflect.DeepEqual(got[len(got)-2:], []canonical.EventType{canonical.EventFinish, canonical.EventUsage}) {
					t.Errorf("types = %v", got)
				}
			}},
		{"last usage wins",
			frame(first) + frame(finish) + frame(`{"choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`) + frame(`{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":3}}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				resp, _ := canonical.Collect(t.Context(), canonical.NewSliceStream(evs...))
				if resp.Usage.TotalTokens != 5 {
					t.Errorf("usage = %+v", resp.Usage)
				}
			}},
		{"function_call finish becomes tool_calls",
			frame(first) + frame(`{"choices":[{"index":0,"delta":{},"finish_reason":"function_call"}]}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if evs[len(evs)-1].FinishReason != canonical.FinishToolCalls {
					t.Errorf("events = %+v", evs)
				}
			}},
		{"DONE gives sticky EOF", frame(first) + frame(finish) + "data: [DONE]\n\n",
			func(t *testing.T, _ []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) {
					t.Errorf("err = %v", err)
				}
			}},
		{"EOF after finish without DONE is EOF", frame(first) + frame(finish),
			func(t *testing.T, _ []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) {
					t.Errorf("err = %v", err)
				}
			}},
		{"EOF before finish is a retryable mid-stream error", frame(first) + frame(`{"choices":[{"index":0,"delta":{"content":"a"}}]}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if gwerr.KindOf(err) != gwerr.KindRetryable || len(evs) != 3 {
					t.Errorf("evs=%d err=%v", len(evs), err)
				}
			}},
		{"oversized frame is upstream", "data: " + strings.Repeat("a", maxFrame+10) + "\n\n",
			nil}, // asserted at open time below
		{"invalid JSON frame is upstream", frame(first) + frame(`{not json`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if gwerr.KindOf(err) != gwerr.KindUpstream || len(evs) != 2 {
					t.Errorf("evs=%d err=%v", len(evs), err)
				}
			}},
		{"error frame mid-stream comes from Next", frame(first) + frame(`{"error":{"message":"slow down","code":"rate_limit_exceeded"}}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if gwerr.KindOf(err) != gwerr.KindQuota || len(evs) != 2 {
					t.Errorf("evs=%d err=%v", len(evs), err)
				}
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := sseServer(t, tc.body)
			st, err := a.ChatStream(t.Context(), userReq("hi"))
			if tc.check == nil { // oversized frame: fails while opening, before any byte reaches the client
				if gwerr.KindOf(err) != gwerr.KindUpstream {
					t.Fatalf("open err = %v, want KindUpstream", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ChatStream: %v", err)
			}
			defer func() { _ = st.Close() }()
			evs, derr := drain(t, st)
			tc.check(t, evs, derr)
			if _, again := st.Next(t.Context()); again == nil || (derr != nil && again.Error() != derr.Error()) {
				t.Errorf("terminal error is not sticky: %v then %v", derr, again)
			}
		})
	}
}

func TestStreamErrorFrameFirstIsReturnedByChatStream(t *testing.T) {
	a := sseServer(t, frame(`{"error":{"message":"limit","type":"insufficient_quota"}}`))
	st, err := a.ChatStream(t.Context(), userReq("hi"))
	if st != nil || gwerr.KindOf(err) != gwerr.KindQuota {
		t.Fatalf("stream=%v err=%v, want nil stream and KindQuota", st, err)
	}
}

// Azure opens a stream with a header chunk (empty id and model, no choices, no
// usage). It must not become a start event with an empty id and model.
func TestStreamHeaderOnlyFirstChunkDefersStart(t *testing.T) {
	hdr := frame(`{"id":"","object":"","created":0,"model":"","prompt_filter_results":[{"prompt_index":0}],"choices":[]}`)
	body := hdr +
		frame(`{"id":"c1","model":"m1","choices":[{"index":0,"delta":{"role":"assistant","content":"Hi"}}]}`) +
		frame(`{"id":"c1","model":"m1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`) +
		frame(`[DONE]`)
	st, err := sseServer(t, body).ChatStream(t.Context(), userReq("hi"))
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	evs, err := drain(t, st)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("drain err = %v, want io.EOF", err)
	}
	if len(evs) == 0 || evs[0].Type != canonical.EventStart || evs[0].ID != "c1" || evs[0].Model != "m1" {
		t.Fatalf("first event = %+v, want start with id c1 and model m1", evs)
	}
}

// An error frame right behind the header chunk is still an open-phase error.
func TestStreamErrorFrameAfterHeaderChunkIsReturnedByChatStream(t *testing.T) {
	body := frame(`{"id":"","model":"","choices":[]}`) + frame(`{"error":{"message":"limit","type":"insufficient_quota"}}`)
	st, err := sseServer(t, body).ChatStream(t.Context(), userReq("hi"))
	if st != nil || gwerr.KindOf(err) != gwerr.KindQuota {
		t.Fatalf("stream=%v err=%v, want nil stream and KindQuota", st, err)
	}
}

func TestStreamEmptyBodyIsRetryableAtOpen(t *testing.T) {
	a := sseServer(t, "")
	if _, err := a.ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindRetryable {
		t.Fatalf("err = %v, want KindRetryable", err)
	}
}

func TestStreamCloseIsIdempotentAndNextHonoursContext(t *testing.T) {
	a := sseServer(t, frame(`{"id":"i","choices":[{"index":0,"delta":{"content":"a"}}]}`))
	st, err := a.ChatStream(t.Context(), userReq("hi"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := st.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Next on cancelled ctx = %v", err)
	}
}

func TestStreamCollectEqualsChat(t *testing.T) {
	jsonBody := `{"id":"i","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hello","reasoning_content":"why","tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{\"a\":1}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7,"prompt_tokens_details":{"cached_tokens":1},"completion_tokens_details":{"reasoning_tokens":2}}}`
	sse := frame(`{"id":"i","model":"m","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"why"}}]}`) +
		frame(`{"choices":[{"index":0,"delta":{"content":"hel"}}]}`) +
		frame(`{"choices":[{"index":0,"delta":{"content":"lo","tool_calls":[{"index":0,"id":"c","function":{"name":"f","arguments":"{\"a\""}}]}}]}`) +
		frame(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}}]}`) +
		frame(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`) +
		frame(`{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7,"prompt_tokens_details":{"cached_tokens":1},"completion_tokens_details":{"reasoning_tokens":2}}}`) +
		"data: [DONE]\n\n"

	srvJSON := jsonServer(t, 200, jsonBody, nil)
	chat, err := newTestAdapter(t, srvJSON.URL, "none", "", nil).Chat(t.Context(), userReq("hi"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := sseServer(t, sse).ChatStream(t.Context(), userReq("hi"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	coll, err := canonical.Collect(t.Context(), st)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(chat.Choices, coll.Choices) {
		t.Errorf("choices differ\nchat    %+v\ncollect %+v", chat.Choices, coll.Choices)
	}
	if !reflect.DeepEqual(chat.Usage, coll.Usage) {
		t.Errorf("usage differ: %+v vs %+v", chat.Usage, coll.Usage)
	}
}
