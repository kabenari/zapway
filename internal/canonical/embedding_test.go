package canonical

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestEmbeddingInputShapes(t *testing.T) {
	tests := []struct {
		name                          string
		in                            string
		kind                          EmbeddingInputKind
		items, textBytes, tokenCounts int
	}{
		{"string", `"hello"`, InputText, 1, 5, 0},
		{"strings", `["ab","cde"]`, InputTexts, 2, 5, 0},
		{"tokens", `[1,2,3]`, InputTokens, 1, 0, 3},
		{"token batches", `[[1,2],[3]]`, InputTokenBatches, 2, 0, 3},
		{"padded", " [ 1 , 2 ] ", InputTokens, 1, 0, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var in EmbeddingInput
			if err := json.Unmarshal([]byte(tc.in), &in); err != nil {
				t.Fatal(err)
			}
			if in.Kind() != tc.kind || in.Items() != tc.items || in.TextBytes() != tc.textBytes || in.Tokens() != tc.tokenCounts {
				t.Fatalf("got kind=%d items=%d text=%d tokens=%d", in.Kind(), in.Items(), in.TextBytes(), in.Tokens())
			}
		})
	}
}

func TestEmbeddingInputRejectsInvalid(t *testing.T) {
	const secret = "SENTINEL-INPUT-TEXT"
	many := make([]string, MaxEmbeddingItems+1)
	for i := range many {
		many[i] = `"x"`
	}
	tests := []struct{ name, body string }{
		{"missing", `{"model":"m"}`},
		{"null", `{"model":"m","input":null}`},
		{"empty string", `{"model":"m","input":""}`},
		{"empty array", `{"model":"m","input":[]}`},
		{"empty element", `{"model":"m","input":["` + secret + `",""]}`},
		{"empty token batch", `{"model":"m","input":[[]]}`},
		{"mixed", `{"model":"m","input":["` + secret + `",1]}`},
		{"mixed tokens", `{"model":"m","input":[1,"` + secret + `"]}`},
		{"object", `{"model":"m","input":{"a":"` + secret + `"}}`},
		{"float token", `{"model":"m","input":[1.5]}`},
		{"number", `{"model":"m","input":7}`},
		{"too many", `{"model":"m","input":[` + strings.Join(many, ",") + `]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var r EmbeddingRequest
			err := json.Unmarshal([]byte(tc.body), &r)
			if err == nil {
				t.Fatal("want an error")
			}
			var ie EmbeddingInputError
			if !errors.As(err, &ie) {
				t.Fatalf("want EmbeddingInputError, got %T: %v", err, err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error echoes input: %v", err)
			}
		})
	}
}

func TestEmbeddingInputMarshalIsVerbatim(t *testing.T) {
	for _, s := range []string{`"a\u00e9b"`, `[1, 2,3]`, `["a", "b"]`, `[[1,2],[ 3 ]]`} {
		var in EmbeddingInput
		if err := json.Unmarshal([]byte(s), &in); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		out, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		// json.Marshal compacts Marshaler output, so compare compacted forms
		// for whitespace and the raw field for exact bytes.
		if string(in.raw) != s {
			t.Fatalf("raw = %q, want %q", in.raw, s)
		}
		direct, _ := in.MarshalJSON()
		if string(direct) != s {
			t.Fatalf("MarshalJSON = %q, want %q", direct, s)
		}
		if len(out) == 0 {
			t.Fatal("empty output")
		}
	}
	var zero EmbeddingInput
	if b, _ := zero.MarshalJSON(); string(b) != "null" {
		t.Fatalf("zero value = %q", b)
	}
}

func TestEmbeddingRequestKeepsExtra(t *testing.T) {
	dim := 256
	body := `{"model":"m","input":["a"],"dimensions":256,"encoding_format":"base64","user":"u","input_type":"query","truncate":"END"}`
	var r EmbeddingRequest
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	if r.Dimensions == nil || *r.Dimensions != dim || r.EncodingFormat != "base64" || r.User != "u" {
		t.Fatalf("typed fields: %+v", r)
	}
	if len(r.Extra) != 2 || string(r.Extra["input_type"]) != `"query"` || string(r.Extra["truncate"]) != `"END"` {
		t.Fatalf("extra = %v", r.Extra)
	}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 7 {
		t.Fatalf("keys = %d (%s)", len(m), out)
	}
	if got := strings.Count(string(out), `"input_type"`); got != 1 {
		t.Fatalf("input_type appears %d times", got)
	}
	if string(m["input"]) != `["a"]` {
		t.Fatalf("input = %s", m["input"])
	}
}

func TestEmbeddingResponseMarshalShape(t *testing.T) {
	resp := EmbeddingResponse{
		Object: "list", Model: "m",
		Data: []EmbeddingData{
			{Object: "embedding", Index: 0, Embedding: json.RawMessage(`[0.1, 2e-3,-0.5]`)},
			{Object: "embedding", Index: 1, Embedding: json.RawMessage(`"AAECAw=="`)},
		},
		Usage: &Usage{PromptTokens: 3, TotalTokens: 3},
	}
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Data []struct {
			Embedding json.RawMessage `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	// json.Marshal compacts RawMessage, but never re-encodes numbers.
	if got := string(back.Data[0].Embedding); got != `[0.1,2e-3,-0.5]` {
		t.Fatalf("float vector = %s", got)
	}
	if got := string(back.Data[1].Embedding); got != `"AAECAw=="` {
		t.Fatalf("base64 vector = %s", got)
	}
}

func TestEmbeddingRequestNotMutatedByCopy(t *testing.T) {
	var r EmbeddingRequest
	if err := json.Unmarshal([]byte(`{"model":"a/b","input":"x"}`), &r); err != nil {
		t.Fatal(err)
	}
	up := r
	up.Model = "b"
	if r.Model != "a/b" || up.Model != "b" {
		t.Fatal("copy aliased the original")
	}
}

func BenchmarkEmbeddingInputDecode(b *testing.B) {
	items := make([]string, MaxEmbeddingItems)
	for i := range items {
		items[i] = fmt.Sprintf("%q", fmt.Sprintf("document number %d with some text to embed", i))
	}
	raw := []byte("[" + strings.Join(items, ",") + "]")
	b.ReportAllocs()
	b.SetBytes(int64(len(raw)))
	for b.Loop() {
		var in EmbeddingInput
		if err := in.UnmarshalJSON(raw); err != nil {
			b.Fatal(err)
		}
	}
}
