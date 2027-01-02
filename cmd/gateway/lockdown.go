package main

import (
	"sync/atomic"

	"github.com/zapway/zapway/internal/alerts"
	"github.com/zapway/zapway/internal/dataplane"
	"github.com/zapway/zapway/internal/security"
	"github.com/zapway/zapway/internal/store"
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

// addressSource hands the data plane's noted networks to auto-protect.
type addressSource struct {
	p atomic.Pointer[dataplane.Addresses]
}

func (s *addressSource) drain() []store.KeyAddress {
	a := s.p.Load()
	if a == nil {
		return nil
	}
	var out []store.KeyAddress
	for _, n := range a.Drain() {
		out = append(out, store.KeyAddress{KeyID: n.KeyID, Address: n.Network, FirstSeen: n.At, LastSeen: n.At})
	}
	return out
}

func alertSenders(cfg config) []alerts.Sender {
	if cfg.Alerts == nil {
		return nil
	}
	return cfg.Alerts.senders
}
