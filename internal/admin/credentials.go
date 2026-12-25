package admin

import (
	"net/http"
	"strconv"

	"github.com/zapway/zapway/internal/secrets"
	"github.com/zapway/zapway/internal/store"
)

const maxCredentialWeight = 1000

func errNoMasterKey() apiError {
	return apiError{Status: http.StatusConflict, Code: codeMasterKeyMissing,
		Message: "GW_MASTER_KEY is not set: provider credentials cannot be stored until it is configured and the gateway restarted"}
}

// orgCredential loads a credential that belongs to provider providerID.
func (a *api) orgCredential(r *http.Request, st store.Store, providerID string) (store.ProviderCredential, error) {
	c, err := st.GetCredential(r.Context(), r.PathValue("cred_id"))
	if err != nil {
		return store.ProviderCredential{}, mapStoreError(opRead, err)
	}
	if c.ProviderID != providerID {
		return store.ProviderCredential{}, notFound()
	}
	return c, nil
}

// checkSecret validates a credential secret without ever echoing it.
func checkSecret(s secrets.Secret) error {
	if s.IsZero() {
		return badRequest("secret must not be empty")
	}
	if len(s.Reveal()) > secrets.MaxSecretSize {
		return badRequest("secret must be at most " + strconv.Itoa(secrets.MaxSecretSize) + " bytes")
	}
	return nil
}

func checkWeight(w int) error {
	if w < 1 || w > maxCredentialWeight {
		return badRequest("weight must be an integer from 1 to " + strconv.Itoa(maxCredentialWeight))
	}
	return nil
}

func (a *api) listCredentials(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	items, err := a.st.ListCredentials(ctx, p.ID)
	if err != nil {
		return mapStoreError(opRead, err)
	}
	page, err := paginate(items, func(c store.ProviderCredential) string { return c.ID }, r.URL.Query(),
		func(c store.ProviderCredential) any { return toCredentialDTO(c) })
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

type credentialCreateRequest struct {
	Label   string         `json:"label"`
	Secret  secrets.Secret `json:"secret"`
	Weight  *int           `json:"weight"`
	Enabled *bool          `json:"enabled"`
}

func (a *api) createCredential(w http.ResponseWriter, r *http.Request) error {
	if a.cipher == nil {
		return errNoMasterKey()
	}
	ctx := r.Context()
	p, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	var req credentialCreateRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if err := checkSecret(req.Secret); err != nil {
		return err
	}
	if !validLabel(req.Label, maxLabelLen) {
		return badRequest("label must be at most 120 characters without control characters")
	}
	weight := 1
	if req.Weight != nil {
		weight = *req.Weight
	}
	if err := checkWeight(weight); err != nil {
		return err
	}
	// The id is fixed before encrypting: it is the ciphertext's AAD.
	id := store.NewID(store.PrefixCredential)
	ct, err := a.cipher.Encrypt(req.Secret, secrets.CredentialAAD(id))
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	ver, err := secrets.CiphertextKeyVersion(ct)
	if err != nil {
		return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
	}
	c, err := a.st.CreateCredential(ctx, store.ProviderCredential{
		ID: id, ProviderID: p.ID, Label: req.Label, Ciphertext: ct, KeyVersion: ver,
		Weight: weight, Enabled: req.Enabled == nil || *req.Enabled,
	})
	if err != nil {
		return mapStoreError(opWrite, err)
	}
	writeJSON(w, http.StatusCreated, toCredentialDTO(c))
	return nil
}

type credentialPatchRequest struct {
	Label   *string         `json:"label"`
	Weight  *int            `json:"weight"`
	Enabled *bool           `json:"enabled"`
	Secret  *secrets.Secret `json:"secret"`
}

func (a *api) updateCredential(w http.ResponseWriter, r *http.Request) error {
	var req credentialPatchRequest
	if err := decodeJSON(w, r, a.maxBody, &req); err != nil {
		return err
	}
	if req.Secret != nil {
		if a.cipher == nil {
			return errNoMasterKey()
		}
		if err := checkSecret(*req.Secret); err != nil {
			return err
		}
	}
	if req.Weight != nil {
		if err := checkWeight(*req.Weight); err != nil {
			return err
		}
	}
	if req.Label != nil && !validLabel(*req.Label, maxLabelLen) {
		return badRequest("label must be at most 120 characters without control characters")
	}
	ctx := r.Context()
	var out store.ProviderCredential
	err := a.st.InTx(ctx, func(tx store.Store) error {
		p, err := a.orgProvider(ctx, tx, r.PathValue("id"))
		if err != nil {
			return err
		}
		cur, err := a.orgCredential(r, tx, p.ID)
		if err != nil {
			return err
		}
		if req.Label != nil {
			cur.Label = *req.Label
		}
		if req.Weight != nil {
			cur.Weight = *req.Weight
		}
		if req.Enabled != nil {
			cur.Enabled = *req.Enabled
		}
		if req.Secret != nil { // rotate under the same id, so the AAD still matches
			ct, err := a.cipher.Encrypt(*req.Secret, secrets.CredentialAAD(cur.ID))
			if err != nil {
				return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
			}
			ver, err := secrets.CiphertextKeyVersion(ct)
			if err != nil {
				return apiError{Status: http.StatusInternalServerError, Code: codeInternal, Message: "internal error", Err: err}
			}
			cur.Ciphertext, cur.KeyVersion = ct, ver
		}
		out, err = tx.UpdateCredential(ctx, cur)
		if err != nil {
			return mapStoreError(opWrite, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, toCredentialDTO(out))
	return nil
}

func (a *api) deleteCredential(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := a.orgProvider(ctx, a.st, r.PathValue("id"))
	if err != nil {
		return err
	}
	c, err := a.orgCredential(r, a.st, p.ID)
	if err != nil {
		return err
	}
	if err := a.st.DeleteCredential(ctx, c.ID); err != nil {
		return mapStoreError(opDelete, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
