package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/zapway/zapway/internal/canonical"
	"github.com/zapway/zapway/internal/netguard"
	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
	"github.com/zapway/zapway/pkg/gwerr"
	"github.com/zapway/zapway/pkg/provider"
)

const (
	probeTimeout     = 15 * time.Second
	probeChatTimeout = 30 * time.Second
	probeMaxTokens   = 16
)

// Test connection outcomes and methods.
const (
	testOK          = "ok"
	testFailed      = "failed"
	testUnsupported = "unsupported"

	methodIdentity   = "identity"
	methodListModels = "list_models"
	methodChat       = "chat"
)

type connectionTestRequest struct {
	ModelID string `json:"model_id"`
}

type connectionTestDTO struct {
	Status    string            `json:"status"`
	Method    string            `json:"method"`
	Identity  string            `json:"identity"`
	Details   map[string]string `json:"details"`
	Message   string            `json:"message"`
	LatencyMS int64             `json:"latency_ms"`
}

// liveProvider builds an initialised adapter for a stored provider with its
// decrypted, enabled credentials. It is for admin actions only: the data plane
// builds its own targets from the snapshot.
func (a *api) liveProvider(ctx context.Context, row store.Provider) (provider.Provider, error) {
	p, _, err := a.liveProviderCreds(ctx, row)
	return p, err
}

// liveProviderCreds is liveProvider that also returns the decrypted credentials,
// for a caller that has to keep them out of what it shows.
func (a *api) liveProviderCreds(ctx context.Context, row store.Provider) (provider.Provider, []provider.Credential, error) {
	stored, err := a.st.ListCredentials(ctx, row.ID)
	if err != nil {
		return nil, nil, mapStoreError(opRead, err)
	}
	var creds []provider.Credential
	for _, c := range stored {
		if !c.Enabled {
			continue
		}
		if a.cipher == nil {
			return nil, nil, errNoMasterKey()
		}
		secret, err := a.cipher.Decrypt(c.Ciphertext, secrets.CredentialAAD(c.ID))
		if err != nil {
			return nil, nil, apiError{Status: http.StatusConflict, Code: codeInvalidProviderCfg,
				Message: "a stored credential cannot be decrypted with the current GW_MASTER_KEY", Err: err}
		}
		creds = append(creds, provider.Credential{ID: c.ID, Label: c.Label, Secret: secret, Weight: c.Weight})
	}

	manifest, ok := a.reg.Manifest(row.Type)
	if !ok {
		return nil, nil, apiError{Status: http.StatusBadRequest, Code: codeUnknownProviderType, Message: "unknown provider type"}
	}
	cfg := provider.Config{ProviderID: row.ID, Slug: row.Slug, BaseURL: row.BaseURL, Logger: a.log, HTTPClient: a.upstream}
	var kv map[string]json.RawMessage
	if len(row.Settings) > 0 {
		if err := json.Unmarshal(row.Settings, &kv); err != nil {
			return nil, nil, apiError{Status: http.StatusBadRequest, Code: codeInvalidProviderCfg, Message: "settings must be a JSON object", Err: err}
		}
	}
	if v, ok := kv[settingsAuthMode]; ok {
		if err := json.Unmarshal(v, &cfg.AuthMode); err != nil {
			return nil, nil, apiError{Status: http.StatusBadRequest, Code: codeInvalidProviderCfg, Message: "settings auth_mode must be a string", Err: err}
		}
		delete(kv, settingsAuthMode)
	}
	// Mirrors internal/dataplane/targets.go: no mode and no credential means
	// the "none" mode where the type has one.
	if cfg.AuthMode == "" && len(creds) == 0 {
		if _, ok := manifest.Mode("none"); ok {
			cfg.AuthMode = "none"
		}
	}
	if len(kv) > 0 {
		if cfg.Settings, err = json.Marshal(kv); err != nil {
			return nil, nil, apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
		}
	}
	if err := a.checkIdentity(row); err != nil {
		return nil, nil, err
	}
	p, err := a.reg.New(row.Type)
	if err != nil {
		return nil, nil, apiError{Status: http.StatusBadRequest, Code: codeUnknownProviderType, Message: "unknown provider type", Err: err}
	}
	if err := p.Init(cfg, provider.StaticPool(creds...)); err != nil {
		if errors.Is(err, provider.ErrInvalidConfig) {
			// Init errors never contain credentials (WI-7).
			return nil, nil, apiError{Status: http.StatusBadRequest, Code: codeInvalidProviderCfg, Message: err.Error(), Err: err}
		}
		return nil, nil, apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	return p, creds, nil
}

// testConnection verifies a provider's credentials. An upstream failure is a
// successful API call with status "failed".
func (a *api) testConnection(w http.ResponseWriter, r *http.Request) error {
	var req connectionTestRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	ctx := r.Context()
	row, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	var model store.Model
	if req.ModelID != "" {
		model, err = a.st.GetModel(ctx, req.ModelID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && model.ProviderID != row.ID) {
			return invalidReference("model_id does not refer to a model of this provider")
		}
		if err != nil {
			return mapStoreError(opRead, err)
		}
	}
	p, err := a.liveProvider(ctx, row)
	if err != nil {
		return err
	}

	timeout := probeTimeout
	if req.ModelID != "" {
		timeout = probeChatTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := a.now()
	out := connectionTestDTO{Status: testOK, Details: map[string]string{}}
	switch tester, ok := p.(provider.ConnectionTester); {
	case req.ModelID != "":
		out.Method = methodChat
		limit := probeMaxTokens
		_, err = p.Chat(pctx, &canonical.ChatRequest{Model: model.UpstreamID, MaxTokens: &limit,
			Messages: []canonical.Message{{Role: "user", Content: canonical.TextContent("ping")}}})
		out.Details["model"] = model.Name
	case ok:
		out.Method = methodIdentity
		var res provider.ConnectionResult
		res, err = tester.TestConnection(pctx)
		out.Identity = res.Identity
		for k, v := range res.Details {
			out.Details[k] = v
		}
	default:
		out.Method = methodListModels
		var models []provider.ModelInfo
		models, err = p.ListModels(pctx)
		if err == nil {
			out.Details["models"] = strconv.Itoa(len(models))
		}
	}
	out.LatencyMS = a.now().Sub(start).Milliseconds()
	switch {
	case errors.Is(err, provider.ErrNotSupported):
		out.Status, out.Method = testUnsupported, ""
		out.Message = "This provider type cannot be tested without a model. Add a model, then test with it."
	case err != nil:
		out.Status, out.Message = testFailed, probeMessage(err)
	default:
		out.Message = "Connection succeeded."
	}
	// The error itself is not logged: upstream messages can echo key material.
	a.log.Info("connection test", "provider", row.Slug, "status", out.Status, "method", out.Method)
	writeJSON(w, http.StatusOK, out)
	return nil
}

// probeMessage describes an adapter failure with fixed text and the upstream
// status only. It never includes upstream or driver text.
func probeMessage(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "The provider did not answer in time."
	}
	if errors.Is(err, provider.ErrNoCredentials) {
		return "No enabled credential. Add one first."
	}
	var ge *gwerr.Error
	if !errors.As(err, &ge) || ge == nil {
		return "The test failed."
	}
	msg := "The provider returned an error."
	if errors.Is(err, netguard.ErrBlocked) {
		return "The provider's address is blocked. Private hosts must be listed in " + netguard.EnvAllowedHosts + "."
	}
	switch ge.Kind {
	case gwerr.KindAuth:
		msg = "The provider rejected the credentials, or none are usable."
	case gwerr.KindQuota:
		msg = "The provider is rate limiting or the quota is exhausted."
	case gwerr.KindRetryable:
		msg = "The provider is unreachable or temporarily failing. Check the base URL."
	default:
		if ge.Status == http.StatusNotFound {
			msg = "Not found. Check the base URL and the model name."
		}
	}
	if ge.Status != 0 {
		msg += " (HTTP " + strconv.Itoa(ge.Status) + ")"
	}
	return msg
}
