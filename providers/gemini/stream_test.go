package gemini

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

func sseServer(t *testing.T, body string) *Adapter {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return newTestAdapter(t, srv.URL, pool())
}

// drain reads events until an error and returns them with that error.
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

// textFrame builds a frame holding one text part of candidate idx; extra is
// spliced into the candidate object (for example a finishReason).
func textFrame(idx int, text, extra string) string { return textFrameU(idx, text, extra, "") }

// textFrameU is textFrame with top-level members (for example usageMetadata)
// spliced in after the candidates.
func textFrameU(idx int, text, extra, top string) string {
	return frame(`{"candidates":[{"index":` + strconv.Itoa(idx) + `,"content":{"role":"model","parts":[{"text":"` + text + `"}]}` + extra + `}]` + top + `}`)
}

func TestStreamEvents(t *testing.T) {
	const idModel = `"responseId":"r1","modelVersion":"gemini-test-001"`
	start := frame(`{` + idModel + `,"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Hel"}]}}]}`)

	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, evs []canonical.Event, err error)
	}{
		{"text, finish and usage; EOF after finish is clean",
			start +
				frame(`{`+idModel+`,"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("err = %v, want io.EOF", err)
				}
				want := []canonical.EventType{canonical.EventStart, canonical.EventDelta, canonical.EventDelta, canonical.EventFinish, canonical.EventUsage}
				if !reflect.DeepEqual(types(evs), want) {
					t.Fatalf("types = %v, want %v", types(evs), want)
				}
				if evs[0].ID != "r1" || evs[0].Model != "gemini-test-001" {
					t.Errorf("start = %+v", evs[0])
				}
				if evs[1].Delta.Text != "Hel" || evs[2].Delta.Text != "lo" {
					t.Errorf("deltas = %q %q", evs[1].Delta.Text, evs[2].Delta.Text)
				}
				if evs[3].FinishReason != canonical.FinishStop {
					t.Errorf("finish = %q", evs[3].FinishReason)
				}
				if u := evs[4].Usage; u == nil || u.PromptTokens != 3 || u.CompletionTokens != 2 || u.TotalTokens != 5 {
					t.Errorf("usage = %+v", u)
				}
			}},
		{"comments, event names, ids and empty frames are ignored",
			": keep-alive\n\nevent: message\nid: 7\nretry: 5\n" + start + ": ping\n\ndata:\n\n" +
				textFrame(0, "!", `,"finishReason":"STOP"`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) || len(evs) != 4 {
					t.Errorf("events=%d err=%v", len(evs), err)
				}
			}},
		{"multi-line data frame",
			"data: {\"candidates\":[{\"index\":0,\n" + "data: \"content\":{\"parts\":[{\"text\":\"x\"}]},\"finishReason\":\"STOP\"}]}\n\n",
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) || len(evs) < 2 || evs[1].Delta.Text != "x" {
					t.Errorf("events = %+v err=%v", evs, err)
				}
			}},
		{"thinking text and signatures",
			frame(`{"candidates":[{"index":0,"content":{"parts":[{"text":"pondering","thought":true}]}}]}`) +
				frame(`{"candidates":[{"index":0,"content":{"parts":[{"text":"","thought":true,"thoughtSignature":"sigT"},{"text":"answer","thoughtSignature":"sigA"}]},"finishReason":"STOP"}]}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("err = %v", err)
				}
				var got []canonical.Delta
				for _, e := range evs {
					if e.Type == canonical.EventDelta {
						got = append(got, e.Delta)
					}
				}
				want := []canonical.Delta{
					{Reasoning: "pondering"}, {ReasoningSignature: "sigT"}, {Text: "answer"}, {ReasoningSignature: "sigA"},
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("deltas = %+v, want %+v", got, want)
				}
			}},
		{"functionCall becomes one complete tool call with call_N ids",
			frame(`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"name":"a","args":{"x": 1}}},{"functionCall":{"name":"b"}}]}}]}`) +
				frame(`{"candidates":[{"index":0,"content":{"parts":[{"functionCall":{"name":"c","args":{}},"thoughtSignature":"sigF"}]},"finishReason":"STOP"}]}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("err = %v", err)
				}
				var calls []canonical.ToolCallDelta
				var sigs []string
				for _, e := range evs {
					if e.Type == canonical.EventDelta && e.Delta.ToolCall != nil {
						calls = append(calls, *e.Delta.ToolCall)
					}
					if e.Delta.ReasoningSignature != "" {
						sigs = append(sigs, e.Delta.ReasoningSignature)
					}
				}
				want := []canonical.ToolCallDelta{
					{Index: 0, ID: "call_0", Name: "a", Arguments: `{"x":1}`},
					{Index: 1, ID: "call_1", Name: "b", Arguments: `{}`},
					{Index: 2, ID: "call_2", Name: "c", Arguments: `{}`},
				}
				if !reflect.DeepEqual(calls, want) {
					t.Errorf("calls = %+v, want %+v", calls, want)
				}
				if !reflect.DeepEqual(sigs, []string{"sigF"}) {
					t.Errorf("signatures = %v", sigs)
				}
				if last := evs[len(evs)-1]; last.Type != canonical.EventFinish || last.FinishReason != canonical.FinishToolCalls {
					t.Errorf("last event = %+v, want a tool_calls finish", last)
				}
			}},
		{"finish reasons map",
			textFrame(0, "a", `,"finishReason":"MAX_TOKENS"`) + textFrame(1, "b", `,"finishReason":"SAFETY"`),
			func(t *testing.T, evs []canonical.Event, err error) {
				got := map[int]canonical.FinishReason{}
				for _, e := range evs {
					if e.Type == canonical.EventFinish {
						got[e.Choice] = e.FinishReason
					}
				}
				want := map[int]canonical.FinishReason{0: canonical.FinishLength, 1: canonical.FinishContentFilter}
				if !reflect.DeepEqual(got, want) || !errors.Is(err, io.EOF) {
					t.Errorf("finishes = %v err=%v, want %v", got, err, want)
				}
			}},
		{"two candidates in one frame keep their choice index",
			frame(`{"candidates":[{"index":0,"content":{"parts":[{"text":"a"}]},"finishReason":"STOP"},{"index":1,"content":{"parts":[{"text":"b"}]},"finishReason":"STOP"}]}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				resp, cerr := canonical.Collect(t.Context(), canonical.NewSliceStream(evs...))
				if cerr != nil || len(resp.Choices) != 2 || resp.Choices[0].Message.Content.Text() != "a" || resp.Choices[1].Message.Content.Text() != "b" {
					t.Errorf("resp = %+v err=%v", resp, cerr)
				}
			}},
		{"cumulative usage is emitted only when it changes",
			textFrameU(0, "a", "", `,"usageMetadata":{"promptTokenCount":5,"totalTokenCount":5}`) +
				textFrameU(0, "b", "", `,"usageMetadata":{"promptTokenCount":5,"totalTokenCount":5}`) + // unchanged: no event
				textFrameU(0, "c", "", `,"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}`) +
				textFrameU(0, "", `,"finishReason":"STOP"`, `,"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":4,"thoughtsTokenCount":1,"totalTokenCount":10}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("err = %v", err)
				}
				var totals []int
				for _, e := range evs {
					if e.Type == canonical.EventUsage {
						totals = append(totals, e.Usage.TotalTokens)
					}
				}
				if !reflect.DeepEqual(totals, []int{5, 7, 10}) {
					t.Errorf("usage totals = %v, want [5 7 10]", totals)
				}
				last := evs[len(evs)-1]
				if last.Type != canonical.EventUsage || last.Usage.CompletionTokens != 5 || last.Usage.ReasoningTokens != 1 {
					t.Errorf("last event = %+v, want the final cumulative usage", last)
				}
			}},
		{"blockReason with no candidates finishes with content_filter",
			frame(`{"responseId":"r","promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":4,"totalTokenCount":4}}`),
			func(t *testing.T, evs []canonical.Event, err error) {
				if !errors.Is(err, io.EOF) {
					t.Fatalf("err = %v, want clean EOF", err)
				}
				want := []canonical.EventType{canonical.EventStart, canonical.EventFinish, canonical.EventUsage}
				if !reflect.DeepEqual(types(evs), want) || evs[1].FinishReason != canonical.FinishContentFilter {
					t.Errorf("events = %+v", evs)
				}
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := sseServer(t, tc.body)
			st, err := a.ChatStream(t.Context(), userReq("hi"))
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

// TestStreamCollectEqualsChat checks that the same reply, streamed or not,
// collects to the same canonical response.
func TestStreamCollectEqualsChat(t *testing.T) {
	const usage = `"usageMetadata":{"promptTokenCount":3,"cachedContentTokenCount":1,"candidatesTokenCount":4,"thoughtsTokenCount":2,"totalTokenCount":9}`
	jsonBody := `{"responseId":"i","modelVersion":"m","candidates":[{"index":0,"content":{"role":"model","parts":[
		{"text":"why","thought":true,"thoughtSignature":"sigT"},
		{"text":"hello"},
		{"functionCall":{"name":"f","args":{"a":1}}}]},"finishReason":"STOP"}],` + usage + `}`
	sse := frame(`{"responseId":"i","modelVersion":"m","candidates":[{"index":0,"content":{"parts":[{"text":"why","thought":true}]}}]}`) +
		frame(`{"candidates":[{"index":0,"content":{"parts":[{"text":"","thought":true,"thoughtSignature":"sigT"},{"text":"hel"}]}}]}`) +
		frame(`{"candidates":[{"index":0,"content":{"parts":[{"text":"lo"},{"functionCall":{"name":"f","args":{"a":1}}}]},"finishReason":"STOP"}],`+usage+`}`)

	chat, err := newTestAdapter(t, jsonServer(t, 200, jsonBody, nil).URL, pool()).Chat(t.Context(), userReq("hi"))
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

func TestStreamErrors(t *testing.T) {
	const quotaFrame = `{"error":{"code":429,"message":"quota used up","status":"RESOURCE_EXHAUSTED"}}`
	const unavailFrame = `{"error":{"code":503,"message":"try later","status":"UNAVAILABLE"}}`

	t.Run("error frame first is returned by ChatStream", func(t *testing.T) {
		a := sseServer(t, frame(quotaFrame))
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		var ge *gwerr.Error
		if st != nil || !errors.As(err, &ge) || ge.Kind != gwerr.KindQuota || ge.Code != "RESOURCE_EXHAUSTED" || ge.Message != "quota used up" {
			t.Fatalf("stream=%v err=%#v, want nil stream and quota RESOURCE_EXHAUSTED", st, err)
		}
	})

	t.Run("error frame after start is mid-stream with the mapped kind", func(t *testing.T) {
		a := sseServer(t, textFrame(0, "a", "")+frame(unavailFrame))
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatalf("ChatStream: %v", err)
		}
		defer func() { _ = st.Close() }()
		evs, derr := drain(t, st)
		if gwerr.KindOf(derr) != gwerr.KindRetryable || len(evs) != 2 {
			t.Fatalf("events=%d err=%v, want 2 events then a retryable error", len(evs), derr)
		}
		if _, again := st.Next(t.Context()); again == nil || again.Error() != derr.Error() {
			t.Errorf("error is not sticky: %v", again)
		}
	})

	t.Run("EOF before any finish is retryable", func(t *testing.T) {
		a := sseServer(t, textFrame(0, "a", ""))
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		evs, derr := drain(t, st)
		if gwerr.KindOf(derr) != gwerr.KindRetryable || len(evs) != 2 {
			t.Errorf("events=%d err=%v", len(evs), derr)
		}
	})

	t.Run("empty body is retryable at open", func(t *testing.T) {
		a := sseServer(t, "")
		if _, err := a.ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindRetryable {
			t.Fatalf("err = %v, want KindRetryable", err)
		}
	})

	t.Run("comments only is retryable at open", func(t *testing.T) {
		a := sseServer(t, ": hello\n\n")
		if _, err := a.ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindRetryable {
			t.Fatalf("err = %v, want KindRetryable", err)
		}
	})

	t.Run("oversized frame is upstream", func(t *testing.T) {
		a := sseServer(t, "data: "+strings.Repeat("a", maxFrame+10)+"\n\n")
		if _, err := a.ChatStream(t.Context(), userReq("hi")); gwerr.KindOf(err) != gwerr.KindUpstream {
			t.Fatalf("open err = %v, want KindUpstream", err)
		}
	})

	t.Run("oversized frame mid-stream is upstream", func(t *testing.T) {
		a := sseServer(t, textFrame(0, "a", "")+"data: "+strings.Repeat("a", maxFrame+10)+"\n\n")
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		if _, derr := drain(t, st); gwerr.KindOf(derr) != gwerr.KindUpstream {
			t.Errorf("err = %v, want KindUpstream", derr)
		}
	})

	t.Run("invalid JSON frame is upstream and hides the frame", func(t *testing.T) {
		a := sseServer(t, textFrame(0, "a", "")+frame(`{not json secret-prompt-echo`))
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		evs, derr := drain(t, st)
		if gwerr.KindOf(derr) != gwerr.KindUpstream || len(evs) != 2 || strings.Contains(derr.Error(), "secret-prompt-echo") {
			t.Errorf("events=%d err=%v", len(evs), derr)
		}
	})

	t.Run("Close is idempotent and Next honours a cancelled context", func(t *testing.T) {
		a := sseServer(t, textFrame(0, "a", ""))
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
	})

	t.Run("EOF is sticky", func(t *testing.T) {
		a := sseServer(t, textFrame(0, "a", `,"finishReason":"STOP"`))
		st, err := a.ChatStream(t.Context(), userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		if _, derr := drain(t, st); !errors.Is(derr, io.EOF) {
			t.Fatalf("err = %v", derr)
		}
		for range 2 {
			if _, again := st.Next(t.Context()); !errors.Is(again, io.EOF) {
				t.Errorf("Next after EOF = %v, want io.EOF", again)
			}
		}
	})

	t.Run("cancel while blocked on the body is context.Canceled", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, textFrame(0, "a", ""))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		defer srv.Close()
		defer close(release)
		a := newTestAdapter(t, srv.URL, pool())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		st, err := a.ChatStream(ctx, userReq("hi"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = st.Close() }()
		for range 2 { // start and the text delta, already buffered
			if _, err := st.Next(ctx); err != nil {
				t.Fatal(err)
			}
		}
		go cancel() // whether it lands before or during the blocked read, the result is the same
		var ge *gwerr.Error
		_, err = st.Next(ctx)
		if !errors.Is(err, context.Canceled) || errors.As(err, &ge) {
			t.Fatalf("err = %#v, want a bare context.Canceled", err)
		}
	})
}
