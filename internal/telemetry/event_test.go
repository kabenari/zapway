package telemetry

import (
	"reflect"
	"strings"
	"testing"
)

func TestNopSinkDropsEvents(t *testing.T) {
	var s Sink = NopSink{}
	s.Emit(Event{TraceID: "t"}) // must not panic or block
}

// TestEventHasNoBodyFields pins the privacy-by-construction claim: no field
// name suggests a place for prompts, completions, headers or secrets. The one
// exception is Trace, the optional traced payload, which must stay a *Trace.
func TestEventHasNoBodyFields(t *testing.T) {
	banned := []string{"body", "prompt", "content", "message", "header", "secret", "credential", "text", "completion"}
	typ := reflect.TypeFor[Event]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Name == "Trace" {
			if f.Type != reflect.TypeFor[*Trace]() {
				t.Errorf("Event.Trace has type %v, want *Trace", f.Type)
			}
			continue
		}
		name := strings.ToLower(f.Name)
		for _, b := range banned {
			if strings.Contains(name, b) {
				t.Errorf("Event.%s looks like it can hold request content (%q)", f.Name, b)
			}
		}
	}
}
