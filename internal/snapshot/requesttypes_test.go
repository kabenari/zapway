package snapshot

import (
	"testing"
	"time"

	"github.com/zapway/zapway/internal/store"
)

func TestSnapshotCarriesSwitchedOnRequestTypes(t *testing.T) {
	f := newFakeSource(fakeData{requestTypes: []store.RequestTypeSettings{
		{OrgID: "on", Enabled: true, Model: "p/m", Share: 10, KeyIDs: []string{"k1"}, PolicyIDs: []string{"pol"}},
		{OrgID: "off", Model: "p/m", KeyIDs: []string{"k1"}},
	}})
	s, err := Build(t.Context(), f, nil, 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if s.RequestTypes("off") != nil {
		t.Error("a switched-off row is in the snapshot")
	}
	r := s.RequestTypes("on")
	if r == nil || r.Model != "p/m" || r.Share != 10 {
		t.Fatalf("row = %+v", r)
	}
	for k, want := range map[*Key]bool{{ID: "k1"}: true, {ID: "k2"}: false, {ID: "k3", PolicyID: "pol"}: true, {ID: "k4", PolicyID: "x"}: false} {
		if r.Covers(k) != want {
			t.Errorf("Covers(%s) = %v, want %v", k.ID, !want, want)
		}
	}
}
