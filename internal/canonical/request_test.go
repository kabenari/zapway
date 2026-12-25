package canonical

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestChatRequestExtraRoundTrip(t *testing.T) {
	in := `{"model":"m","messages":[{"role":"user","content":"hi"}],"vendor_flag":true,"logit_bias":{"50256":-100},"Model2":1}`
	var r ChatRequest
	if err := json.Unmarshal([]byte(in), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Extra) != 3 || string(r.Extra["vendor_flag"]) != "true" {
		t.Fatalf("extra = %v", r.Extra)
	}
	out1, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	out2, _ := json.Marshal(r)
	if !bytes.Equal(out1, out2) {
		t.Fatal("output not deterministic")
	}
	var back ChatRequest
	if err := json.Unmarshal(out1, &back); err != nil {
		t.Fatal(err)
	}
	if string(back.Extra["logit_bias"]) != `{"50256":-100}` || back.Model != "m" {
		t.Fatalf("round trip lost data: %s", out1)
	}

	t.Run("typed field wins over a conflicting Extra key", func(t *testing.T) {
		r := ChatRequest{Model: "typed", Extra: Extra{"model": json.RawMessage(`"extra"`)}}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if m["model"] != "typed" {
			t.Fatalf("got %s", b)
		}
	})

	t.Run("known field names in any case do not become Extra", func(t *testing.T) {
		var r ChatRequest
		if err := json.Unmarshal([]byte(`{"MODEL":"m"}`), &r); err != nil {
			t.Fatal(err)
		}
		if r.Model != "m" || len(r.Extra) != 0 {
			t.Fatalf("model=%q extra=%v", r.Model, r.Extra)
		}
	})
}

func TestChatRequestStopStringOrArray(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"single string", `{"stop":"x"}`, []string{"x"}},
		{"array", `{"stop":["x","y"]}`, []string{"x", "y"}},
		{"null", `{"stop":null}`, nil},
		{"absent", `{}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r ChatRequest
			if err := json.Unmarshal([]byte(tt.in), &r); err != nil {
				t.Fatal(err)
			}
			if len(r.Stop) != len(tt.want) {
				t.Fatalf("stop = %v, want %v", r.Stop, tt.want)
			}
			for i := range tt.want {
				if r.Stop[i] != tt.want[i] {
					t.Fatalf("stop = %v, want %v", r.Stop, tt.want)
				}
			}
		})
	}
	var r ChatRequest
	if err := json.Unmarshal([]byte(`{"stop":5}`), &r); err == nil {
		t.Fatal("expected error for numeric stop")
	}
}

func TestChatRequestOutputLimit(t *testing.T) {
	ten, twenty := 10, 20
	tests := []struct {
		name string
		req  ChatRequest
		want *int
	}{
		{"max_completion_tokens wins", ChatRequest{MaxTokens: &ten, MaxCompletionTokens: &twenty}, &twenty},
		{"falls back to max_tokens", ChatRequest{MaxTokens: &ten}, &ten},
		{"neither is nil", ChatRequest{}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.req.OutputLimit(); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestChatRequestPointerFieldsDistinguishZero(t *testing.T) {
	var r ChatRequest
	if err := json.Unmarshal([]byte(`{"temperature":0,"max_tokens":0,"seed":0}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Temperature == nil || *r.Temperature != 0 || r.MaxTokens == nil || r.Seed == nil {
		t.Fatalf("zero values lost: %+v", r)
	}
	if r.TopP != nil {
		t.Fatal("unset top_p should be nil")
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	if string(m["temperature"]) != "0" || string(m["max_tokens"]) != "0" {
		t.Fatalf("zero values not re-encoded: %s", b)
	}
	if _, ok := m["top_p"]; ok {
		t.Fatal("unset top_p was encoded")
	}
}
