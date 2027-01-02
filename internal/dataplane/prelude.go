package dataplane

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/zapway/zapway/internal/policy"
	"github.com/zapway/zapway/internal/snapshot"
)

// authPolicy authenticates, fills the event identity fields and resolves the
// effective policy. It writes the 401 or the 500 policy_invalid and reports
// ok=false on failure. It runs before the body is read, so an unauthenticated
// caller learns nothing about the request it sent.
func (c *call) authPolicy() (snap *snapshot.Snapshot, key *snapshot.Key, eff *policy.Effective, ok bool) {
	snap = c.h.snaps.Current()
	key, authed := c.identify(snap)
	if !authed {
		c.ev.ErrorKind = errUnauthorized.Code
		if c.job == nil {
			c.h.refuseKey(c.w, c.r, c.ev.Surface)
		} else {
			writeUnauthorized(c.w, c.ev.Surface)
		}
		return nil, nil, nil, false
	}
	c.ev.OrgID, c.ev.KeyID, c.ev.UserID, c.ev.TeamID = key.OrgID, key.ID, key.UserID, key.TeamID
	c.ri.keyID = key.ID
	// A job's own key needs no address: the gateway makes that request.
	if c.job == nil && !c.h.sourceAllowed(c.r, key) {
		c.reject(errSourceNotAllowed)
		return nil, nil, nil, false
	}

	if why := blocked(snap, key); why != nil {
		c.reject(*why)
		return nil, nil, nil, false
	}
	if c.job == nil && snap.WatchAddresses() {
		c.h.addresses.record(key.ID, c.h.opts.Proxies.IP(c.r))
	}

	// A stored policy that cannot be parsed fails closed: skipping it could drop
	// a deny rule.
	eff, err := c.h.policy.Resolve(snap, key)
	if err != nil {
		c.policyInvalid(key, err)
		return nil, nil, nil, false
	}
	if !eff.Complete() {
		c.reject(errKeyLimitsMissing)
		return nil, nil, nil, false
	}
	// A judge keeps nothing, so a key that keeps no data may pay for one.
	if c.job != nil && !c.job.judge && eff.ZeroRetention() {
		c.reject(errJobZeroRetention)
		return nil, nil, nil, false
	}
	if (c.job == nil || !c.job.forRoute) && !c.acquire(key, eff) {
		return nil, nil, nil, false
	}
	c.startCapture(eff)
	return snap, key, eff, true
}

// acquire takes a parallel-request slot, held until finish. It writes the 429
// itself when it returns false.
func (c *call) acquire(key *snapshot.Key, eff *policy.Effective) bool {
	release, err := c.h.adm.Acquire(key.ID, eff.MaxParallel())
	if err != nil {
		c.reject(quotaError(c.ev.Surface, err))
		return false
	}
	c.release = release
	return true
}

// policyInvalid rejects a request whose stored policy cannot be parsed.
func (c *call) policyInvalid(key *snapshot.Key, err error) {
	c.h.log.Error("policy resolution failed", "trace_id", c.ev.TraceID, "key_id", key.ID, "error", err.Error())
	c.reject(apiError{Status: http.StatusInternalServerError, Type: typeAPI, Code: "policy_invalid", Message: "The access policy for this key is invalid."})
}

// metadataAndModel parses x-gw-metadata, checks required metadata, then runs
// CheckRequested on the requested name. The name is checked before any lookup,
// so a caller cannot probe which disallowed slugs exist: a disallowed name is
// 403 whether or not it exists. It returns the parsed tags and writes the error
// itself when ok is false.
func (c *call) metadataAndModel(eff *policy.Effective, model string) (tags map[string]string, ok bool) {
	tags, err := parseMetadata(c.r.Header.Get(headerMetadata))
	if err != nil {
		c.invalidMetadata(err)
		return nil, false
	}
	if !c.checkTagsAndModel(eff, tags, model) {
		return nil, false
	}
	return tags, true
}

func (c *call) invalidMetadata(err error) {
	c.reject(apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "invalid_metadata", Message: err.Error()})
}

// checkTagsAndModel records the tags, then checks required metadata and the
// requested name. It writes the error itself when it returns false.
func (c *call) checkTagsAndModel(eff *policy.Effective, tags map[string]string, model string) bool {
	c.ev.Tags = tags
	if err := eff.CheckMetadata(tags); err != nil {
		var me *policy.MissingMetadataError
		keys := ""
		if errors.As(err, &me) {
			keys = strings.Join(me.Keys, ", ")
		}
		c.reject(apiError{Status: http.StatusBadRequest, Type: typeInvalidRequest, Code: "missing_metadata", Message: fmt.Sprintf("Missing required metadata: %s.", keys)})
		return false
	}
	if err := eff.CheckRequested(model); err != nil {
		c.reject(policyError(err, model))
		return false
	}
	return true
}
