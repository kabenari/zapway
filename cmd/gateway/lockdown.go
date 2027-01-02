package main

import (
	"sync/atomic"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/security"
)

// wrongKeySources hands the data plane's wrong-key counts to the security
// checks, which start first.
type wrongKeySources struct {
	p atomic.Pointer[dataplane.WrongKeys]
}

func (s *wrongKeySources) set(k *dataplane.WrongKeys) { s.p.Store(k) }

func (s *wrongKeySources) list(min int) []security.WrongKeySource {
	k := s.p.Load()
	if k == nil {
		return nil
	}
	var out []security.WrongKeySource
	for _, c := range k.Sources(min) {
		out = append(out, security.WrongKeySource{Address: c.Address, Count: c.Count})
	}
	return out
}

func alertSenders(cfg config) []alerts.Sender {
	if cfg.Alerts == nil {
		return nil
	}
	return cfg.Alerts.senders
}
