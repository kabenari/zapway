package dataplane

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/telemetry"
	"github.com/zapway/zapway/pkg/gwerr"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		must(t, os.MkdirAll("testdata", 0o750))
		must(t, os.WriteFile(path, got, 0o600))
	}
	want, err := os.ReadFile(path) //nolint:gosec // fixed testdata path
	if err != nil {
		t.Fatalf("read golden (run with -update): %v", err)
	}
	if string(want) != string(got) {
		t.Errorf("%s mismatch\n got: %s\nwant: %s", name, got, want)
	}
}

func TestChunkEncoder(t *testing.T) {
	events := []canonical.Event{
		{Type: canonical.EventStart, ID: "chatcmpl-abc", Model: "up-model"},
		{Type: canonical.EventDelta, Delta: canonical.Delta{Role: canonical.RoleAssistant, Text: "Hel"}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{Text: "lo"}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{Reasoning: "thinking"}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{ReasoningSignature: "sig"}}, // no frame
		{Type: canonical.EventDelta, Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: 0, ID: "call_1", Name: "get_weather", Arguments: `{"ci`}}},
		{Type: canonical.EventDelta, Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{Index: 0, Arguments: `ty":"Oslo"}`}}},
		{Type: canonical.EventDelta, Choice: 1, Delta: canonical.Delta{Text: "second choice"}},
		{Type: canonical.EventFinish, FinishReason: canonical.FinishToolCalls},
		{Type: canonical.EventUsage, Usage: &canonical.Usage{PromptTokens: 1}}, // held back: no frame
	}
	enc := newChunkEncoder("chatcmpl-fallback", "prov/model", 1700000000)
	var out strings.Builder
	for _, ev := range events {
		b, err := enc.Encode(ev)
		must(t, err)
		if b != nil {
			out.Write(b)
			out.WriteByte('\n')
		}
	}
	ub, err := enc.UsageChunk(canonical.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, CachedTokens: 3, ReasoningTokens: 2})
	must(t, err)
	out.Write(ub)
	out.WriteByte('\n')
	golden(t, "chunks_basic.golden", []byte(out.String()))
}

func TestChunkEncoderFallbackID(t *testing.T) {
	enc := newChunkEncoder("chatcmpl-fallback", "p/m", 1)
	b, err := enc.Encode(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{Text: "x"}})
	must(t, err)
	if !strings.Contains(string(b), `"id":"chatcmpl-fallback"`) {
		t.Errorf("chunk = %s, want the fallback id", b)
	}
}

func TestEncodeChatResponseNestsUsage(t *testing.T) {
	resp := &canonical.ChatResponse{
		ID: "x", Object: "chat.completion", Created: 1, Model: "p/m",
		Choices: []canonical.Choice{{Message: canonical.Message{Role: canonical.RoleAssistant, Content: canonical.TextContent("hi")}, FinishReason: canonical.FinishStop}},
		Usage:   &canonical.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
		Extra:   canonical.Extra{"vendor": json.RawMessage(`1`)},
	}
	b, err := encodeChatResponse(resp, canonical.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15, CachedTokens: 3, ReasoningTokens: 2})
	must(t, err)
	var got struct {
		Usage map[string]any `json:"usage"`
		Extra json.Number    `json:"vendor"`
	}
	must(t, json.Unmarshal(b, &got))
	if got.Usage["total_tokens"] != float64(15) {
		t.Errorf("usage = %v, want the resolved usage", got.Usage)
	}
	if d, ok := got.Usage["prompt_tokens_details"].(map[string]any); !ok || d["cached_tokens"] != float64(3) {
		t.Errorf("prompt_tokens_details = %v", got.Usage["prompt_tokens_details"])
	}
	if d, ok := got.Usage["completion_tokens_details"].(map[string]any); !ok || d["reasoning_tokens"] != float64(2) {
		t.Errorf("completion_tokens_details = %v", got.Usage["completion_tokens_details"])
	}
	if _, flat := got.Usage["cached_tokens"]; flat {
		t.Error("usage is flat, want nested details")
	}
	if got.Extra != "1" {
		t.Errorf("vendor field lost: %s", b)
	}
	if strings.Count(string(b), `"usage"`) != 1 {
		t.Errorf("usage appears more than once: %s", b)
	}
	if resp.Usage.TotalTokens != 2 {
		t.Error("encodeChatResponse mutated the caller's response")
	}
}

func TestUsageWireOmitsZeroDetails(t *testing.T) {
	m := usageWire(canonical.Usage{PromptTokens: 1, TotalTokens: 1})
	if _, ok := m["prompt_tokens_details"]; ok {
		t.Error("zero cached tokens should omit prompt_tokens_details")
	}
	if _, ok := m["completion_tokens_details"]; ok {
		t.Error("zero reasoning tokens should omit completion_tokens_details")
	}
}

func TestEstimateTokens(t *testing.T) {
	tests := []struct{ bytes, want int }{{0, 0}, {1, 1}, {7, 2}, {35, 10}, {36, 11}, {1_000_000, 285715}}
	for _, tt := range tests {
		if got := estimateTokens(tt.bytes); got != tt.want {
			t.Errorf("estimateTokens(%d) = %d, want %d", tt.bytes, got, tt.want)
		}
	}
}

func TestUsageTallyResolve(t *testing.T) {
	tests := []struct {
		name     string
		tally    usageTally
		prompt   int
		want     canonical.Usage
		wantFrom telemetry.UsageSource
	}{
		{
			name:     "reported wins",
			tally:    usageTally{reported: &canonical.Usage{PromptTokens: 4, CompletionTokens: 6, TotalTokens: 10}, outBytes: 999},
			prompt:   999,
			want:     canonical.Usage{PromptTokens: 4, CompletionTokens: 6, TotalTokens: 10},
			wantFrom: telemetry.UsageProvider,
		},
		{
			name:     "total is filled in when zero",
			tally:    usageTally{reported: &canonical.Usage{PromptTokens: 4, CompletionTokens: 6}},
			want:     canonical.Usage{PromptTokens: 4, CompletionTokens: 6, TotalTokens: 10},
			wantFrom: telemetry.UsageProvider,
		},
		{
			name:     "all-zero report with output falls back to the estimate",
			tally:    usageTally{reported: &canonical.Usage{}, outBytes: 35},
			prompt:   7,
			want:     canonical.Usage{PromptTokens: 2, CompletionTokens: 10, TotalTokens: 12},
			wantFrom: telemetry.UsageEstimated,
		},
		{
			name:     "nothing reported",
			tally:    usageTally{outBytes: 7},
			prompt:   35,
			want:     canonical.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12},
			wantFrom: telemetry.UsageEstimated,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, from := tt.tally.resolve(tt.prompt)
			if got != tt.want || from != tt.wantFrom {
				t.Errorf("resolve = %+v (%s), want %+v (%s)", got, from, tt.want, tt.wantFrom)
			}
		})
	}
}

func TestUsageTallyObserve(t *testing.T) {
	var u usageTally
	u.observe(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{Text: "abc", Reasoning: "de"}})
	u.observe(canonical.Event{Type: canonical.EventDelta, Delta: canonical.Delta{ToolCall: &canonical.ToolCallDelta{Name: "fn", Arguments: "{}"}}})
	if u.outBytes != 3+2+2+2 {
		t.Errorf("outBytes = %d, want 9", u.outBytes)
	}
	u.observe(canonical.Event{Type: canonical.EventUsage, Usage: &canonical.Usage{TotalTokens: 5}})
	if u.reported == nil || u.reported.TotalTokens != 5 {
		t.Errorf("reported = %+v", u.reported)
	}
}

func TestUpstreamErrorTable(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		timedOut  bool
		status    int
		typ, code string
		retry     int64 // seconds
	}{
		{"auth is 502", gwerr.New(gwerr.KindAuth, 401, "", "secret detail"), false, 502, "api_error", "upstream_auth_error", 0},
		{"quota is 429", &gwerr.Error{Kind: gwerr.KindQuota, Status: 429, RetryAfter: 1500e6}, false, 429, "rate_limit_error", "upstream_rate_limited", 2},
		{"retryable is 502", gwerr.New(gwerr.KindRetryable, 503, "", ""), false, 502, "api_error", "upstream_unavailable", 0},
		{"bad_request forwards the message", gwerr.New(gwerr.KindBadRequest, 400, "", "bad param"), false, 400, "invalid_request_error", "upstream_bad_request", 0},
		{"upstream kind is 502", gwerr.New(gwerr.KindUpstream, 418, "", ""), false, 502, "api_error", "upstream_error", 0},
		{"non-gwerr is 502", errString("weird"), false, 502, "api_error", "upstream_error", 0},
		{"our timeout is 504", gwerr.Wrap(gwerr.KindRetryable, context.DeadlineExceeded), false, 504, "api_error", "upstream_timeout", 0},
		{"timedOut flag is 504", gwerr.New(gwerr.KindRetryable, 0, "", ""), true, 504, "api_error", "upstream_timeout", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ae := upstreamError(tt.err, tt.timedOut)
			if ae.Status != tt.status || ae.Type != tt.typ || ae.Code != tt.code {
				t.Errorf("got %d %s %s, want %d %s %s", ae.Status, ae.Type, ae.Code, tt.status, tt.typ, tt.code)
			}
			if got := int64(ae.RetryAfter.Seconds() + 0.999); tt.retry != 0 && got != tt.retry {
				t.Errorf("RetryAfter = %v", ae.RetryAfter)
			}
			if strings.Contains(ae.Message, "secret detail") {
				t.Error("auth detail leaked into the message")
			}
		})
	}
	if ae := upstreamError(gwerr.New(gwerr.KindBadRequest, 400, "", "bad param"), false); ae.Message != "bad param" {
		t.Errorf("bad_request message = %q", ae.Message)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
