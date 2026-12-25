package sse

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReaderFrames(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []Frame
	}{
		{"data only", "data: a\n\ndata: b\n\n", []Frame{{Data: []byte("a")}, {Data: []byte("b")}}},
		{"event and data", "event: message_start\ndata: {\"x\":1}\n\n", []Frame{{Event: "message_start", Data: []byte(`{"x":1}`)}}},
		{"multi-line data joined by newline", "data: a\ndata: b\ndata: c\n\n", []Frame{{Data: []byte("a\nb\nc")}}},
		{"comments and id and retry are skipped", ": keep-alive\nid: 7\nretry: 100\ndata: a\n\n", []Frame{{Data: []byte("a")}}},
		{"CRLF", "event: e\r\ndata: a\r\n\r\ndata: b\r\n\r\n", []Frame{{Event: "e", Data: []byte("a")}, {Data: []byte("b")}}},
		{"frame cut by EOF is returned then EOF", "data: a\n\ndata: tail", []Frame{{Data: []byte("a")}, {Data: []byte("tail")}}},
		{"blank lines between frames", "\n\ndata: a\n\n\n\n", []Frame{{Data: []byte("a")}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := NewReader(strings.NewReader(tc.in), 1<<10)
			for i, want := range tc.want {
				got, err := r.Next()
				if err != nil {
					t.Fatalf("frame %d: %v", i, err)
				}
				if got.Event != want.Event || string(got.Data) != string(want.Data) {
					t.Errorf("frame %d = {%q %q}, want {%q %q}", i, got.Event, got.Data, want.Event, want.Data)
				}
			}
			if _, err := r.Next(); !errors.Is(err, io.EOF) {
				t.Errorf("after last frame err = %v, want EOF", err)
			}
		})
	}
}

func TestReaderFrameTooLarge(t *testing.T) {
	tests := []struct{ name, in string }{
		{"single long line", "data: " + strings.Repeat("x", 100) + "\n\n"},
		{"many lines joined", strings.Repeat("data: "+strings.Repeat("x", 20)+"\n", 10) + "\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := NewReader(strings.NewReader(tc.in), 64)
			if _, err := r.Next(); !errors.Is(err, ErrFrameTooLarge) {
				t.Errorf("err = %v, want ErrFrameTooLarge", err)
			}
		})
	}
}
