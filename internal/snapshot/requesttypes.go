package snapshot

import "github.com/zapway/zapway/internal/store"

// RequestTypes is an org's switched-on request type labelling (WI-87). Callers
// must not mutate it.
type RequestTypes struct {
	OrgID           string
	Model, Backup   string // "provider/model"; Backup may be ""
	PayKeyID        string
	Share           int // percent, 1 to 100
	Keys, Policies  map[string]bool
	DailyCapNanoUSD int64
	Answers         store.RequestAnswers
}

// Covers reports whether k is a key whose requests are labelled.
func (r *RequestTypes) Covers(k *Key) bool {
	return r.Keys[k.ID] || (k.PolicyID != "" && r.Policies[k.PolicyID])
}

// RequestTypes returns the org's labelling, nil when it is off.
func (s *Snapshot) RequestTypes(orgID string) *RequestTypes { return s.requestTypes[orgID] }

func (s *Snapshot) attachRequestTypes(rows []store.RequestTypeSettings) {
	s.requestTypes = map[string]*RequestTypes{}
	set := func(ids []string) map[string]bool {
		m := make(map[string]bool, len(ids))
		for _, id := range ids {
			m[id] = true
		}
		return m
	}
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		s.requestTypes[r.OrgID] = &RequestTypes{OrgID: r.OrgID, Model: r.Model, Backup: r.Backup, PayKeyID: r.PayKeyID,
			Share: r.Share, Keys: set(r.KeyIDs), Policies: set(r.PolicyIDs), DailyCapNanoUSD: r.DailyCapNanoUSD, Answers: r.Answers}
	}
}
