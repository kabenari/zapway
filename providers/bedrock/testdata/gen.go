//go:build ignore

// Command gen writes upstream.body_base64 of the stream fixtures from their
// human-readable sources in testdata/src/*.events.jsonl. Run it from
// providers/bedrock:
//
//	go run testdata/gen.go
//
// Each source line is one eventstream frame, as JSON:
//
//	{"event": "messageStart", "payload": {"role": "assistant"}}
//	{"exception": "throttlingException", "payload": {"message": "..."}}
//
// Frames are encoded with the AWS eventstream encoder (smithy-go), the same
// framing library the adapter decodes with, so CRCs and header layout are not
// hand-computed. The encoder and decoder share a source of truth, which proves
// the adapter handles the documented framing but not what AWS actually sends:
// that is what `make live-bedrock` is for. gen.go only fills body_base64; it
// never touches request, check or expect.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aws/smithy-go/eventstream"

	"github.com/zapway/zapway/pkg/provider/conformance"
)

type line struct {
	Event     string          `json:"event"`
	Exception string          `json:"exception"`
	Payload   json.RawMessage `json:"payload"`
}

func main() {
	srcs, err := filepath.Glob("testdata/src/*.events.jsonl")
	if err != nil || len(srcs) == 0 {
		fatal("no sources under testdata/src: %v", err)
	}
	for _, src := range srcs {
		name := strings.TrimSuffix(filepath.Base(src), ".events.jsonl")
		body, err := encode(src)
		if err != nil {
			fatal("%s: %v", src, err)
		}
		path := filepath.Join("testdata", name+".json")
		lf, err := conformance.LoadFixtureFile(path)
		if err != nil {
			fatal("%s: %v", path, err)
		}
		lf.Upstream.BodyBase64 = base64.StdEncoding.EncodeToString(body)
		if err := conformance.WriteFixture(path, &lf.Fixture); err != nil {
			fatal("%s: %v", path, err)
		}
		fmt.Printf("wrote %s (%d bytes of eventstream)\n", path, len(body))
	}
}

func encode(src string) ([]byte, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out bytes.Buffer
	enc := eventstream.NewEncoder()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		var l line
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		var msg eventstream.Message
		msg.Headers.Set(":content-type", eventstream.StringValue("application/json"))
		switch {
		case l.Event != "":
			msg.Headers.Set(":message-type", eventstream.StringValue("event"))
			msg.Headers.Set(":event-type", eventstream.StringValue(l.Event))
		case l.Exception != "":
			msg.Headers.Set(":message-type", eventstream.StringValue("exception"))
			msg.Headers.Set(":exception-type", eventstream.StringValue(l.Exception))
		default:
			return nil, fmt.Errorf("line %d: need \"event\" or \"exception\"", n)
		}
		msg.Payload = []byte(l.Payload)
		if err := enc.Encode(&out, msg); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
	}
	return out.Bytes(), sc.Err()
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "gen: "+format+"\n", args...)
	os.Exit(1)
}
