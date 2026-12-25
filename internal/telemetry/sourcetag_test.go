package telemetry

import (
	"slices"
	"testing"
)

func TestSliceTagsKeepsSourceTag(t *testing.T) {
	got := sliceTags(map[string]string{"a": "1", "b": "2", "c": "3", "d": "4", "gw.source": "playground", "z": "9"}, 4)
	want := []string{"gw.source=playground", "a=1", "b=2", "c=3"}
	if !slices.Equal(got, want) {
		t.Errorf("sliceTags = %v, want %v", got, want)
	}
}
