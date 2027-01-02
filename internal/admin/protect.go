package admin

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/security"
	"github.com/zapway/zapway/internal/settings"
	"github.com/zapway/zapway/internal/store"
)

// Auto-protect and the emergency stop (WI-82).

type keyProtection struct {
	KeyID   string `json:"key_id"`
	KeyName string `json:"key_name"`
	Exempt  bool   `json:"exempt"`
	// PausedAt is null unless the key is paused now.
	PausedAt *time.Time `json:"paused_at"`
	// WouldPauseAt is when record-only mode last would have paused it.
	WouldPauseAt *time.Time `json:"would_pause_at"`
	Reason       string     `json:"reason"`
}

type protectionStatus struct {
	Mode string `json:"mode"`
	// Available is false while security checks are off: nothing is judged.
	Available bool       `json:"available"`
	StoppedAt *time.Time `json:"stopped_at"`
	// Keys are those with something to show: paused, noted or exempt.
	Keys []keyProtection `json:"keys"`
}

func toKeyProtection(k store.VirtualKey, p store.KeyProtection) keyProtection {
	return keyProtection{KeyID: k.ID, KeyName: k.Name, Exempt: p.Exempt, PausedAt: timeOrNil(p.PausedAt),
		WouldPauseAt: timeOrNil(p.WouldPauseAt), Reason: p.Reason}
}

// securityOn reports whether the security checks, and so auto-protect, run.
func (a *api) securityOn(ctx context.Context) bool {
	return a.security != nil && a.settings.On(ctx, settings.SecurityChecks)
}

func (a *api) setting(ctx context.Context, key, fallback string) (string, error) {
	v, err := a.st.GetSetting(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return fallback, nil
	}
	if err != nil {
		return "", mapStoreError(opRead, err)
	}
	return v, nil
}

func (a *api) protectionStatus(ctx context.Context) (protectionStatus, error) {
	out := protectionStatus{Available: a.securityOn(ctx), Keys: []keyProtection{}}
	var err error
	if out.Mode, err = a.setting(ctx, store.SettingProtectMode, store.ProtectOff); err != nil {
		return out, err
	}
	stopped, err := a.setting(ctx, store.SettingTrafficStopped, "")
	if err != nil {
		return out, err
	}
	if ms, err := strconv.ParseInt(stopped, 10, 64); err == nil {
		out.StoppedAt = timeOrNil(time.UnixMilli(ms))
	}
	states, err := a.st.ListKeyProtections(ctx)
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	keys, err := a.st.ListVirtualKeys(ctx, principalFrom(ctx).User.OrgID)
	if err != nil {
		return out, mapStoreError(opRead, err)
	}
	byID := map[string]store.VirtualKey{}
	for _, k := range keys {
		byID[k.ID] = k
	}
	for _, p := range states {
		if k, ok := byID[p.KeyID]; ok && (p.Exempt || !p.PausedAt.IsZero() || !p.WouldPauseAt.IsZero()) {
			out.Keys = append(out.Keys, toKeyProtection(k, p))
		}
	}
	// Paused keys first: they wait for a person.
	slices.SortStableFunc(out.Keys, func(x, y keyProtection) int {
		switch {
		case (x.PausedAt != nil) == (y.PausedAt != nil):
			return 0
		case x.PausedAt != nil:
			return -1
		}
		return 1
	})
	return out, nil
}

func (a *api) writeProtection(w http.ResponseWriter, r *http.Request) error {
	s, err := a.protectionStatus(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, s)
	return nil
}

type protectionRequest struct {
	Mode string `json:"mode"`
}

func (a *api) putProtection(w http.ResponseWriter, r *http.Request) error {
	var req protectionRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	switch req.Mode {
	case store.ProtectOff:
	case store.ProtectRecord, store.ProtectOn:
		if !a.securityOn(r.Context()) {
			return conflict("security_checks_off", "auto-protect runs with the security checks, which are turned off (Settings page or GW_SECURITY_CHECKS)")
		}
	default:
		return badRequest("mode must be off, record or on")
	}
	if err := a.st.SetProtectMode(r.Context(), req.Mode); err != nil {
		return mapStoreError(opWrite, err)
	}
	return a.writeProtection(w, r)
}

func (a *api) keyProtectionOf(ctx context.Context, k store.VirtualKey) (keyProtection, error) {
	states, err := a.st.ListKeyProtections(ctx)
	if err != nil {
		return keyProtection{}, mapStoreError(opRead, err)
	}
	var p store.KeyProtection
	if i := slices.IndexFunc(states, func(p store.KeyProtection) bool { return p.KeyID == k.ID }); i >= 0 {
		p = states[i]
	}
	return toKeyProtection(k, p), nil
}

func (a *api) getKeyProtection(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	p, err := a.keyProtectionOf(ctx, k)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, p)
	return nil
}

type keyProtectionRequest struct {
	Exempt *bool `json:"exempt"`
}

func (a *api) putKeyProtection(w http.ResponseWriter, r *http.Request) error {
	var req keyProtectionRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Exempt == nil {
		return badRequest("exempt is required")
	}
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := a.st.SetKeyExempt(ctx, k.ID, *req.Exempt); err != nil {
		return mapStoreError(opWrite, err)
	}
	return a.getKeyProtection(w, r)
}

// resumeKey turns a paused key back on.
func (a *api) resumeKey(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	k, err := a.orgKey(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	was, err := a.st.ResumeKey(ctx, k.ID, a.now().Add(security.ResumeQuiet))
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	if !was {
		return conflict("key_not_paused", "the key is not paused")
	}
	return a.getKeyProtection(w, r)
}

type confirmRequest struct {
	Confirm string `json:"confirm"`
}

func (a *api) switchTraffic(w http.ResponseWriter, r *http.Request, word string, at time.Time) error {
	var req confirmRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Confirm != word {
		return badRequest(`send {"confirm": "` + word + `"} to confirm`)
	}
	if err := a.st.SetTrafficStopped(r.Context(), at); err != nil {
		return mapStoreError(opWrite, err)
	}
	return a.writeProtection(w, r)
}

func (a *api) stopTraffic(w http.ResponseWriter, r *http.Request) error {
	return a.switchTraffic(w, r, "STOP", a.now())
}

func (a *api) startTraffic(w http.ResponseWriter, r *http.Request) error {
	return a.switchTraffic(w, r, "START", time.Time{})
}
