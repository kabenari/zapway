package skilltrigger

import (
	"context"
	"strings"
	"testing"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/store"
)

type fakeStore struct {
	store.Store
	notify bool
}

func (f fakeStore) GetSkillTrigger(context.Context, string) (store.SkillTrigger, error) {
	return store.SkillTrigger{Notify: f.notify}, nil
}

func (fakeStore) GetSkill(context.Context, string) (store.Skill, error) {
	return store.Skill{Name: "digest"}, nil
}

func (fakeStore) GetVirtualKey(context.Context, string) (store.VirtualKey, error) {
	team := "team_1"
	return store.VirtualKey{TeamID: &team}, nil
}

type published struct{ events []alerts.Event }

func (p *published) Wants(context.Context, string, string, string) (bool, error) { return true, nil }
func (p *published) Seen(context.Context, string, string) error                  { return nil }
func (p *published) Publish(_ context.Context, e alerts.Event) error {
	p.events = append(p.events, e)
	return nil
}

func TestFinishedRunIsPublished(t *testing.T) {
	run := store.SkillRun{ID: "run_1", OrgID: "org_1", KeyID: "key_1", SkillID: "skill_1", TriggerID: "trg_1", Status: "done"}
	for _, notify := range []bool{true, false} {
		p := &published{}
		e := New(Config{Store: fakeStore{notify: notify}})
		e.SetAlerts(p)
		e.Finished(run)
		if !notify {
			if len(p.events) != 0 {
				t.Fatalf("published %+v without notify", p.events)
			}
			continue
		}
		if len(p.events) != 1 {
			t.Fatalf("published %d events", len(p.events))
		}
		got := p.events[0]
		if got.Key != "skill_run:run_1" || got.Kind != alerts.KindSkillRun || got.TeamID != "team_1" || got.Lasting ||
			!strings.Contains(got.Text, "The skill digest ran") {
			t.Fatalf("event = %+v", got)
		}
	}
}
