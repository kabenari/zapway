package dataplane

// Request logging (WI-29). Bodies are held only when the effective policy
// allows tracing, leave the request only inside the usage event, and never
// include a header. Credentials a body can itself carry (MCP servers and tools)
// are redacted, and each body is capped.

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/telemetry"
)

const (
	// maxTraceBody caps each logged body.
	maxTraceBody = 256 << 10
	// teeLimit is what is kept of a response before redaction, so that a JSON
	// reply somewhat over the cap can still be parsed.
	teeLimit = 2 * maxTraceBody

	redacted     = "[redacted]"
	truncatedTag = "\n[truncated]"
)

// startCapture turns request logging on for this request if eff allows it.
func (c *call) startCapture(eff *policy.Effective) {
	// A benchmark's or skill run's prompts and answers are kept only with it,
	// and a judge's question repeats somebody else's text.
	if !eff.Tracing() || c.source == SourceBenchmark || c.source == SourceSkill || c.source == SourceGuardrail ||
		c.source == SourceRequestTypes {
		return
	}
	c.capture = true
	c.w.tee = &bytes.Buffer{}
}

// keepRequest holds the request body of a traced request.
func (c *call) keepRequest(raw []byte) {
	if c.capture {
		c.reqBody = raw
	}
}

// attachTrace puts the bodies on the usage event. It is called once, as the
// request ends.
func (c *call) attachTrace() {
	if !c.capture {
		return
	}
	req := capBody(redactBody(c.reqBody), false)
	resp := capBody(redactBody(c.w.tee.Bytes()), c.w.teeFull)
	c.ev.Trace = &telemetry.Trace{Request: req, Response: resp}
}

// capBody returns a private copy of b, cut to maxTraceBody.
func capBody(b []byte, cut bool) []byte {
	if len(b) > maxTraceBody {
		b, cut = b[:maxTraceBody], true
	}
	out := make([]byte, 0, len(b)+len(truncatedTag))
	out = append(out, b...)
	if cut {
		out = append(out, truncatedTag...)
	}
	return out
}

// redactBody removes MCP server tokens and tool headers from a JSON body or an
// SSE stream. Anything that mentions MCP and cannot be parsed, but may hold a
// credential, is replaced whole.
func redactBody(b []byte) []byte {
	if !mentionsMCP(b) {
		return b
	}
	if out, ok := redactJSON(b); ok {
		return out
	}
	lines := bytes.Split(b, []byte("\n"))
	sse := false
	for i, l := range lines {
		data, ok := bytes.CutPrefix(l, []byte("data:"))
		if !ok {
			if len(l) > 0 && !bytes.HasPrefix(l, []byte("event:")) && mayHoldCredential(l) {
				lines[i] = []byte(redacted)
			}
			continue
		}
		sse = true
		if !mentionsMCP(data) {
			continue
		}
		if out, ok := redactJSON(bytes.TrimSpace(data)); ok {
			lines[i] = append([]byte("data: "), out...)
		} else if mayHoldCredential(data) {
			lines[i] = []byte("data: " + redacted)
		}
	}
	if !sse && mayHoldCredential(b) {
		return []byte(redacted)
	}
	return bytes.Join(lines, []byte("\n"))
}

func mentionsMCP(b []byte) bool { return bytes.Contains(b, []byte("mcp")) }

func mayHoldCredential(b []byte) bool {
	return mentionsMCP(b) && (bytes.Contains(b, []byte("authorization")) || bytes.Contains(b, []byte(`"headers"`)))
}

// redactJSON redacts one JSON document; ok is false when b is not one.
func redactJSON(b []byte) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return nil, false
	}
	redactValue(v, false)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, false
	}
	return bytes.TrimRight(out.Bytes(), "\n"), true
}

// redactValue walks v. inMCP is true inside an mcp_servers list or an object
// whose type mentions mcp.
func redactValue(v any, inMCP bool) {
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			redactValue(x, inMCP)
		}
	case map[string]any:
		if typ, _ := t["type"].(string); strings.Contains(typ, "mcp") {
			inMCP = true
		}
		for k, x := range t {
			switch strings.ToLower(k) {
			case "authorization_token", "authorization", "headers":
				if inMCP && x != nil {
					t[k] = redacted
					continue
				}
			}
			redactValue(x, inMCP || k == "mcp_servers")
		}
	}
}
